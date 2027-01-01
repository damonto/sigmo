package internet

import (
	"context"
	"errors"
	"fmt"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func (c *Connector) retryQualcomm410ReconnectLocked(ctx context.Context, access internetModem, state qualcomm410State) error {
	if !state.reconnectPending {
		return nil
	}
	if err := c.qualcomm410OperationSet().reconnectBearer(ctx, c, access, state.reconnectPreferences); err != nil {
		return err
	}
	state = c.sessions.qualcomm410StateFor(access.id())
	state.clearReconnect()
	c.sessions.setQualcomm410State(access.id(), state)
	return nil
}

func (c *Connector) resumeQualcomm410AfterReloadLocked(ctx context.Context, access internetModem) error {
	state := c.sessions.qualcomm410StateFor(access.id())
	var closeErr error
	if state.lease != nil {
		closeErr = state.releaseLease()
		c.sessions.setQualcomm410State(access.id(), state)
	}
	enableErr := c.enableQualcomm410Locked(ctx, access, state)
	if closeErr != nil {
		closeErr = fmt.Errorf("release invalidated Qualcomm 410 Internet WDA lease before reopening: %w", closeErr)
	}
	return errors.Join(closeErr, enableErr)
}

func (c *Connector) prepareQualcomm410AfterReloadLocked(ctx context.Context, access internetModem, state qualcomm410State) (qualcomm410State, error) {
	current, err := c.qualcomm410OperationSet().currentBearer(ctx, access)
	if err != nil {
		return state, fmt.Errorf("read Internet bearer after Qualcomm 410 reload: %w", err)
	}

	unlockRoutes := c.host.lockRoutes()
	if tracked, ok := c.sessions.connection(access.id()); ok {
		if !state.reconnectPending && tracked.activation.ICCID == access.profileID() {
			state.scheduleReconnect(tracked.activation.ICCID, tracked.prefs)
			c.sessions.setQualcomm410State(access.id(), state)
		}
		cleanupErr := c.cleanupTracked(ctx, access.id(), tracked)
		cleanupErr = errors.Join(cleanupErr, restoreStaleDefaultRouteStatesWithStore(ctx, c.host.persistence, routeStateRestoreTarget{modemID: access.id()}, c.host.routeOperationSet()))
		if cleanupErr != nil {
			unlockRoutes()
			return state, fmt.Errorf("clean invalidated Qualcomm 410 bearer network: %w", cleanupErr)
		}
		c.sessions.deleteConnection(access.id())
		unlockRoutes()
	} else {
		unlockRoutes()
		if err := c.qualcomm410OperationSet().cleanupStaleState(ctx, c, access.id()); err != nil {
			return state, fmt.Errorf("clean stale Qualcomm 410 Internet network after reload: %w", err)
		}
	}

	if current.connected {
		state = c.sessions.qualcomm410StateFor(access.id())
		state.scheduleReconnect(access.profileID(), c.bearerMigrationPreferences(ctx, access, current.bearer))
		c.sessions.setQualcomm410State(access.id(), state)
		if err := current.bearer.Disconnect(ctx); err != nil {
			return state, fmt.Errorf("disconnect invalidated Qualcomm 410 Internet bearer: %w", err)
		}
	}

	state.reloadPending = false
	c.sessions.setQualcomm410State(access.id(), state)
	return state, nil
}

func (c *Connector) recoverConnectedBearer(ctx context.Context, modem internetModem, bearer *mmodem.Bearer, fallback Preferences) (trackedConnection, int, bool, error) {
	var (
		tracked trackedConnection
		metric  int
		ok      bool
		err     error
	)
	ops := c.host.routeOperationSet()
	ops.skipRecoveryTakeover = c.host.systemDNS != nil
	if !c.sessions.qualcomm410SelectedFor(modem.id()) {
		tracked, metric, ok, err = recoverTrackedConnection(ctx, c.host.persistence, modem.id(), bearer, fallback, ops)
	} else {
		tracked, metric, ok, err = recoverQualcomm410TrackedConnection(ctx, c.host.persistence, modem.id(), bearer, fallback, ops)
	}
	if ok {
		tracked.modemGeneration = modem.generation()
		previous, exists := c.sessions.connection(modem.id())
		if exists && previous.modemGeneration == tracked.modemGeneration &&
			previous.bearerPath == tracked.bearerPath && previous.interfaceName == tracked.interfaceName &&
			previous.activation == modem.simIdentity() && previous.traffic != nil {
			tracked.traffic = previous.traffic
			tracked.diagnostics = previous.diagnostics
		} else {
			c.diagnostics.startConnectionMonitoring(&tracked)
		}
	}
	return tracked, metric, ok, err
}

func recoverQualcomm410TrackedConnection(ctx context.Context, stateStore connectionStateStore, modemID string, bearer *mmodem.Bearer, fallback Preferences, routeOps defaultRouteOps) (trackedConnection, int, bool, error) {
	prefs := recoverPreferences(ctx, bearer, fallback)
	routeOps = routeOps.withDefaults()
	interfaceName, err := bearer.Interface(ctx)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("read bearer interface: %w", err)
	}
	ip4, err := bearer.IP4Config(ctx)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("read ipv4 config: %w", err)
	}
	ip6, err := bearer.IP6Config(ctx)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("read ipv6 config: %w", err)
	}

	routeState := routeStateForInterface(interfaceName)
	metric := routeState.Metric
	includeRoutes := routeState.Found
	if routeState.Found {
		prefs.DefaultRoute = routeState.DefaultRoute
	}
	proxyEnabled, proxyStateFound, err := stateStore.loadProxyStateForModem(ctx, modemID, interfaceName)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("load proxy state: %w", err)
	}
	if proxyStateFound {
		prefs.ProxyEnabled = proxyEnabled
	}

	addresses, peers, routes, _, err := qualcomm410BearerNetwork(interfaceName, metric, ip4, ip6)
	if errors.Is(err, ErrUnsupportedIPMethod) {
		return trackedConnection{}, metric, false, nil
	}
	if err != nil {
		return trackedConnection{}, 0, false, err
	}
	if !includeRoutes {
		routes = nil
	}
	routeChanges, routeStateFound, err := stateStore.loadRouteStateForModem(ctx, modemID, interfaceName)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("load default route state: %w", err)
	}
	if prefs.DefaultRoute && !routeStateFound && !routeOps.skipRecoveryTakeover {
		routeChanges, err = takeoverDefaultRoutesWithStore(ctx, stateStore, modemID, interfaceName, routes, routeOps)
		if err != nil {
			return trackedConnection{}, 0, false, fmt.Errorf("take over recovered default route: %w", err)
		}
	}
	return trackedConnection{
		bearerPath: bearer.Path(), interfaceName: interfaceName, prefs: prefs,
		carrierDNS: mergeDNS(ip4.DNS, ip6.DNS), routeMetric: metric,
		addresses: addresses, peers: peers, routes: routes,
		routeChanges: routeChanges,
	}, metric, true, nil
}

func (c *Connector) cleanupConnectedBearer(ctx context.Context, modem internetModem, bearer *mmodem.Bearer, prefs Preferences) error {
	if !c.sessions.qualcomm410SelectedFor(modem.id()) {
		return cleanupBearer(ctx, c.host.persistence, modem.id(), bearer, prefs, c.host.routeOperationSet())
	}
	interfaceName, err := bearer.Interface(ctx)
	if err != nil {
		return fmt.Errorf("read bearer interface: %w", err)
	}
	ip4, err := bearer.IP4Config(ctx)
	if err != nil {
		return fmt.Errorf("read ipv4 config: %w", err)
	}
	ip6, err := bearer.IP6Config(ctx)
	if err != nil {
		return fmt.Errorf("read ipv6 config: %w", err)
	}
	routeState := routeStateForInterface(interfaceName)
	metric := routeMetric(prefs.DefaultRoute)
	if routeState.Found {
		metric = routeState.Metric
	}
	addresses, peers, routes, _, err := qualcomm410BearerNetwork(interfaceName, metric, ip4, ip6)
	if errors.Is(err, ErrUnsupportedIPMethod) {
		return nil
	}
	if err != nil {
		return err
	}
	if !routeState.Found {
		routes = nil
	}
	routeChanges, _, err := c.host.persistence.loadRouteStateForModem(ctx, modem.id(), interfaceName)
	if err != nil {
		return fmt.Errorf("load default route state: %w", err)
	}
	return cleanupAppliedWithRouteOps(ctx, c.host.persistence, trackedConnection{
		interfaceName: interfaceName, addresses: addresses, peers: peers,
		routes: routes, routeChanges: routeChanges,
	}, c.host.routeOperationSet())
}
