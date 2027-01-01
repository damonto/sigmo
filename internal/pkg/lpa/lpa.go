package lpa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/damonto/euicc-go/driver"
	"github.com/damonto/euicc-go/lpa"
	"github.com/damonto/sigmo/internal/pkg/keymutex"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

// operationLocks serializes LPA operations for the same modem or external reader. This is necessary
// because eUICC operations cannot safely share one underlying smart-card channel.
var operationLocks = keymutex.New()

// Client owns one connected eUICC client and its underlying smart-card
// transport. Pool callers receive a Lease instead, so Close always means
// releasing the resource owned by Client.
type Client struct {
	*clientView
	release   func()
	channel   *contextSmartCardChannel
	logger    *slog.Logger
	operation *operationContext
	shutdown  func() error
	closeOnce sync.Once
	closeErr  error
}

// New opens an LPA client on the active SIM slot. The caller must close it.
func New(ctx context.Context, m *modem.Modem, currentSettings *settings.Settings) (*Client, error) {
	return newModemClient(ctx, modemClientConfig{modem: m, settings: currentSettings})
}

// NewWithAID opens the specified application, or probes supported AIDs if empty.
func NewWithAID(ctx context.Context, m *modem.Modem, currentSettings *settings.Settings, aid []byte) (*Client, error) {
	return newModemClient(ctx, modemClientConfig{modem: m, settings: currentSettings, aid: aid})
}

type modemClientConfig struct {
	modem      *modem.Modem
	settings   *settings.Settings
	reader     modem.CardReader
	activation *modem.SIMIdentity // If set, reserve only this reader and activation.
	aid        []byte
	open       ChannelFactory
}

func newModemClient(ctx context.Context, cfg modemClientConfig) (*Client, error) {
	reservation, err := reserveChannel(ctx, cfg.modem)
	if err != nil {
		return nil, err
	}
	if cfg.activation == nil {
		cfg.reader, err = cfg.modem.CardReader(ctx, reservation.slot)
		if err != nil {
			reservation.release()
			return nil, err
		}
	} else if reservation.slot != cfg.reader.Slot || cfg.modem.SIMIdentity() != *cfg.activation {
		// Waiting for the reservation may span reactivation of the same ICCID.
		reservation.release()
		return nil, errSIMSlotChanged
	}
	instance, err := newClientForSlot(ctx, cfg)
	if err != nil {
		reservation.release()
		return nil, err
	}
	instance.release = reservation.release
	if cause := context.Cause(ctx); cause != nil {
		return nil, errors.Join(cause, instance.Close())
	}
	if cfg.activation != nil && cfg.modem.SIMIdentity() != *cfg.activation {
		return nil, errors.Join(errSIMSlotChanged, instance.discard())
	}
	return instance, nil
}

// newClientForSlot creates a client while the caller owns the modem's SIM slot
// reservation and the corresponding LPA lock.
func newClientForSlot(ctx context.Context, cfg modemClientConfig) (*Client, error) {
	if cfg.reader.Managed && len(cfg.aid) == 0 {
		cfg.aid = lpa.GSMAISDRApplicationAID
	}
	open := cfg.open
	if open == nil {
		open = func(ctx context.Context) (driver.SmartCardChannel, error) {
			return cfg.modem.OpenAPDUChannel(ctx, cfg.reader.Slot)
		}
	}
	return newWithChannelFactoryLocked(ctx, ChannelConfig{
		requireAIDRejection: cfg.reader.Managed || cfg.modem.PrimaryPortType() == wwanmodem.PortQMI,
		ConfigID:            cfg.modem.EquipmentIdentifier,
		AID:                 cfg.aid,
		Settings:            cfg.settings,
		Logger:              cfg.modem.Logger(),
	}, func(ctx context.Context) (driver.SmartCardChannel, error) {
		channel, err := open(ctx)
		if err != nil || channel == nil {
			return channel, err
		}
		if cfg.reader.Managed != modem.IsManagedChannel(channel) {
			return nil, errors.Join(errSIMSlotChanged, channel.Disconnect())
		}
		return channel, nil
	})
}

func lpaLockKey(m *modem.Modem, slot uint8) string {
	if portType := m.PrimaryPortType(); portType != wwanmodem.PortQMI && portType != wwanmodem.PortMBIM {
		return m.EquipmentIdentifier
	}
	return fmt.Sprintf("%s:%d", m.EquipmentIdentifier, slot)
}

// Close releases the client, operation lock, and SIM slot at most once.
func (l *Client) Close() error {
	return l.closeWith(func() error {
		client := l.rawClient()
		if client == nil {
			return nil
		}
		return client.Close()
	})
}

// discard releases transport resources after a SIM change has already
// invalidated the old logical channel.
func (l *Client) discard() error {
	return l.closeWith(func() error {
		if l.channel != nil {
			return l.channel.Disconnect()
		}
		if client := l.rawClient(); client != nil {
			return client.Close()
		}
		return nil
	})
}

func (l *Client) rawClient() *lpa.Client {
	if l == nil || l.clientView == nil {
		return nil
	}
	return l.clientView.client
}

func (l *Client) closeWith(closeResource func() error) error {
	if l == nil {
		return nil
	}
	l.closeOnce.Do(func() {
		if l.shutdown != nil {
			l.closeErr = l.shutdown()
		} else {
			l.closeErr = closeResource()
		}
		if l.release != nil {
			l.release()
		}
	})
	return l.closeErr
}

// Logger returns the logger used by this client.
func (l *Client) Logger() *slog.Logger {
	return l.logger
}
