package internet

import (
	"context"
	"errors"
	"fmt"
	"slices"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

type connectionMode uint8

const (
	connectPersistent connectionMode = iota
	connectTemporary
)

// connectionSetup owns one opened data path until it is published. A bearer
// and a QMAP session group have different network configuration and teardown.
type connectionSetup struct {
	modem  internetModem
	target mmodem.SIMIdentity
	mode   connectionMode
	prefs  Preferences

	bearer *mmodem.Bearer
	qmap   *qmapConnection
}

func (c *Connector) prepareConnection(ctx context.Context, modem internetModem, target mmodem.SIMIdentity, prefs Preferences, mode connectionMode) (*connectionSetup, error) {
	prefs, err := validatedPreferences(prefs)
	if err != nil {
		return nil, err
	}
	if !modem.matches(target) {
		return nil, mmodem.ErrSIMChanged
	}
	prefs = c.connectionPreferences(ctx, modem, target.ICCID, prefs)
	if target.ICCID == "" && prefs.requiresProfile() {
		return nil, ErrProfileIDRequired
	}
	return &connectionSetup{modem: modem, target: target, mode: mode, prefs: prefs}, nil
}

// activateConnection serializes host network changes only after the modem has
// opened the data path. Rollback runs before the route lock is released.
func (c *Connector) activateConnection(ctx context.Context, setup *connectionSetup) (_ *Connection, resultErr error) {
	defer c.host.lockRoutes()()
	var tracked *trackedConnection
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, c.rollbackConnection(ctx, setup, tracked))
		}
	}()

	tracked, err := c.configureConnection(ctx, setup)
	if err != nil {
		return nil, err
	}
	modemID := setup.modem.id()
	prefs := setup.prefs
	if err := c.trackConnection(ctx, setup, tracked); err != nil {
		return nil, err
	}
	if setup.bearer != nil || prefs.ProxyEnabled {
		if err := c.host.syncProxyPreference(ctx, modemID, tracked.interfaceName, tracked.connectionDNS(), prefs); err != nil {
			return nil, err
		}
	}
	if prefs.ProxyEnabled {
		tracked.prefs.ProxyEnabled = true
		if err := c.host.persistence.saveProxyStateForModem(ctx, modemID, tracked.interfaceName); err != nil {
			return nil, fmt.Errorf("save proxy state: %w", err)
		}
	}

	var response *Connection
	if setup.qmap != nil {
		if d := setup.qmap.dual; d != nil {
			d.activate(ctx, c, setup.qmap)
		}
		response = c.qmapConnectionResponse(modemID, setup.qmap)
	} else {
		response, err = c.bearerResponse(ctx, modemID, setup.bearer, prefs, tracked.routeMetric, tracked.sessionID())
		if err != nil {
			return nil, err
		}
	}
	if err := c.saveConnectedPreferences(ctx, setup); err != nil {
		return nil, err
	}
	c.sessions.publishConnection(setup, tracked)
	if setup.bearer != nil {
		c.sessions.completeQualcomm410ConnectLocked(modemID)
	}
	if tracked.prefs.DefaultRoute {
		c.host.configureDefaultRouteDNS(ctx, modemID, *tracked)
	}
	return response, nil
}

func (c *Connector) configureConnection(ctx context.Context, setup *connectionSetup) (*trackedConnection, error) {
	prefs := setup.prefs
	prefs.DefaultRoute = false
	if setup.qmap != nil {
		primary := &setup.qmap.primary
		if err := primary.configure(ctx, c, setup.modem.id(), prefs); err != nil {
			return nil, fmt.Errorf("configure QMAP mux %d: %w", internetQMAPMuxID, err)
		}
		return &primary.tracked, nil
	}
	tracked, err := c.configureConnectedBearer(ctx, setup.modem.id(), setup.bearer, prefs)
	if err != nil {
		return nil, err
	}
	tracked.bearerPath = setup.bearer.Path()
	return &tracked, nil
}

func (c *Connector) rollbackConnection(ctx context.Context, setup *connectionSetup, tracked *trackedConnection) error {
	if setup.qmap != nil {
		return c.releaseQMAP(ctx, setup.qmap, nil)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
	defer cancel()
	var err error
	if tracked != nil {
		err = c.cleanupTracked(ctx, setup.modem.id(), *tracked)
	}
	return errors.Join(err, setup.bearer.Disconnect(ctx))
}

func (c *modemSessions) publishConnection(setup *connectionSetup, tracked *trackedConnection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modemStateLocked(setup.modem.id())
	if setup.qmap != nil {
		if previous := state.qmap; previous != nil {
			previous.primary.tracked.diagnostics.retire()
		}
		state.qmap = setup.qmap
	} else {
		state.setBearer(tracked)
	}
	if setup.mode != connectTemporary {
		state.cachePreferences(setup.target.ICCID, setup.prefs)
	}
}

// trackConnection leaves the applied state in tracked so the caller can
// unwind its own network resources on any subsequent error.
func (c *Connector) trackConnection(ctx context.Context, setup *connectionSetup, tracked *trackedConnection) error {
	modem, prefs := setup.modem, setup.prefs
	tracked.modemGeneration = modem.generation()
	tracked.activation = setup.target
	tracked.prefs = prefs
	// Rollback may only undo resources that were actually acquired.
	tracked.prefs.DefaultRoute = false
	tracked.prefs.ProxyEnabled = false
	c.diagnostics.startConnectionMonitoring(tracked)
	if !prefs.DefaultRoute {
		return nil
	}
	if prefs.DualDialEnabled {
		// A competing default must not prevent the other family from working.
		current, err := c.host.routeOperationSet().defaultRoutes()
		if err != nil {
			return err
		}
		preferred := slices.Clone(tracked.routes)
		setRouteMetric(preferred, defaultRouteMetric)
		if errors.Is(c.checkRouteTakeover(current, preferred), ErrDefaultRouteConflict) {
			setup.prefs.DefaultRoute = false
			return nil
		}
	}
	updated, err := c.updateTrackedDefaultRoute(ctx, modem.id(), *tracked, true)
	if err != nil {
		return err
	}
	*tracked = updated
	return nil
}

// saveConnectedPreferences checks the activation even for temporary sessions,
// which must never replace the user's saved settings.
func (c *Connector) saveConnectedPreferences(ctx context.Context, setup *connectionSetup) error {
	if !setup.modem.matches(setup.target) {
		return mmodem.ErrSIMChanged
	}
	if setup.mode == connectTemporary {
		return nil
	}
	if err := c.saveInternetPreferences(ctx, setup.target.ICCID, setup.prefs); err != nil {
		return fmt.Errorf("save internet preferences: %w", err)
	}
	return nil
}
