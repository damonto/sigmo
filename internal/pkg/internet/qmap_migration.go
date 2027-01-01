package internet

import (
	"context"
	"errors"
	"fmt"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
)

func (c *modemSessions) qmapEnabledFor(modemID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modems[modemID]
	return state != nil && state.qmapEnabled
}

// A reset can leave a normal bearer pending only while QMAP is disabled.
func (c *modemSessions) setQMAPMode(modemID string, enabled bool, pending *profilePreferences) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modemStateLocked(modemID)
	state.qmapEnabled = enabled
	state.pendingNormal = pending
}

func (c *modemSessions) qmapPendingNormalFor(modemID string) (profilePreferences, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modems[modemID]
	if state == nil || state.pendingNormal == nil {
		return profilePreferences{}, false
	}
	return *state.pendingNormal, true
}

// SetQMAPEnabled migrates an existing Internet connection between the normal
// process-owned bearer and QMAP. Firmware that cannot leave QMAP in place is
// reset, then the replacement-device path restores the normal bearer.
func (c *Connector) SetQMAPEnabled(ctx context.Context, modem *mmodem.Modem, enabled bool) error {
	if modem == nil {
		return ErrModemRequired
	}
	if modem.PrimaryPortType() != wwanmodem.PortQMI {
		return nil
	}
	modemID := modem.EquipmentIdentifier
	unlock, lockErr := c.sessions.acquireModem(ctx, modemID)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	// IMS demand can change independently of an active dual Internet session.
	if current := c.sessions.qmapConnection(modem); current != nil && current.dual != nil {
		if !enabled && c.sessions.qmapEnabledFor(modemID) {
			// IMS stopped. Release only its mux and leave the data format in place.
			if err := c.removeQMAPMuxes(modem, modemlink.IMSQMAPMuxID); err != nil {
				return err
			}
		}
		c.sessions.setQMAPMode(modemID, enabled, nil)
		return nil
	}
	if !enabled {
		if pending, ok := c.sessions.qmapPendingNormalFor(modemID); ok {
			return c.resumeBearerAfterReset(ctx, modem, pending)
		}
	}
	if c.sessions.qmapEnabledFor(modemID) == enabled {
		return nil
	}
	if enabled {
		return c.enableQMAPLocked(ctx, modem)
	}
	return c.disableQMAPLocked(ctx, modem)
}

func (c *Connector) resumeBearerAfterReset(ctx context.Context, modem *mmodem.Modem, pending profilePreferences) error {
	target := modem.SIMIdentity()
	if err := c.removeManagedQMAPMuxes(modem); err != nil {
		return err
	}
	if err := c.qmapOperationSet().restoreFormat(ctx, modem); err != nil {
		return err
	}
	if pending.profileID == target.ICCID {
		if _, err := c.connectBearerLocked(ctx, modemAccess{modem: modem}, target, pending.prefs, connectPersistent); err != nil {
			return err
		}
	}
	c.sessions.setQMAPMode(modem.EquipmentIdentifier, false, nil)
	return nil
}

func (c *Connector) enableQMAPLocked(ctx context.Context, modem *mmodem.Modem) error {
	access := modemAccess{modem: modem}
	target := access.simIdentity()
	current, err := currentBearer(ctx, access)
	if err != nil {
		return fmt.Errorf("read Internet bearer before enabling QMAP: %w", err)
	}
	if !current.connected {
		if err := c.cleanupStaleQMAPInternet(ctx, modem); err != nil {
			return fmt.Errorf("cleanup stale QMAP Internet before enabling: %w", err)
		}
		c.sessions.setQMAPMode(access.id(), true, nil)
		return nil
	}
	prefs := c.bearerMigrationPreferences(ctx, access, current.bearer)
	if err := c.disconnect(ctx, access, false); err != nil {
		return fmt.Errorf("disconnect Internet bearer before enabling QMAP: %w", err)
	}
	if _, err := c.connectQMAPSessionLocked(ctx, modem, target, prefs, connectPersistent); err != nil {
		_, restoreErr := c.connectBearerLocked(ctx, access, target, prefs, connectPersistent)
		return errors.Join(fmt.Errorf("connect Internet over QMAP: %w", err), restoreErr)
	}
	c.sessions.setQMAPMode(access.id(), true, nil)
	return nil
}

func (c *Connector) disableQMAPLocked(ctx context.Context, modem *mmodem.Modem) error {
	access := modemAccess{modem: modem}
	target := access.simIdentity()
	modemID := access.id()
	var pending *profilePreferences
	if connection := c.sessions.qmapConnectionFor(modemID, access.generation(), target); connection != nil {
		// Keep the original SIM with its settings across a firmware reset.
		pending = &profilePreferences{profileID: connection.primary.tracked.activation.ICCID, prefs: connection.primary.tracked.prefs}
		if err := c.disconnectQMAPLocked(ctx, modem); err != nil {
			return fmt.Errorf("disconnect QMAP Internet before restoring bearer: %w", err)
		}
	}
	rollback := func(cause error) error {
		c.sessions.setQMAPMode(modemID, true, nil)
		if pending == nil {
			return cause
		}
		_, err := c.connectQMAPSessionLocked(ctx, modem, target, pending.prefs, connectPersistent)
		return errors.Join(cause, err)
	}
	if err := c.removeManagedQMAPMuxes(modem); err != nil {
		return rollback(fmt.Errorf("remove QMAP mux interfaces: %w", err))
	}
	ops := c.qmapOperationSet()
	if err := ops.restoreFormat(ctx, modem); err != nil {
		if !errors.Is(err, qcom.QMIErrorInternal) {
			return rollback(fmt.Errorf("restore non-QMAP data format: %w", err))
		}
		c.sessions.setQMAPMode(modemID, false, pending)
		if err := ops.resetModem(ctx, modem); err != nil {
			return rollback(fmt.Errorf("reset modem for non-QMAP mode: %w", err))
		}
		return nil
	}
	if pending != nil {
		if _, err := c.connectBearerLocked(ctx, access, target, pending.prefs, connectPersistent); err != nil {
			return rollback(fmt.Errorf("restore Internet bearer: %w", err))
		}
	}
	c.sessions.setQMAPMode(modemID, false, nil)
	return nil
}

func (c *Connector) removeManagedQMAPMuxes(modem *mmodem.Modem) error {
	return c.removeQMAPMuxes(modem, internetQMAPMuxID, modemlink.IMSQMAPMuxID)
}

func (c *Connector) cleanupStaleQMAPInternet(ctx context.Context, modem *mmodem.Modem) error {
	defer c.host.lockRoutes()()
	modemID := ""
	if modem != nil {
		modemID = modem.EquipmentIdentifier
	}
	routeErr := restoreStaleDefaultRouteStatesWithStore(ctx, c.host.persistence, routeStateRestoreTarget{
		modemID: modemID,
	}, c.host.routeOperationSet())
	muxErr := c.removeQMAPMuxes(modem, internetQMAPMuxID)
	return errors.Join(routeErr, muxErr)
}
