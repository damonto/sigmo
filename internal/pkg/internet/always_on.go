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

func (c *Connector) RunAlwaysOn(ctx context.Context, registry *mmodem.Registry) {
	c.restoreAlwaysOnModems(ctx, registry)

	ticker := time.NewTicker(alwaysOnMonitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case modem := <-c.alwaysOnRestore:
			c.restoreAlwaysOnModem(ctx, modem)
		case <-ticker.C:
			c.restoreAlwaysOnModems(ctx, registry)
		}
	}
}

func (c *Connector) restoreAlwaysOnModems(ctx context.Context, registry *mmodem.Registry) {
	if err := ctx.Err(); err != nil {
		return
	}
	modems, err := registry.Modems(ctx)
	if err != nil {
		slog.Warn("list modems for internet always on", "error", err)
		return
	}
	for _, modem := range modems {
		c.restoreAlwaysOnModem(ctx, modem)
	}
}

func (c *Connector) requestAlwaysOnRestore(modem *mmodem.Modem) {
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

func (c *Connector) restoreAlwaysOnModem(ctx context.Context, modem *mmodem.Modem) {
	if modem == nil || ctx.Err() != nil {
		return
	}
	restoreCtx, cancel := context.WithTimeout(ctx, alwaysOnRestoreTimeout)
	defer cancel()
	if err := c.restoreAlwaysOn(restoreCtx, modem); err != nil {
		slog.Warn("restore internet always on connection", "imei", modem.EquipmentIdentifier, "error", err)
	}
}

func (c *Connector) restoreAlwaysOn(ctx context.Context, modem *mmodem.Modem) error {
	access := modemAccess{modem: modem}
	lock := c.modemLock(access.id())
	// A busy modem can wait for the next pass. Read the active card's settings
	// under the same lock used by manual connect and disconnect.
	if !lock.TryAcquire(1) {
		return nil
	}
	defer lock.Release(1)
	target := modem.SIMIdentity()
	prefs, ok, err := c.loadAlwaysOnStateForProfile(ctx, target.ICCID)
	if err != nil {
		return fmt.Errorf("load always on state: %w", err)
	}
	if !ok || !modem.MatchesSIMActivation(target) {
		return nil
	}
	airplaneMode, err := c.airplaneModeEnabled(ctx, modem)
	if err != nil || airplaneMode {
		return err
	}
	if !modem.MatchesSIMActivation(target) {
		return nil
	}
	if access.modem.PrimaryPortType() == wwanmodem.PortQMI && c.qmapEnabledFor(access.id()) {
		if c.qmapConnectionFor(access.id(), access.generation(), target.ICCID) != nil {
			return nil
		}
		if _, err := c.connectQMAPSessionLocked(ctx, access.modem, target, prefs, connectPersistent); err != nil {
			return fmt.Errorf("connect always on QMAP: %w", err)
		}
		return nil
	}
	current, err := currentBearer(ctx, access)
	if err != nil {
		return err
	}
	if current.bearer != nil && current.connected {
		if !modem.MatchesSIMActivation(target) {
			return nil
		}
		if tracked, ok := c.connection(access.id()); ok &&
			tracked.modemGeneration == access.generation() && tracked.profileID == target.ICCID &&
			tracked.bearerPath == current.bearer.Path() && tracked.prefs.AlwaysOn {
			return nil
		}
		return c.recoverAlwaysOn(ctx, access, current.bearer, target.ICCID, prefs)
	}

	if !modem.MatchesSIMActivation(target) {
		return nil
	}
	if _, err := c.connectBearerLocked(ctx, access, target, prefs, connectPersistent); err != nil {
		return fmt.Errorf("connect always on bearer: %w", err)
	}
	return nil
}

func (c *Connector) loadAlwaysOnStateForProfile(ctx context.Context, profileID string) (Preferences, bool, error) {
	prefs, ok, err := c.loadInternetPreferences(ctx, profileID)
	if !ok || !prefs.AlwaysOn {
		return Preferences{}, false, err
	}
	return prefs, true, nil
}

func (c *Connector) recoverAlwaysOn(ctx context.Context, modem internetModem, bearer *mmodem.Bearer, profileID string, prefs Preferences) error {
	defer c.lockRoutes()()
	modemID := modem.id()
	tracked, _, ok, err := c.recoverConnectedBearer(ctx, modem, bearer, prefs)
	if err != nil {
		return err
	}
	if !ok {
		return ErrUnsupportedIPMethod
	}
	tracked.profileID = profileID
	tracked.prefs.AlwaysOn = true
	if err := c.syncProxyPreference(ctx, modemID, tracked.interfaceName, tracked.connectionDNS(), tracked.prefs); err != nil {
		return err
	}
	if err := c.saveInternetPreferences(ctx, profileID, tracked.prefs); err != nil {
		return fmt.Errorf("sync always on state: %w", err)
	}
	c.adoptSystemDNS(ctx, modemID, tracked)
	c.storeBearerAndPreferences(modemID, tracked)
	return nil
}
