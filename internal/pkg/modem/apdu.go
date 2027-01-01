package modem

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/damonto/euicc-go/driver"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

const channelOpenTimeout = 30 * time.Second

// ErrAIDNotSupported indicates that the card rejected application selection.
var ErrAIDNotSupported = errors.New("AID is not supported")

// ErrReaderNotReady indicates a busy reader or an incomplete activation.
var ErrReaderNotReady = errors.New("eUICC reader busy or not ready")

// ErrProvisioningUnsupported means the reader lacks online RSP support.
var ErrProvisioningUnsupported = errors.New("eUICC reader does not support online provisioning")

// ErrOperationUncertain means the card may have committed an operation.
// Verify the resulting state without replaying the command.
var ErrOperationUncertain = errors.New("eUICC operation outcome uncertain")

// CardReader identifies how an eUICC is reached on a physical SIM slot.
// A managed reader owns SIM refresh and the lifetime of each channel.
type CardReader struct {
	Slot    uint8
	Managed bool
}

// CardReader checks ownership of the selected slot. An error must stop
// the operation even if another transport could open a channel.
func (m *Modem) CardReader(ctx context.Context, slot uint8) (CardReader, error) {
	return m.probeReader(ctx, slot, false)
}

// ActiveCardReader checks ownership without opening a logical channel.
// A transfer that already uses a lease can check provisioning on that lease.
func (m *Modem) ActiveCardReader(ctx context.Context) (CardReader, error) {
	slot, err := ActiveSIMSlot(m)
	if err != nil {
		return CardReader{}, err
	}
	return m.CardReader(ctx, slot)
}

// ProvisioningReader identifies the active reader and, for a managed
// reader, verifies online RSP support before either subscription changes.
func (m *Modem) ProvisioningReader(ctx context.Context) (CardReader, error) {
	slot, err := ActiveSIMSlot(m)
	if err != nil {
		return CardReader{}, err
	}
	return m.probeReader(ctx, slot, true)
}

// IsManagedChannel reports whether the opened channel belongs to a
// managed reader. Ownership can change between discovery and open.
func IsManagedChannel(channel driver.SmartCardChannel) bool {
	reader, ok := channel.(interface{ ManagedReader() bool })
	return ok && reader.ManagedReader()
}

// CheckProvisioning checks online RSP on the exact managed channel
// that will carry the operation. A previous probe cannot authorize it.
func CheckProvisioning(ctx context.Context, channel driver.SmartCardChannel) error {
	reader, ok := channel.(interface{ CheckProvisioning(context.Context) error })
	if !ok {
		return ErrProvisioningUnsupported
	}
	return reader.CheckProvisioning(ctx)
}

type simCleanupKey struct{}

// WithSIMOperation ties a request to a SIM activation. A request timeout
// must allow channel cleanup, but a subsequent SIM change must still stop it.
// The request context alone records only the first cancellation.
func WithSIMOperation(parent context.Context) (context.Context, context.CancelCauseFunc) {
	cleanup, invalidate := context.WithCancelCause(context.WithoutCancel(parent))
	ctx, cancel := context.WithCancelCause(context.WithValue(parent, simCleanupKey{}, cleanup))
	return ctx, func(cause error) {
		if errors.Is(cause, ErrSIMActivationChanged) {
			invalidate(cause)
		}
		cancel(cause)
	}
}

// SIMCleanupContext ignores caller cancellation while retaining SIM removal.
// The channel driver supplies the timeout for the cleanup request.
func SIMCleanupContext(ctx context.Context) context.Context {
	if errors.Is(context.Cause(ctx), ErrSIMActivationChanged) {
		return ctx
	}
	if cleanup, ok := ctx.Value(simCleanupKey{}).(context.Context); ok {
		return cleanup
	}
	return context.WithoutCancel(ctx)
}

// OpenAPDUChannel returns a caller-owned channel to the reserved physical SIM
// slot. The caller must select and reserve the slot before opening a channel.
func (m *Modem) OpenAPDUChannel(ctx context.Context, slot uint8) (driver.SmartCardChannel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	port, err := m.PrimaryControlPort()
	if errors.Is(err, errModemRequired) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("select APDU control port: %w", wwanmodem.ErrNotSupported)
	}
	local, err := m.vestaChannel(ctx, port, slot)
	if err != nil {
		return nil, fmt.Errorf("discover managed APDU channel: %w", err)
	}
	if local != nil {
		return local, nil
	}
	if m.core == nil {
		return nil, errors.New("open APDU channel: wwan modem is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, channelOpenTimeout)
	defer cancel()
	m.Logger().Debug("open modem APDU channel", "port", port.Device, "slot", slot)
	if port.PortType == wwanmodem.PortQMI {
		// Qualcomm UIM APDUs address logical slot 1. The caller has already
		// selected the physical SIM, so this channel must not activate it again.
		client, err := m.OpenQMIClient(ctx, 1)
		if err != nil {
			return nil, fmt.Errorf("open QMI APDU client: %w", err)
		}
		channel, err := newQMILPAChannel(client)
		if err != nil {
			return nil, errors.Join(err, client.Close())
		}
		return channel, nil
	}
	client, err := m.OpenMBIMClient(ctx, slot)
	if err != nil {
		return nil, fmt.Errorf("open MBIM APDU client: %w", err)
	}
	channel, err := newMBIMLPAChannel(client)
	if err != nil {
		return nil, errors.Join(err, client.Close())
	}
	return channel, nil
}
