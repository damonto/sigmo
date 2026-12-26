package lpa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/damonto/euicc-go/driver"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

// ChannelConfig identifies the reader, application, and transport settings.
type ChannelConfig struct {
	LockKey  string
	ConfigID string
	AID      []byte
	Settings *settings.Settings
	Logger   *slog.Logger

	// Drivers with typed SELECT failures can stop probing on unrelated errors.
	requireAIDRejection bool
}

// ChannelFactory creates a fresh smart-card channel for one LPA initialization
// attempt. The caller transfers the returned channel to euicc-go's LPA client.
type ChannelFactory func(context.Context) (driver.SmartCardChannel, error)

var (
	ErrNoSupportedAID          = errors.New("no supported ISD-R AID found or it's not an eUICC")
	errAIDNotSupported         = modem.ErrAIDNotSupported
	errCacheableNoSupportedAID = errors.New("all ISD-R supportedAIDs are unsupported")
)

type channelReservation struct {
	slot           uint8
	key            string
	releaseSIMSlot func()
}

// Reserve the active SIM before taking the operation lock, matching pool leases.
func reserveChannel(ctx context.Context, m *modem.Modem) (channelReservation, error) {
	if m == nil {
		return channelReservation{}, errors.New("modem is required")
	}
	releaseSIMSlot, err := m.ReserveSIMSlot(ctx)
	if err != nil {
		return channelReservation{}, fmt.Errorf("reserve LPA SIM slot: %w", err)
	}
	slot, err := modem.ActiveSIMSlot(m)
	if err != nil {
		releaseSIMSlot()
		return channelReservation{}, err
	}
	key := lpaLockKey(m, slot)
	if err := operationLocks.LockContext(ctx, key); err != nil {
		releaseSIMSlot()
		return channelReservation{}, fmt.Errorf("reserve LPA client: %w", err)
	}
	return channelReservation{slot: slot, key: key, releaseSIMSlot: releaseSIMSlot}, nil
}

func (r channelReservation) release() {
	operationLocks.Unlock(r.key)
	releaseReservation(r.releaseSIMSlot)
}

// NewChannel opens the active slot and returns an idempotent release function.
func NewChannel(ctx context.Context, m *modem.Modem) (driver.SmartCardChannel, func(), error) {
	reservation, err := reserveChannel(ctx, m)
	if err != nil {
		return nil, nil, err
	}
	ch, err := m.OpenAPDUChannel(ctx, reservation.slot)
	if err != nil {
		reservation.release()
		return nil, nil, err
	}
	locked := &lockedChannel{SmartCardChannel: ch, reservation: reservation}
	logger := m.Logger()
	release := func() {
		if err := locked.Disconnect(); err != nil {
			logger.Debug("disconnect LPA channel", "error", err)
		}
	}
	return locked, release, nil
}

type lockedChannel struct {
	driver.SmartCardChannel
	reservation channelReservation
	once        sync.Once
}

func (c *lockedChannel) Disconnect() error {
	var err error
	c.once.Do(func() {
		err = c.SmartCardChannel.Disconnect()
		c.reservation.release()
	})
	return err
}

func (c *lockedChannel) CloseLogicalChannel(channel byte) error {
	if err := c.SmartCardChannel.CloseLogicalChannel(channel); err != nil {
		return errors.Join(err, c.Disconnect())
	}
	return nil
}

func createChannel(ctx context.Context, m *modem.Modem) (driver.SmartCardChannel, error) {
	slot, err := modem.ActiveSIMSlot(m)
	if err != nil {
		return nil, err
	}
	return m.OpenAPDUChannel(ctx, slot)
}
