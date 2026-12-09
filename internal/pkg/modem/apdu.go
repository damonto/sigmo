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
