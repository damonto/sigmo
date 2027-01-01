package internet

import (
	"context"
	"errors"
	"fmt"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

// connectionRecovery coalesces immediate requests. Periodic passes also
// reconcile changes that arrive while a modem is busy or the queue is full.
type connectionRecovery struct {
	alwaysOnRestore chan *mmodem.Modem
	dualWake        chan struct{}
}

// Recover adopts existing data paths and restores host resources at startup.
func (c *Connector) Recover(ctx context.Context, modems []*mmodem.Modem) error {
	result := errors.Join(c.recoverECMP(ctx), c.recoverDefaultRoutes(ctx), c.recoverSystemDNS(ctx))
	for _, modem := range modems {
		if modem == nil {
			continue
		}
		airplaneMode, err := c.savedAirplaneMode(ctx, modem)
		if err != nil {
			result = errors.Join(result, fmt.Errorf("read airplane mode preference for modem %s: %w", modem.EquipmentIdentifier, err))
			continue
		}
		if airplaneMode {
			continue
		}
		access := modemAccess{modem: modem}
		unlock, lockErr := c.sessions.acquireModem(ctx, access.id())
		if lockErr != nil {
			return errors.Join(result, lockErr)
		}
		// Live QMAP sessions already own their muxes and host state.
		if !modem.Retired() && !modem.SIMReloadPending() && c.sessions.qmapConnection(modem) == nil {
			target := modem.SIMIdentity()
			prefs := c.preferenceForProfile(ctx, access.id(), target.ICCID)
			err = errors.Join(c.releaseDualMuxes(ctx, modem, nil), c.reconcileBearer(ctx, access, target, prefs, false))
		}
		unlock()
		if err != nil {
			result = errors.Join(result, fmt.Errorf("recover internet connection for modem %s: %w", access.id(), err))
		}
	}
	return result
}

// reconcileBearer runs under the modem operation lock, independently of status
// queries. A live session needs no host changes. Only a saved Always On policy
// authorizes a redial, including when a manual disconnect ran before this pass.
func (c *Connector) reconcileBearer(ctx context.Context, modem internetModem, target mmodem.SIMIdentity, prefs Preferences, redial bool) error {
	modemID := modem.id()
	current, err := currentBearer(ctx, modem)
	if err != nil {
		return err
	}
	tracked, found := c.sessions.connection(modemID)
	if !modem.matches(target) || found && (tracked.modemGeneration != modem.generation() || tracked.activation != target) {
		return mmodem.ErrSIMChanged
	}
	if !current.connected && redial {
		_, err := c.connectBearerLocked(ctx, modem, target, prefs, connectPersistent)
		return err
	}
	if current.connected && found && tracked.bearerPath == current.bearer.Path() && (!redial || tracked.prefs.AlwaysOn) {
		return nil
	}

	defer c.host.lockRoutes()()
	if !modem.matches(target) {
		return mmodem.ErrSIMChanged
	}
	if !current.connected {
		// Another modem may have changed default route ownership while the
		// probe was in flight. Clean up the latest published route state.
		if tracked, ok := c.sessions.connection(modemID); ok {
			err := c.cleanupTracked(ctx, modemID, tracked)
			err = errors.Join(err, restoreStaleDefaultRouteStatesWithStore(ctx, c.host.persistence, routeStateRestoreTarget{modemID: modemID}, c.host.routeOperationSet()))
			if err != nil {
				return fmt.Errorf("cleanup disconnected bearer: %w", err)
			}
			c.sessions.deleteConnection(modemID)
			return nil
		}
		var staleInterfaces []string
		if current.bearer != nil {
			if name, err := current.bearer.Interface(ctx); err == nil {
				staleInterfaces = append(staleInterfaces, name)
			}
		}
		return c.host.cleanupStaleConnectionState(ctx, modemID, staleInterfaces...)
	}
	recovered, _, ok, err := c.recoverConnectedBearer(ctx, modem, current.bearer, prefs)
	if err != nil {
		return err
	}
	if !ok {
		return ErrUnsupportedIPMethod
	}
	recovered.activation = target
	recovered.prefs = preferencesWithDefaultAPNCredentials(modem, recovered.prefs)
	if err := c.host.syncProxyPreference(ctx, modemID, recovered.interfaceName, recovered.connectionDNS(), recovered.prefs); err != nil {
		return err
	}
	if redial {
		if err := c.saveInternetPreferences(ctx, target.ICCID, recovered.prefs); err != nil {
			return fmt.Errorf("sync always on state: %w", err)
		}
	}
	c.host.adoptSystemDNS(ctx, modemID, recovered)
	c.sessions.storeBearerAndPreferences(modemID, recovered)
	return nil
}
