package stk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	usim "github.com/damonto/wwan-go/sim"
	usimcard "github.com/damonto/wwan-go/sim/card"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

// OpenCard opens a menu session. Only its initial SIM file reads yield to
// foreground operations. The caller owns the returned card until Close.
func OpenCard(ctx context.Context, modem *mmodem.Modem) (Card, error) {
	if modem == nil {
		return Card{}, errModemRequired
	}
	return openCard(ctx, modem, func() (usimcard.Reader, error) {
		device, err := mmodem.OpenDevice(modem)
		if err != nil {
			return nil, fmt.Errorf("open device: %w", err)
		}
		// CAT setup can change modem configuration, so it uses the session
		// context even when foreground work interrupts file loading.
		return device.USIMWithCAT(ctx, terminalCATProfile())
	})
}

func openCard(ctx context.Context, modem *mmodem.Modem, openReader func() (usimcard.Reader, error)) (Card, error) {
	var reader usimcard.Reader
	var card Card
	err := modem.ReadSIMInBackground(ctx, func(readCtx context.Context) error {
		var err error
		reader, err = openReader()
		if err != nil {
			return fmt.Errorf("open device USIM reader: %w", err)
		}
		if err := readCtx.Err(); err != nil {
			return err
		}
		card, err = loadCard(readCtx, reader)
		return err
	})
	if err == nil {
		return card, nil
	}
	// Cancellation can arrive after loadCard succeeds. Keep ownership here
	// until ReadSIMInBackground has accepted the result.
	if reader != nil {
		if closeErr := reader.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close USIM reader: %w", closeErr))
		}
	}
	return Card{}, err
}

func loadCard(ctx context.Context, reader usimcard.Reader) (Card, error) {
	// The library logs subscriber identities while loading SIM files.
	card, err := usim.New(ctx, reader, slog.New(slog.DiscardHandler))
	if err != nil {
		return Card{}, fmt.Errorf("open USIM card: %w", err)
	}
	stk, err := card.STK()
	if err != nil {
		return Card{}, err
	}
	var ready <-chan struct{}
	if source, ok := reader.(interface{ CATReady() <-chan struct{} }); ok {
		ready = source.CATReady()
	}
	return Card{
		ICCID: card.ICCID(),
		STK:   stk,
		Ready: ready,
		Close: card.Close,
	}, nil
}
