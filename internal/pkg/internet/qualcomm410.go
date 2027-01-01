package internet

import (
	"context"
	"errors"
	"fmt"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
)

const qualcomm410CleanupTimeout = time.Minute

type qualcomm410Ops struct {
	openLease         func(context.Context) (qualcomm410DataFormatLease, error)
	validateLayout    func(*mmodem.Modem) error
	currentBearer     func(context.Context, internetModem) (bearerState, error)
	cleanupStaleState func(context.Context, *Connector, string) error
	reconnectBearer   func(context.Context, *Connector, internetModem, Preferences) error
	disconnectBearer  func(context.Context, *Connector, internetModem) error
}

func defaultQualcomm410Ops() qualcomm410Ops {
	return qualcomm410Ops{
		openLease: func(ctx context.Context) (qualcomm410DataFormatLease, error) {
			return modemlink.OpenQualcomm410RawIPLease(ctx)
		},
		validateLayout: mmodem.ValidateQualcomm410ModemLayout,
		currentBearer:  currentBearer,
		cleanupStaleState: func(ctx context.Context, connector *Connector, modemID string) error {
			defer connector.host.lockRoutes()()
			return connector.host.cleanupStaleConnectionState(ctx, modemID, mmodem.Qualcomm410InternetInterface)
		},
		reconnectBearer: func(ctx context.Context, connector *Connector, access internetModem, prefs Preferences) error {
			_, err := connector.connectBearerLocked(ctx, access, access.simIdentity(), prefs, connectPersistent)
			return err
		},
		disconnectBearer: func(ctx context.Context, connector *Connector, access internetModem) error {
			return connector.disconnect(ctx, access, false)
		},
	}
}

func (ops qualcomm410Ops) withDefaults() qualcomm410Ops {
	defaults := defaultQualcomm410Ops()
	if ops.openLease == nil {
		ops.openLease = defaults.openLease
	}
	if ops.validateLayout == nil {
		ops.validateLayout = defaults.validateLayout
	}
	if ops.currentBearer == nil {
		ops.currentBearer = defaults.currentBearer
	}
	if ops.cleanupStaleState == nil {
		ops.cleanupStaleState = defaults.cleanupStaleState
	}
	if ops.reconnectBearer == nil {
		ops.reconnectBearer = defaults.reconnectBearer
	}
	if ops.disconnectBearer == nil {
		ops.disconnectBearer = defaults.disconnectBearer
	}
	return ops
}

// SelectQualcomm410Mode records how the next Internet bearer must be
// configured without opening DATA5 or changing an existing bearer.
func (c *Connector) SelectQualcomm410Mode(modem *mmodem.Modem) error {
	if modem == nil {
		return ErrModemRequired
	}
	if err := c.qualcomm410OperationSet().validateLayout(modem); err != nil {
		return fmt.Errorf("validate Qualcomm 410 layout: %w", err)
	}
	modemID := modem.EquipmentIdentifier
	defer c.sessions.lockModem(modemID)()

	state := c.sessions.qualcomm410StateFor(modemID)
	state.generation = modem.Generation()
	state.selected = true
	c.sessions.setQualcomm410State(modemID, state)
	return nil
}

// SetQualcomm410Enabled switches the process-owned bearer into or out of the
// Qualcomm 410 DATA5 data-plane mode. Connect acquires the WDA data-format
// lease before creating the WDS bearer.
func (c *Connector) SetQualcomm410Enabled(ctx context.Context, modem *mmodem.Modem, enabled bool) error {
	if modem == nil {
		return ErrModemRequired
	}
	modemID := modem.EquipmentIdentifier
	unlock, lockErr := c.sessions.acquireModem(ctx, modemID)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()

	if err := c.bindQualcomm410Generation(modemID, modem.Generation()); err != nil {
		return err
	}
	state := c.sessions.qualcomm410StateFor(modemID)
	access := modemAccess{modem: modem}
	if state.reconnectPending && state.reconnectProfileID != access.profileID() {
		state.clearReconnect()
		c.sessions.setQualcomm410State(modemID, state)
	}
	if !enabled && !state.selected && state.lease == nil && !state.reconnectPending {
		return nil
	}

	if enabled {
		if err := c.qualcomm410OperationSet().validateLayout(modem); err != nil {
			return fmt.Errorf("validate Qualcomm 410 layout: %w", err)
		}
		if state.selected && state.lease != nil {
			if state.reloadPending {
				return c.resumeQualcomm410AfterReloadLocked(ctx, access)
			}
			if state.reconnectPending {
				if err := c.retryQualcomm410ReconnectLocked(ctx, access, state); err != nil {
					return fmt.Errorf("reconnect Internet bearer for Qualcomm 410: %w", err)
				}
				return nil
			}
			return c.ensureQualcomm410BearerLocked(ctx, access)
		}
		return c.enableQualcomm410Locked(ctx, access, state)
	}
	return c.disableQualcomm410Locked(ctx, access, state)
}

func (c *Connector) enableQualcomm410Locked(ctx context.Context, access internetModem, previous qualcomm410State) error {
	state := previous
	var err error
	if state.reloadPending {
		state, err = c.prepareQualcomm410AfterReloadLocked(ctx, access, state)
		if err != nil {
			return err
		}
	}
	if state.reconnectPending && !state.selected {
		// A failed switch back to the normal bearer leaves reconnect pending.
		// Re-enabling means that retry must use the Qualcomm 410 path.
		state.selected = true
		c.sessions.setQualcomm410State(access.id(), state)
	}
	if !state.reconnectPending {
		current, currentErr := c.qualcomm410OperationSet().currentBearer(ctx, access)
		if currentErr != nil {
			return fmt.Errorf("read Internet bearer before acquiring Qualcomm 410 WDA lease: %w", currentErr)
		}
		if !current.connected {
			// The mode is selected now; Connect acquires the WDA lease immediately
			// before it creates the next WDS bearer.
			state.selected = true
			c.sessions.setQualcomm410State(access.id(), state)
			return nil
		}
		state.scheduleReconnect(access.profileID(), c.bearerMigrationPreferences(ctx, access, current.bearer))
		if err := c.qualcomm410OperationSet().disconnectBearer(ctx, c, access); err != nil {
			return fmt.Errorf("disconnect Internet bearer before acquiring Qualcomm 410 WDA lease: %w", err)
		}
		state.selected = true
		c.sessions.setQualcomm410State(access.id(), state)
	}

	if err := c.prepareQualcomm410DataPathLocked(ctx, access.id()); err != nil {
		return err
	}
	state = c.sessions.qualcomm410StateFor(access.id())

	if state.reconnectPending {
		if err := c.retryQualcomm410ReconnectLocked(ctx, access, state); err != nil {
			return fmt.Errorf("reconnect Internet bearer for Qualcomm 410: %w", err)
		}
		return nil
	}
	return c.ensureQualcomm410BearerLocked(ctx, access)
}

func (c *Connector) ensureQualcomm410BearerLocked(ctx context.Context, access internetModem) error {
	current, err := c.qualcomm410OperationSet().currentBearer(ctx, access)
	if err != nil {
		return fmt.Errorf("read Internet bearer before enabling Qualcomm 410: %w", err)
	}
	if !current.connected {
		return nil
	}
	if tracked, ok := c.sessions.connection(access.id()); ok && tracked.bearerPath == current.bearer.Path() && len(tracked.peers) > 0 {
		return nil
	}
	prefs := c.bearerMigrationPreferences(ctx, access, current.bearer)
	if err := c.qualcomm410OperationSet().disconnectBearer(ctx, c, access); err != nil {
		return fmt.Errorf("disconnect Internet bearer before enabling Qualcomm 410: %w", err)
	}
	state := c.sessions.qualcomm410StateFor(access.id())
	state.scheduleReconnect(access.profileID(), prefs)
	c.sessions.setQualcomm410State(access.id(), state)
	if err := c.retryQualcomm410ReconnectLocked(ctx, access, state); err != nil {
		return fmt.Errorf("reconnect Internet bearer for Qualcomm 410: %w", err)
	}
	return nil
}

func (c *Connector) disableQualcomm410Locked(ctx context.Context, access internetModem, state qualcomm410State) error {
	if !state.selected && state.lease == nil {
		if state.reconnectPending {
			if err := c.retryQualcomm410ReconnectLocked(ctx, access, state); err != nil {
				return fmt.Errorf("restore normal Internet bearer: %w", err)
			}
		}
		return nil
	}

	current, err := c.qualcomm410OperationSet().currentBearer(ctx, access)
	if err != nil {
		return fmt.Errorf("read Internet bearer before disabling Qualcomm 410: %w", err)
	}
	reconnect := current.connected || state.reconnectPending
	prefs := state.reconnectPreferences
	if current.connected {
		prefs = c.bearerMigrationPreferences(ctx, access, current.bearer)
	}
	_, tracked := c.sessions.connection(access.id())
	if !tracked && current.bearer == nil {
		if err := c.qualcomm410OperationSet().cleanupStaleState(ctx, c, access.id()); err != nil {
			return fmt.Errorf("clean stale Qualcomm 410 Internet network: %w", err)
		}
	} else if err := c.qualcomm410OperationSet().disconnectBearer(ctx, c, access); err != nil {
		return fmt.Errorf("disconnect Qualcomm 410 Internet bearer: %w", err)
	}

	closeErr := state.releaseLease()
	if closeErr != nil {
		closeErr = fmt.Errorf("release Qualcomm 410 Internet WDA lease: %w", closeErr)
	}
	next := qualcomm410State{}
	if reconnect {
		next.scheduleReconnect(access.profileID(), prefs)
	}
	c.sessions.setQualcomm410State(access.id(), next)
	if !reconnect {
		return closeErr
	}
	connectErr := c.retryQualcomm410ReconnectLocked(ctx, access, next)
	if connectErr != nil {
		connectErr = fmt.Errorf("restore normal Internet bearer: %w", connectErr)
	}
	return errors.Join(closeErr, connectErr)
}

func qualcomm410CleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), qualcomm410CleanupTimeout)
}
