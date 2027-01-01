package simprofile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/damonto/sigmo/internal/pkg/carrier"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modemtask"
	"github.com/damonto/sigmo/internal/pkg/phonenumber"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

// Subscribe restores numbers and records slot observations at startup and on modem changes.
func Subscribe(ctx context.Context, registry modemtask.Registry, store *storage.Store) (func(), error) {
	var mu sync.Mutex
	record := func(current *modem.Modem) error {
		if current == nil {
			return nil
		}
		// Read after taking the lock so startup and delayed events cannot overwrite
		// a newer observation. Retired modem generations must never update history.
		mu.Lock()
		defer mu.Unlock()
		present, err := registry.Modems(ctx)
		if err != nil {
			return fmt.Errorf("list modems for SIM profiles: %w", err)
		}
		for _, active := range present {
			if active != current {
				continue
			}
			_, err := recordSlots(ctx, store, current)
			if errors.Is(err, modem.ErrSIMActivationChanged) {
				return nil
			}
			return err
		}
		return nil
	}
	unsubscribe, err := registry.Subscribe(ctx, func(event modem.ModemEvent) error {
		switch event.Type {
		case modem.ModemEventAdded, modem.ModemEventChanged, modem.ModemEventSIMChanged, modem.ModemEventNumberChanged:
			return record(event.Modem)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("subscribe SIM profile updates: %w", err)
	}
	present, err := registry.Modems(ctx)
	if err != nil {
		unsubscribe()
		return nil, fmt.Errorf("list initial SIM profiles: %w", err)
	}
	for _, current := range present {
		if err := record(current); err != nil {
			unsubscribe()
			return nil, fmt.Errorf("record initial SIM profile: %w", err)
		}
	}
	return unsubscribe, nil
}

// recordSlots serializes the active observation with number edits and SIM changes.
// An inactive slot has no reliable ATR or phone number.
func recordSlots(ctx context.Context, store *storage.Store, device *modem.Modem) (modem.ModemSnapshot, error) {
	snapshot := device.Snapshot()
	id := device.EquipmentIdentifier
	target := snapshot.SIMIdentity
	if device.Retired() || device.SIMReloadPending() {
		return snapshot, modem.ErrSIMActivationChanged
	}
	if target.ICCID == "" {
		return snapshot, store.RecordSIMProfiles(ctx, slotRecords(id, snapshot))
	}
	err := device.RestoreStoredNumber(target, func(current modem.ModemSnapshot) (string, error) {
		snapshot = current
		if err := store.RecordSIMProfiles(ctx, slotRecords(id, current)); err != nil {
			return "", err
		}
		numbers, err := store.SIMProfileNumbers(ctx, []string{target.ICCID})
		region := carrier.Lookup(current.SIM.OperatorIdentifier).Region
		return phonenumber.NormalizeOwnNumber(numbers[target.ICCID], region), err
	})
	return snapshot, err
}

func slotRecords(id string, snapshot modem.ModemSnapshot) []storage.SIMProfile {
	var records []storage.SIMProfile
	for _, slot := range snapshot.Slots {
		if slot == nil || slot.Identifier == "" || slot.Identifier == snapshot.SIMIdentity.ICCID || slot.Active {
			continue
		}
		records = append(records, storage.SIMProfile{ProfileID: slot.Identifier, ModemID: id, Region: carrier.Lookup(slot.OperatorIdentifier).Region})
	}
	if snapshot.SIMIdentity.ICCID == "" {
		return records
	}
	sim := snapshot.SIM
	operator := carrier.Lookup(sim.OperatorIdentifier)
	profile := storage.SIMProfile{ProfileID: snapshot.SIMIdentity.ICCID, ModemID: id, Region: operator.Region}
	if number := phonenumber.NormalizeOwnNumber(snapshot.CardNumber, operator.Region); strings.HasPrefix(number, "+") {
		profile.Number = number
	}
	switch snapshot.SIMKind() {
	case modem.SIMKindEUICC:
		profile.Kind = storage.ProfileKindESIM
	case modem.SIMKindPhysical:
		profile.Kind = storage.ProfileKindPhysical
		profile.Label = sim.OperatorName
		if profile.Label == "" {
			profile.Label = operator.Name
		}
	}
	return append(records, profile)
}
