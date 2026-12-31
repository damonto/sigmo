package internet

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

type ConnectionPreferences struct {
	DefaultRoute bool
	ProxyEnabled bool
	AlwaysOn     bool
	CustomDNS    []string
}

// Keep the original key so existing per-SIM always-on records remain readable.
const internetPreferencesKey = "internet.always_on"
const profileScopePrefix = "profile:"

func profileScope(profileID string) string {
	return profileScopePrefix + strings.TrimSpace(profileID)
}

func (c *Connector) loadInternetPreferences(ctx context.Context, profileID string) (Preferences, bool, error) {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		return Preferences{}, false, nil
	}
	var prefs Preferences
	err := c.state.Get(ctx, profileScope(profileID), internetPreferencesKey, &prefs)
	if errors.Is(err, storage.ErrNotFound) {
		return Preferences{}, false, nil
	}
	if err != nil {
		return Preferences{}, false, err
	}
	prefs.CustomDNS, err = NormalizeCustomDNS(prefs.CustomDNS)
	if err != nil {
		return Preferences{}, false, err
	}
	return normalizePreferences(prefs), true, nil
}

func (c *Connector) saveInternetPreferences(ctx context.Context, profileID string, prefs Preferences) error {
	profileID = strings.TrimSpace(profileID)
	if profileID == "" {
		if prefs.requiresProfile() {
			return ErrProfileIDRequired
		}
		return nil
	}
	return c.state.Put(ctx, profileScope(profileID), internetPreferencesKey, normalizePreferences(prefs))
}

func (c *Connector) UpdatePreferences(ctx context.Context, modem *mmodem.Modem, next ConnectionPreferences) (*Connection, error) {
	if modem == nil {
		return nil, ErrModemRequired
	}
	access := modemAccess{modem: modem}
	modemID := access.id()
	unlock, lockErr := c.acquireModem(ctx, modemID)
	if lockErr != nil {
		return nil, lockErr
	}
	defer unlock()
	if err := c.rejectAirplaneMode(ctx, modem); err != nil {
		return nil, err
	}

	unlockRoutes := c.lockRoutes()
	if connection := c.qmapConnectionFor(modemID, access.generation(), access.profileID()); connection != nil {
		defer unlockRoutes()
		updated, err := c.updateQMAPPreferences(ctx, access, connection, next)
		if err != nil {
			return nil, err
		}
		result := c.qmapConnectionResponse(modemID, updated)
		c.describeDualDial(access, result)
		return result, nil
	}
	unlockRoutes()
	current, err := c.currentLocked(ctx, access)
	if err != nil {
		return nil, err
	}
	if current.Status != StatusConnected {
		return nil, ErrNotConnected
	}
	defer c.lockRoutes()()
	tracked, ok := c.connection(modemID)
	if !ok {
		return nil, ErrNotConnected
	}
	updated, err := c.updateTrackedPreferences(ctx, access, tracked, next)
	if err != nil {
		return nil, err
	}
	c.storeBearerAndPreferences(modemID, updated)
	current.DefaultRoute = updated.prefs.DefaultRoute
	current.ProxyEnabled = updated.prefs.ProxyEnabled
	current.AlwaysOn = updated.prefs.AlwaysOn
	current.CustomDNS = slices.Clone(updated.prefs.CustomDNS)
	current.DNS = updated.connectionDNS()
	current.RouteMetric = updated.routeMetric
	current.Proxy = ProxyStatus{}
	if proxy := c.proxyInstance(); proxy != nil && current.InterfaceName != "" {
		current.Proxy = proxy.Status(modemID)
	}
	c.describeDualDial(access, current)
	return current, nil
}

func (c *Connector) updateTrackedPreferences(ctx context.Context, modem internetModem, tracked trackedConnection, next ConnectionPreferences) (_ trackedConnection, resultErr error) {
	modemID, profileID := modem.id(), tracked.profileID
	if profileID != modem.profileID() {
		return tracked, mmodem.ErrSIMChanged
	}
	previous := tracked.prefs
	wanted := previous
	wanted.DefaultRoute = next.DefaultRoute
	wanted.ProxyEnabled = next.ProxyEnabled
	wanted.AlwaysOn = next.AlwaysOn
	if next.CustomDNS != nil {
		servers, err := NormalizeCustomDNS(next.CustomDNS)
		if err != nil {
			return tracked, err
		}
		wanted.CustomDNS = servers
	}
	if profileID == "" && wanted.requiresProfile() {
		return tracked, ErrProfileIDRequired
	}

	dnsChanged := !slices.Equal(previous.CustomDNS, wanted.CustomDNS)
	proxyToggled := previous.ProxyEnabled != wanted.ProxyEnabled
	applyProxy := func(ctx context.Context, prefs Preferences) error {
		servers := connectionDNS(tracked.carrierDNS, prefs.CustomDNS)
		if proxyToggled {
			return c.applyProxyPreference(ctx, modemID, tracked.interfaceName, servers, prefs.ProxyEnabled)
		}
		return c.syncProxyPreference(ctx, modemID, tracked.interfaceName, servers, prefs)
	}
	var proxyAttempted, preferencesSaved bool
	defer func() {
		if resultErr == nil || !proxyAttempted && !preferencesSaved {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
		defer cancel()
		if preferencesSaved {
			resultErr = errors.Join(resultErr, c.saveInternetPreferences(cleanupCtx, profileID, previous))
		}
		if proxyAttempted {
			resultErr = errors.Join(resultErr, applyProxy(cleanupCtx, previous))
		}
	}()
	if proxyToggled || dnsChanged && wanted.ProxyEnabled {
		// Unregister can remove the binding even when its persistent cleanup fails.
		proxyAttempted = true
		if err := applyProxy(ctx, wanted); err != nil {
			return tracked, fmt.Errorf("update proxy preference: %w", err)
		}
	}
	if dnsChanged || proxyToggled || previous.AlwaysOn != wanted.AlwaysOn || previous.DefaultRoute != wanted.DefaultRoute {
		if err := c.saveInternetPreferences(ctx, profileID, wanted); err != nil {
			return tracked, fmt.Errorf("save internet preferences: %w", err)
		}
		preferencesSaved = true
	}

	// Apply the host-wide change last so an unrelated preference failure
	// cannot force a second default route and DNS handoff.
	updated, err := c.updateTrackedDefaultRoute(ctx, modemID, tracked, wanted.DefaultRoute)
	if err != nil {
		return tracked, fmt.Errorf("update default route preference: %w", err)
	}
	updated.prefs = wanted
	if wanted.DefaultRoute && !previous.DefaultRoute {
		c.configureDefaultRouteDNS(ctx, modemID, updated)
	} else if wanted.DefaultRoute && next.CustomDNS != nil {
		c.refreshDefaultRouteDNS(ctx, modemID, updated)
	} else if previous.DefaultRoute && !wanted.DefaultRoute {
		c.releaseSystemDNS(ctx, tracked.interfaceName)
	}
	return updated, nil
}

func (c *Connector) updateQMAPPreferences(ctx context.Context, modem internetModem, connection *qmapConnection, next ConnectionPreferences) (*qmapConnection, error) {
	updated := cloneQMAPConnection(connection)
	tracked, err := c.updateTrackedPreferences(ctx, modem, updated.primary.tracked, next)
	if err != nil {
		return connection, err
	}
	updated.primary.tracked = tracked
	if updated.dual != nil {
		updated.dual.reconcile(ctx, c, updated)
	}
	c.mu.Lock()
	state := c.modemStateLocked(modem.id())
	state.qmap = updated
	state.cachePreferences(tracked.profileID, tracked.prefs)
	c.mu.Unlock()
	return updated, nil
}

func (c *Connector) updateTrackedDefaultRoute(ctx context.Context, modemID string, tracked trackedConnection, enabled bool) (trackedConnection, error) {
	if tracked.prefs.DefaultRoute == enabled {
		return tracked, nil
	}
	if err := ctx.Err(); err != nil {
		return tracked, err
	}
	var pending *routePromotion
	if enabled {
		if len(tracked.routes) == 0 {
			return tracked, fmt.Errorf("no available default route: %w", ErrUnsupportedIPMethod)
		}
		var err error
		pending, err = c.beginRoutePromotion(ctx, modemID, tracked)
		if err != nil {
			return tracked, err
		}
	}
	if err := ctx.Err(); err != nil {
		if pending != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
			defer cancel()
			err = errors.Join(err, c.finishRoutePromotion(cleanupCtx))
		}
		return tracked, err
	}
	var updated trackedConnection
	err := c.removeTrackedRoutes(ctx, tracked)
	if err == nil {
		updated, err = c.installTrackedRoutes(ctx, modemID, tracked, tracked.routes, enabled)
	}
	if err == nil && pending != nil {
		err = c.finishRoutePromotion(ctx)
	}
	if err == nil {
		return updated, nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
	defer cancel()
	if pending != nil {
		rollbackErr := c.rollbackRoutePromotion(cleanupCtx, *pending)
		if rollbackErr == nil {
			rollbackErr = c.finishRoutePromotion(cleanupCtx)
		}
		return tracked, errors.Join(err, rollbackErr)
	}
	_, rollbackErr := c.installTrackedRoutes(cleanupCtx, modemID, tracked, tracked.routes, tracked.prefs.DefaultRoute)
	return tracked, errors.Join(err, rollbackErr)
}

func (c *Connector) removeTrackedRoutes(ctx context.Context, tracked trackedConnection) error {
	routeOps := c.routeOperationSet()
	var result error
	for i := len(tracked.routes) - 1; i >= 0; i-- {
		result = errors.Join(result, routeOps.deleteDefaultRoute(tracked.routes[i]))
	}
	if result != nil {
		return fmt.Errorf("remove current routes: %w", result)
	}
	if err := cleanupDefaultRouteChangesWithStore(ctx, c.persistence, tracked.interfaceName, tracked.routeChanges, routeOps); err != nil {
		return fmt.Errorf("restore replaced routes: %w", err)
	}
	if err := c.syncDefaultRouteRestore(ctx, tracked.routeChanges); err != nil {
		return fmt.Errorf("sync restored route state: %w", err)
	}
	return nil
}

// A fallback dual dial must stay behind an existing host route even when
// its metric is larger than our usual fallback (e.g. IPv6 RA metric 1024).
func fallbackDialMetric(dual bool, routes, current []netlink.DefaultRoute) int {
	if !dual {
		return secondaryRouteMetricFor(routes, current)
	}
	metric := secondaryRouteMetric
	for _, r := range current {
		if _, ok := preferredMetric(r.Family, routes); ok && r.Metric >= metric {
			metric = r.Metric + 1
		}
	}
	return metric
}

func (c *Connector) installTrackedRoutes(ctx context.Context, modemID string, tracked trackedConnection, routeTemplate []netlink.DefaultRoute, enabled bool) (trackedConnection, error) {
	routeOps := c.routeOperationSet()
	desired := slices.Clone(routeTemplate)
	metric := defaultRouteMetric
	if !enabled {
		current, err := routeOps.defaultRoutes()
		if err != nil {
			return tracked, fmt.Errorf("list default routes: %w", err)
		}
		metric = fallbackDialMetric(tracked.prefs.DualDialEnabled, desired, current)
	}
	setRouteMetric(desired, metric)

	var changes []defaultRouteChange
	if enabled {
		routeOps.checkTakeover = c.checkRouteTakeover
		if err := restoreStaleDefaultRouteStatesWithStore(ctx, c.persistence, routeStateRestoreTarget{
			modemID:        modemID,
			interfaceNames: []string{tracked.interfaceName},
		}, routeOps); err != nil {
			return tracked, fmt.Errorf("restore stale route state: %w", err)
		}
		var err error
		changes, err = takeoverDefaultRoutesWithStore(ctx, c.persistence, modemID, tracked.interfaceName, desired, routeOps)
		if err != nil {
			return tracked, fmt.Errorf("take over default routes: %w", err)
		}
	}

	var added []netlink.DefaultRoute
	for _, route := range desired {
		if err := restoreOriginalDefaultRouteWithOps(route, routeOps); err != nil {
			cleanupErr := deleteDefaultRoutesWithOps(added, routeOps)
			cleanupErr = errors.Join(cleanupErr, cleanupDefaultRouteChangesWithStore(ctx, c.persistence, tracked.interfaceName, changes, routeOps))
			return tracked, errors.Join(fmt.Errorf("add updated route: %w", err), cleanupErr)
		}
		added = append(added, route)
	}

	updated := cloneTrackedConnection(tracked)
	updated.routes = desired
	updated.routeChanges = changes
	updated.routeMetric = metric
	updated.prefs.DefaultRoute = enabled
	if enabled {
		if err := c.syncDefaultRouteTakeover(ctx, modemID, &updated); err != nil {
			cleanupErr := c.removeTrackedRoutes(ctx, updated)
			return tracked, errors.Join(fmt.Errorf("sync default route takeover: %w", err), cleanupErr)
		}
	}
	return updated, nil
}

func (c *Connector) applyProxyPreference(ctx context.Context, modemID, interfaceName string, dns []string, enabled bool) error {
	prefs := Preferences{ProxyEnabled: enabled}
	if err := c.syncProxyPreference(ctx, modemID, interfaceName, dns, prefs); err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	if err := c.persistence.saveProxyStateForModem(ctx, modemID, interfaceName); err != nil {
		return errors.Join(fmt.Errorf("save proxy state: %w", err), c.cleanupProxy(ctx, modemID, interfaceName))
	}
	return nil
}

func (c *Connector) qmapConnectionFor(modemID string, generation uint64, profileID string) *qmapConnection {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modems[modemID]
	if state == nil {
		return nil
	}
	connection := state.qmap
	if connection == nil || connection.generation != generation || connection.primary.tracked.profileID != profileID {
		return nil
	}
	return connection
}

func (c *Connector) qmapConnectionResponse(modemID string, connection *qmapConnection) *Connection {
	response := connection.response()
	reading := c.readQMAPTraffic(connection)
	response.DualDial = reading.dualDial
	response.TXBytes = reading.totals.TXBytes
	response.RXBytes = reading.totals.RXBytes
	response.DurationSeconds = uint32(reading.totals.ElapsedMilliseconds / 1000)
	if proxy := c.proxyInstance(); proxy != nil && response.InterfaceName != "" {
		response.Proxy = proxy.Status(modemID)
	}
	return response
}

func cloneTrackedConnection(tracked trackedConnection) trackedConnection {
	tracked.addresses = slices.Clone(tracked.addresses)
	tracked.carrierDNS = slices.Clone(tracked.carrierDNS)
	tracked.peers = maps.Clone(tracked.peers)
	tracked.routes = slices.Clone(tracked.routes)
	tracked.routeChanges = slices.Clone(tracked.routeChanges)
	return tracked
}

func cloneQMAPConnection(connection *qmapConnection) *qmapConnection {
	if connection == nil {
		return nil
	}
	cloned := *connection
	cloned.primary.sessions = slices.Clone(connection.primary.sessions)
	cloned.primary.tracked = cloneTrackedConnection(connection.primary.tracked)
	return &cloned
}
