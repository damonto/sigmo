package internet

import (
	"context"
	"errors"
	"fmt"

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
	link   qmapLinkConfig
}

func (c *Connector) prepareConnection(ctx context.Context, modem internetModem, target mmodem.SIMIdentity, prefs Preferences, mode connectionMode) (*connectionSetup, error) {
	prefs, err := validatedPreferences(prefs)
	if err != nil {
		return nil, err
	}
	if modem.simIdentity() != target {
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
	defer c.lockRoutes()()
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
		if err := c.syncProxyPreference(ctx, modemID, tracked.interfaceName, tracked.connectionDNS(), prefs); err != nil {
			return nil, err
		}
	}
	if prefs.ProxyEnabled {
		tracked.prefs.ProxyEnabled = true
		if err := c.persistence.saveProxyStateForModem(ctx, modemID, tracked.interfaceName); err != nil {
			return nil, fmt.Errorf("save proxy state: %w", err)
		}
	}

	var response *Connection
	if setup.qmap != nil {
		response = c.qmapConnectionResponse(modemID, setup.qmap)
	} else {
		response, err = c.connectionFromBearer(ctx, modemID, setup.bearer, prefs, tracked.routeMetric, tracked.sessionID())
		if err != nil {
			return nil, err
		}
	}
	if err := c.saveConnectedPreferences(ctx, setup); err != nil {
		return nil, err
	}
	c.publishConnection(setup, tracked)
	if setup.bearer != nil {
		c.completeQualcomm410ConnectLocked(modemID)
	}
	if prefs.DefaultRoute {
		c.configureDefaultRouteDNS(ctx, modemID, *tracked)
	}
	return response, nil
}

func (c *Connector) configureConnection(ctx context.Context, setup *connectionSetup) (*trackedConnection, error) {
	prefs := setup.prefs
	prefs.DefaultRoute = false
	if setup.qmap != nil {
		tracked, err := c.qmapOperationSet().configureNetwork(ctx, c.persistence, setup.modem.id(), prefs, setup.link, c.routeOperationSet())
		if err != nil {
			return nil, fmt.Errorf("configure QMAP mux %d: %w", internetQMAPMuxID, err)
		}
		setup.qmap.tracked = tracked
		return &setup.qmap.tracked, nil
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
		return c.releaseQMAP(ctx, setup.qmap)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
	defer cancel()
	var err error
	if tracked != nil {
		err = c.cleanupTracked(ctx, setup.modem.id(), *tracked)
	}
	return errors.Join(err, setup.bearer.Disconnect(ctx))
}

func (c *Connector) publishConnection(setup *connectionSetup, tracked *trackedConnection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modemStateLocked(setup.modem.id())
	if setup.qmap != nil {
		if previous := state.qmap; previous != nil {
			previous.tracked.diagnostics.retire()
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
	tracked.profileID = setup.target.ICCID
	tracked.prefs = prefs
	// Rollback may only undo resources that were actually acquired.
	tracked.prefs.DefaultRoute = false
	tracked.prefs.ProxyEnabled = false
	c.startConnectionMonitoring(tracked)
	if !prefs.DefaultRoute {
		return nil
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
	if setup.modem.simIdentity() != setup.target {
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
