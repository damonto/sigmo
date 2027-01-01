package internet

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/damonto/sigmo/internal/pkg/netlink"
)

func (c *Connector) syncDefaultRouteTakeover(ctx context.Context, modemID string, tracked *trackedConnection) error {
	if tracked == nil || len(tracked.routeChanges) == 0 {
		return nil
	}

	affected := make(map[string]struct{})
	owners := c.sessions.routeOwners()

	for _, change := range tracked.routeChanges {
		ownerID, owner, ok := routeChangeOwner(owners, change)
		if !ok {
			continue
		}
		updated := demoteTrackedRoute(&owner, change)
		if !updated {
			continue
		}
		owners[ownerID] = owner
		affected[ownerID] = struct{}{}
	}
	if len(affected) == 0 {
		return nil
	}

	if err := c.host.persistence.putRouteStateForModem(ctx, modemID, tracked.interfaceName, tracked.routes, tracked.routeChanges); err != nil {
		return fmt.Errorf("save takeover route state: %w", err)
	}
	for ownerID := range affected {
		owner := owners[ownerID]
		if err := c.saveInternetPreferences(ctx, owner.activation.ICCID, owner.prefs); err != nil {
			return fmt.Errorf("save demoted internet preferences for %s: %w", ownerID, err)
		}
	}

	c.sessions.mu.Lock()
	defer c.sessions.mu.Unlock()
	for ownerID := range affected {
		owner := owners[ownerID]
		c.setRouteOwnerLocked(ownerID, owner)
		c.sessions.modems[ownerID].cachePreferences(owner.activation.ICCID, owner.prefs)
	}
	return nil
}

func (c *Connector) syncDefaultRouteRestore(ctx context.Context, changes []defaultRouteChange) error {
	if len(changes) == 0 {
		return nil
	}

	affected := make(map[string]trackedConnection)
	owners := c.sessions.routeOwners()

	for i := len(changes) - 1; i >= 0; i-- {
		change := changes[i]
		ownerID, owner, ok := restoredRouteOwner(owners, change)
		if !ok {
			continue
		}
		updated := restoreTrackedRoute(&owner, change)
		if !updated {
			continue
		}
		owners[ownerID] = owner
		affected[ownerID] = owner
	}
	if len(affected) == 0 {
		return nil
	}

	c.sessions.mu.Lock()
	for ownerID, owner := range affected {
		c.setRouteOwnerLocked(ownerID, owner)
		c.sessions.modems[ownerID].cachePreferences(owner.activation.ICCID, owner.prefs)
	}
	c.sessions.mu.Unlock()
	var result error
	for _, owner := range affected {
		result = errors.Join(result, c.saveInternetPreferences(ctx, owner.activation.ICCID, owner.prefs))
	}
	return result
}

func (c *Connector) syncCleanedUpDefaultRouteState(ctx context.Context, tracked trackedConnection) error {
	var err error
	if tracked.prefs.DefaultRoute {
		err = c.syncDefaultRouteRestore(ctx, tracked.routeChanges)
	} else {
		err = c.syncDefaultRouteRemoval(ctx, tracked)
	}
	if err == nil {
		c.host.releaseSystemDNS(ctx, tracked.interfaceName)
	}
	return err
}

func (c *Connector) syncDefaultRouteRemoval(ctx context.Context, removed trackedConnection) error {
	if len(removed.routes) == 0 {
		return nil
	}

	affected := make(map[string]trackedConnection)
	for ownerID, owner := range c.sessions.routeOwners() {
		if owner.interfaceName == removed.interfaceName {
			continue
		}
		nextChanges, changed := defaultRouteChangesAfterRemoval(owner.routeChanges, removed)
		if !changed {
			continue
		}
		owner.routeChanges = nextChanges
		affected[ownerID] = owner
	}
	if len(affected) == 0 {
		return nil
	}

	for ownerID, owner := range affected {
		if len(owner.routeChanges) > 0 {
			if err := c.host.persistence.putRouteStateForModem(ctx, ownerID, owner.interfaceName, owner.routes, owner.routeChanges); err != nil {
				return fmt.Errorf("save inherited route state for %s: %w", owner.interfaceName, err)
			}
		} else if err := c.host.persistence.deleteRouteState(ctx, owner.interfaceName); err != nil {
			return fmt.Errorf("delete empty route state for %s: %w", owner.interfaceName, err)
		}
	}
	c.sessions.mu.Lock()
	defer c.sessions.mu.Unlock()
	for ownerID, owner := range affected {
		c.setRouteOwnerLocked(ownerID, owner)
	}
	return nil
}

func (c *modemSessions) routeOwners() map[string]trackedConnection {
	// Host route mutations are serialized by lockRoutes. Never hold the
	// session mutex across database or network operations.
	c.mu.Lock()
	defer c.mu.Unlock()
	owners := make(map[string]trackedConnection)
	for modemID, state := range c.modems {
		switch {
		case state.bearer != nil:
			owners[modemID] = cloneTrackedConnection(*state.bearer)
		case state.qmap != nil:
			owners[modemID] = cloneTrackedConnection(state.qmap.primary.tracked)
		}
	}
	return owners
}

func (c *Connector) setRouteOwnerLocked(modemID string, tracked trackedConnection) {
	state := c.sessions.modems[modemID]
	if state == nil {
		return
	}
	if state.bearer != nil {
		state.setBearer(&tracked)
	} else if state.qmap != nil {
		updated := cloneQMAPConnection(state.qmap)
		updated.primary.tracked = tracked
		state.qmap = updated
		if updated.dual != nil {
			c.recovery.wakeDual()
		}
	}
}

func defaultRouteChangesAfterRemoval(changes []defaultRouteChange, removed trackedConnection) ([]defaultRouteChange, bool) {
	var next []defaultRouteChange
	changed := false
	inherited := false
	for _, change := range changes {
		if routeRemoved(change.Replacement, removed.routes) {
			changed = true
			if !inherited {
				next = append(next, removed.routeChanges...)
				inherited = true
			}
			continue
		}
		next = append(next, change)
	}
	return next, changed
}

func routeRemoved(route netlink.DefaultRoute, removed []netlink.DefaultRoute) bool {
	return slices.ContainsFunc(removed, func(candidate netlink.DefaultRoute) bool {
		return sameDefaultRoute(route, candidate)
	})
}

func routeChangeOwner(connections map[string]trackedConnection, change defaultRouteChange) (string, trackedConnection, bool) {
	for modemID, tracked := range connections {
		for _, route := range tracked.routes {
			if sameDefaultRoute(route, change.Original) {
				return modemID, tracked, true
			}
		}
	}
	return "", trackedConnection{}, false
}

func restoredRouteOwner(connections map[string]trackedConnection, change defaultRouteChange) (string, trackedConnection, bool) {
	for modemID, tracked := range connections {
		for _, route := range tracked.routes {
			if sameDefaultRoute(route, change.Replacement) {
				return modemID, tracked, true
			}
		}
	}
	return "", trackedConnection{}, false
}

func demoteTrackedRoute(tracked *trackedConnection, change defaultRouteChange) bool {
	updated := false
	for i, route := range tracked.routes {
		if !sameDefaultRoute(route, change.Original) {
			continue
		}
		tracked.routes[i] = change.Replacement
		updated = true
	}
	if !updated {
		return false
	}
	state := routeStateFromRoutes(tracked.routes, tracked.interfaceName)
	tracked.routeMetric = state.Metric
	tracked.prefs.DefaultRoute = state.DefaultRoute
	return true
}

func restoreTrackedRoute(tracked *trackedConnection, change defaultRouteChange) bool {
	updated := false
	for i, route := range tracked.routes {
		if !sameDefaultRoute(route, change.Replacement) {
			continue
		}
		tracked.routes[i] = change.Original
		updated = true
	}
	if !updated {
		return false
	}
	state := routeStateFromRoutes(tracked.routes, tracked.interfaceName)
	tracked.routeMetric = state.Metric
	tracked.prefs.DefaultRoute = state.DefaultRoute
	return true
}
