package internet

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

const (
	alwaysOnMonitorInterval = 10 * time.Second
	alwaysOnRestoreTimeout  = 30 * time.Second
)

// RunAlwaysOn reconciles Internet sessions and restores only saved Always On connections.
func (c *Connector) RunAlwaysOn(ctx context.Context, registry *mmodem.Registry) {
	c.reconcileModems(ctx, registry)

	ticker := time.NewTicker(alwaysOnMonitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case modem := <-c.recovery.alwaysOnRestore:
			c.reconcileModem(ctx, modem)
		case <-ticker.C:
			c.reconcileModems(ctx, registry)
		}
	}
}

func (c *Connector) reconcileModems(ctx context.Context, registry *mmodem.Registry) {
	if err := ctx.Err(); err != nil {
		return
	}
	modems, err := registry.Modems(ctx)
	if err != nil {
		slog.Warn("list modems for internet always on", "error", err)
		return
	}
	for _, modem := range modems {
		c.reconcileModem(ctx, modem)
	}
}

func (c *connectionRecovery) requestAlwaysOnRestore(modem *mmodem.Modem) {
	if modem == nil {
		return
	}
	select {
	case c.alwaysOnRestore <- modem:
	default:
		// The periodic pass remains the source of truth if several modem changes
		// fill the wake-up queue at once.
	}
}

func (c *Connector) reconcileModem(ctx context.Context, modem *mmodem.Modem) {
	if modem == nil || ctx.Err() != nil {
		return
	}
	restoreCtx, cancel := context.WithTimeout(ctx, alwaysOnRestoreTimeout)
	defer cancel()
	if err := c.restoreAlwaysOn(restoreCtx, modem); err != nil {
		slog.Warn("reconcile internet connection", "imei", modem.EquipmentIdentifier, "error", err)
	}
}

func (c *Connector) restoreAlwaysOn(ctx context.Context, modem *mmodem.Modem) error {
	access := modemAccess{modem: modem}
	lock := c.sessions.modemLock(access.id())
	// A busy modem can wait for the next pass. Read the active card's settings
	// under the same lock used by manual connect and disconnect.
	if !lock.TryAcquire(1) {
		return nil
	}
	defer lock.Release(1)
	target := modem.SIMIdentity()
	prefs, alwaysOn, err := c.loadAlwaysOnStateForProfile(ctx, target.ICCID)
	if err != nil {
		return fmt.Errorf("load always on state: %w", err)
	}
	if !access.matches(target) {
		return nil
	}
	if !alwaysOn {
		// Keep manual sessions under observation too, but don't open an
		// adapter or touch host state for an idle modem on every pass.
		if c.sessions.qmapConnection(modem) != nil {
			return nil
		}
		tracked, found := c.sessions.connection(access.id())
		if found {
			prefs = tracked.prefs
		} else {
			if modem.Snapshot().Status.OwnBearers == 0 {
				return nil
			}
			prefs = c.preferenceForProfile(ctx, access.id(), target.ICCID)
		}
	}
	airplaneMode, err := c.airplaneModeEnabled(ctx, modem)
	if err != nil || airplaneMode || !access.matches(target) {
		return err
	}
	if alwaysOn && (prefs.DualDialEnabled || modem.PrimaryPortType() == wwanmodem.PortQMI && c.sessions.qmapEnabledFor(access.id())) {
		if q := c.sessions.qmapConnectionFor(access.id(), access.generation(), target); q != nil {
			if q.dual != nil && q.primary.tracked.prefs.AlwaysOn {
				return q.dual.retrySecond(ctx, c, q)
			}
			return nil
		}
		_, err := c.connectLocked(ctx, access, target, prefs, connectPersistent)
		return err
	}
	return c.reconcileBearer(ctx, access, target, prefs, alwaysOn)
}

func (c *Connector) loadAlwaysOnStateForProfile(ctx context.Context, profileID string) (Preferences, bool, error) {
	prefs, ok, err := c.loadInternetPreferences(ctx, profileID)
	if !ok || !prefs.AlwaysOn {
		return Preferences{}, false, err
	}
	return prefs, true, nil
}
