package lpa

import (
	"context"
	"errors"
	"time"

	elpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/sigmo/internal/pkg/modem"
)

type modemFinder interface {
	Find(context.Context, string) (*modem.Modem, error)
}

// ReadInventory retries inventory reads while an assigned
// reader settles. Every attempt must acquire its own verified lease.
func ReadInventory[T any](ctx context.Context, original *modem.Modem, registry modemFinder, read func(context.Context, *modem.Modem) (*T, error)) (*T, error) {
	slot, err := modem.ActiveSIMSlot(original)
	if err != nil {
		return nil, err
	}
	result, err := read(ctx, original)
	if err == nil || original.EquipmentIdentifier == "" || !retryInventory(err, original) {
		return result, err
	}
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	timeout := 6 * time.Second
	if errors.Is(err, modem.ErrReaderBusy) {
		// The modem can keep reading files well after reporting the ICCID.
		// Keep background reads out of the gaps between retries, without
		// holding the slot while waiting for the modem to finish.
		resume := original.PauseBackgroundSIMReads()
		defer resume()
		timeout = 45 * time.Second
	}
	wait, cancel := context.WithTimeoutCause(ctx, timeout, modem.ErrReaderNotReady)
	defer cancel()
	for {
		select {
		case <-wait.Done():
			return nil, context.Cause(wait)
		case <-time.After(time.Second):
		}
		current, err := registry.Find(wait, original.EquipmentIdentifier)
		if wait.Err() != nil {
			return nil, context.Cause(wait)
		}
		if errors.Is(err, modem.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		active, err := modem.ActiveSIMSlot(current)
		if err != nil || active != slot || current.EquipmentIdentifier != original.EquipmentIdentifier ||
			current.PrimaryPortType() != original.PrimaryPortType() {
			return nil, modem.ErrSIMActivationChanged
		}
		result, err := read(wait, current)
		if wait.Err() != nil {
			return nil, context.Cause(wait)
		}
		if !retryInventory(err, current) {
			return result, err
		}
	}
}

func retryInventory(err error, device *modem.Modem) bool {
	if err == nil || errors.Is(err, elpa.ErrStateUncertain) {
		return false
	}
	if errors.Is(err, modem.ErrReaderNotReady) {
		return true
	}
	changed := errors.Is(err, errSIMSlotChanged) || errors.Is(err, modem.ErrSIMActivationChanged) || errors.Is(err, ErrModemRetired)
	return changed && device.ReaderAssigned()
}
