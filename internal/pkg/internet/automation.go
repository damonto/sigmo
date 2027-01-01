package internet

import (
	"context"
	"errors"
	"fmt"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

const connectionCleanupTimeout = 15 * time.Second

// ErrAutomationProfileChanged means the modem no longer has the expected SIM activation.
var ErrAutomationProfileChanged = errors.New("internet SIM has changed")

// WithAutomationConnection uses the current cellular connection or owns a temporary one.
// The callback runs with the SIM and connector reserved until cleanup completes.
func (c *Connector) WithAutomationConnection(ctx context.Context, modem *mmodem.Modem, profile mmodem.SIMIdentity, use func(*Connection) error) (result error) {
	release, err := modem.ReserveSIMSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	access := modemAccess{modem: modem}
	unlock, err := c.sessions.acquireModem(ctx, access.id())
	if err != nil {
		return err
	}
	defer unlock()
	if !modem.MatchesSIMActivation(profile) {
		return ErrAutomationProfileChanged
	}
	if err := c.rejectAirplaneMode(ctx, modem); err != nil {
		return err
	}
	current, err := c.automationCurrent(ctx, access)
	if err != nil {
		return err
	}
	if current.Status == StatusConnected {
		return use(current)
	}

	prefs := c.savedPreference(ctx, access)
	prefs.DualDialEnabled = false
	prefs.SecondaryAPN = ""
	prefs.SecondaryProfile = nil
	prefs.AlwaysOn = false
	prefs.DefaultRoute = false
	prefs.ProxyEnabled = false
	current, err = c.connectLocked(ctx, access, profile, prefs, connectTemporary)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
		defer cancel()
		var err error
		if c.sessions.qmapConnection(modem) != nil {
			err = c.disconnectQMAPLocked(cleanup, modem)
		} else {
			err = c.disconnect(cleanup, access, false)
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("%w: %w", ErrAutomationConnectionCleanup, err))
		}
	}()
	return use(current)
}

// ErrAutomationConnectionCleanup means the task-owned connection could not be released.
var ErrAutomationConnectionCleanup = errors.New("temporary cellular connection cleanup failed")

// RestoreAutomationConnection restores a previously connected line if it is still selected and disconnected.
func (c *Connector) RestoreAutomationConnection(ctx context.Context, modem *mmodem.Modem, profile mmodem.SIMIdentity, prefs Preferences) error {
	release, err := modem.ReserveSIMSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	access := modemAccess{modem: modem}
	unlock, err := c.sessions.acquireModem(ctx, access.id())
	if err != nil {
		return err
	}
	defer unlock()
	if !modem.MatchesSIMActivation(profile) {
		return ErrAutomationProfileChanged
	}
	if err := c.rejectAirplaneMode(ctx, modem); err != nil {
		return err
	}
	current, err := c.automationCurrent(ctx, access)
	if err != nil {
		return err
	}
	if current.Status == StatusConnected {
		return nil
	}
	_, err = c.connectLocked(ctx, access, profile, prefs, connectPersistent)
	return err
}

func (c *Connector) automationCurrent(ctx context.Context, access modemAccess) (*Connection, error) {
	if connection := c.sessions.qmapConnection(access.modem); connection != nil {
		if connection.primary.tracked.activation != access.simIdentity() {
			return nil, ErrAutomationProfileChanged
		}
		return c.qmapConnectionResponse(access.id(), connection), nil
	}
	return c.currentLocked(ctx, access)
}
