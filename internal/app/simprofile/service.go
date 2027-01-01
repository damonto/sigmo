// Package simprofile reconciles live SIM inventory with communication history.
package simprofile

import (
	"context"
	"errors"

	appesim "github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

type modemInventory interface {
	Inventory(context.Context) ([]modem.InventoryEntry, error)
	InventoryByID(context.Context, string) (modem.InventoryEntry, error)
}

type profileInventory interface {
	ProfileInventory(context.Context, *modem.Modem) (*appesim.Inventory, error)
}

// Service owns SIM availability and the validity of history handovers.
type Service struct {
	store    *storage.Store
	registry modemInventory
	esim     profileInventory
}

// New creates an inventory service; absent live sources retain access to cached history.
func New(store *storage.Store, registry *modem.Registry, esim *appesim.Service) *Service {
	s := &Service{store: store}
	if registry != nil {
		s.registry = registry
	}
	if esim != nil {
		s.esim = esim
	}
	return s
}

// List returns cached profiles or reconciles them with the live inventory.
func (s *Service) List(ctx context.Context, refresh bool) ([]storage.SIMLine, error) {
	if !refresh {
		return s.store.SIMLines(ctx)
	}
	lines, _, err := s.inventory(ctx)
	return lines, err
}

// AssignHistory validates the current target before assigning archived history.
func (s *Service) AssignHistory(ctx context.Context, sourceID, targetID string) error {
	lines, observed, err := s.inventory(ctx)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if line.ProfileID != targetID || !line.Present || line.DeletionState != storage.ProfileDeletionNone {
			continue
		}
		release, err := s.reserveCurrent(ctx, observed[line.ModemID].entry)
		if err != nil {
			return err
		}
		if release == nil {
			return storage.ErrInvalidAssignment
		}
		defer release()
		return s.store.AssignHistory(ctx, storage.HistoryAssignment{SourceProfileID: sourceID, TargetProfileID: targetID})
	}
	return storage.ErrInvalidAssignment
}

// reserveCurrent keeps the same SIM slot selected through a history update.
// A nil release means that the observation has already been superseded.
func (s *Service) reserveCurrent(ctx context.Context, observed modem.InventoryEntry) (func(), error) {
	release, err := observed.Modem.ReserveSIMSlot(ctx)
	if errors.Is(err, modem.ErrModemRetired) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	current, err := s.stillCurrent(ctx, observed)
	if !current {
		release()
		return nil, err
	}
	return release, nil
}

func (s *Service) stillCurrent(ctx context.Context, observed modem.InventoryEntry) (bool, error) {
	device := observed.Modem
	current, err := s.registry.InventoryByID(ctx, device.EquipmentIdentifier)
	if errors.Is(err, modem.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !current.Switching && current.Modem == device && !device.Retired() &&
		current.Snapshot.SIMIdentity == observed.Snapshot.SIMIdentity && !device.SIMReloadPending(), nil
}

type deviceInventory struct {
	entry    modem.InventoryEntry
	profiles map[string]bool // ICCIDs seen in slots or on secure elements.
	elements map[string]bool // Secure elements whose complete profile list was read.
}

func (s *Service) inventory(ctx context.Context) ([]storage.SIMLine, map[string]deviceInventory, error) {
	baseline, err := s.store.SIMLines(ctx)
	if err != nil {
		return nil, nil, err
	}
	if s.registry == nil {
		return baseline, nil, nil
	}
	entries, err := s.registry.Inventory(ctx)
	if err != nil {
		// Cached histories remain readable while the hardware inventory is unavailable.
		return baseline, nil, ctx.Err()
	}
	live, err := s.scanDevices(ctx, entries)
	if err != nil {
		return nil, nil, err
	}
	lines, err := s.store.SIMLines(ctx)
	if err != nil {
		return nil, nil, err
	}
	before := make(map[string]storage.SIMLine, len(baseline))
	for _, line := range baseline {
		before[line.ProfileID] = line
	}
	for i := range lines {
		line := &lines[i]
		device := live[line.ModemID]
		line.Present, err = s.reconcilePresence(ctx, line, before[line.ProfileID], device)
		if err != nil {
			return nil, nil, err
		}
		snapshot := device.entry.Snapshot
		if line.Present && line.ProfileID == snapshot.SIMIdentity.ICCID {
			line.Active = !snapshot.Locked()
			if line.Number == "" {
				line.Number = snapshot.Number
			}
		}
		line.CanMessage, line.CanCall = line.Active, line.Active
	}
	return lines, live, nil
}

func (s *Service) scanDevices(ctx context.Context, entries []modem.InventoryEntry) (map[string]deviceInventory, error) {
	live := make(map[string]deviceInventory, len(entries))
	for _, entry := range entries {
		if entry.Switching {
			continue
		}
		device := entry.Modem
		snapshot, err := recordSlots(ctx, s.store, device)
		if errors.Is(err, modem.ErrSIMActivationChanged) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if snapshot.SIMIdentity != entry.Snapshot.SIMIdentity {
			continue
		}
		entry.Snapshot = snapshot
		observed := deviceInventory{entry: entry, profiles: make(map[string]bool), elements: make(map[string]bool)}
		if s.esim != nil && snapshot.SIMKind() == modem.SIMKindEUICC && !snapshot.Locked() {
			profiles, readErr := s.esim.ProfileInventory(ctx, device)
			// The reader can follow a replacement modem. Only reconcile results
			// that still belong to the slot observed at the start of this scan.
			current, err := s.stillCurrent(ctx, entry)
			if err != nil {
				return nil, err
			}
			if !current {
				continue
			}
			if readErr == nil {
				for _, group := range profiles.SEs {
					observed.elements[group.ID] = true
					for _, profile := range group.Profiles {
						observed.profiles[profile.ICCID] = true
					}
				}
			}
		}
		for _, slot := range snapshot.Slots {
			if slot != nil && !slot.Active && slot.Identifier != "" {
				observed.profiles[slot.Identifier] = true
			}
		}
		if id := snapshot.SIMIdentity.ICCID; id != "" {
			observed.profiles[id] = true
		}
		live[device.EquipmentIdentifier] = observed
	}
	return live, nil
}

func (s *Service) reconcilePresence(ctx context.Context, line *storage.SIMLine, before storage.SIMLine, device deviceInventory) (bool, error) {
	present := device.profiles[line.ProfileID]
	if before.ProfileID == "" || before.ModemID != line.ModemID || before.SEID != line.SEID ||
		before.DeletionState != line.DeletionState || before.SuccessorID != line.SuccessorID {
		// This scan overlapped a change to the stored line. Reconcile on the next scan.
		return present && line.DeletionState == storage.ProfileDeletionNone, nil
	}
	var state storage.ProfileDeletionState
	switch {
	case present && (line.DeletionState == storage.ProfileDeletionConfirmed || line.DeletionState == storage.ProfileDeletionAssigned):
		state = storage.ProfileDeletionNone
	case !present && line.DeletionState == storage.ProfileDeletionPending && device.elements[line.SEID]:
		state = storage.ProfileDeletionConfirmed
	default:
		return present, nil
	}
	release, err := s.reserveCurrent(ctx, device.entry)
	if err != nil || release == nil {
		return false, err
	}
	defer release()
	changed, err := s.store.ReconcileProfileDeletion(ctx, *line, state)
	if err != nil || !changed {
		return false, err
	}
	line.DeletionState = state
	if state == storage.ProfileDeletionNone {
		line.SuccessorID = ""
	}
	return present, nil
}
