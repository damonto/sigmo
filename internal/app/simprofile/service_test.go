package simprofile

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

func openTestStore(t *testing.T) *storage.Store {
	t.Helper()
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "profiles.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func TestHistoryAssignmentRequiresAnAvailableTarget(t *testing.T) {
	for _, test := range []struct {
		name            string
		unavailable     bool
		switching       bool
		switchAtCommit  bool
		replaceAtCommit bool
		wantAssigned    bool
	}{
		{name: "live target", wantAssigned: true},
		{name: "cached target while device unavailable", unavailable: true},
		{name: "cached target during switch", switching: true},
		{name: "switch starts after inventory", switchAtCommit: true},
		{name: "device replaced after inventory", replaceAtCommit: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := openTestStore(t)
			for _, id := range []string{"source", "target"} {
				if err := db.RecordSIMProfile(t.Context(), storage.SIMProfile{ProfileID: id, ModemID: "modem-1"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.MarkProfileDeletion(t.Context(), "source", "deleted"); err != nil {
				t.Fatal(err)
			}
			registry := &inventorySource{
				device:    &modem.Modem{EquipmentIdentifier: "modem-1", SIM: &modem.SIM{Identifier: "target"}},
				switching: test.switching,
			}
			if test.switchAtCommit {
				registry.switchOnLookup = 1
			}
			if test.replaceAtCommit {
				registry.replacement = &modem.Modem{EquipmentIdentifier: "modem-1", SIM: &modem.SIM{Identifier: "target"}}
			}
			if test.unavailable {
				registry.err = errors.New("device unavailable")
			}
			service := &Service{store: db, registry: registry}
			cached, err := service.List(t.Context(), false)
			if err != nil || len(cached) != 2 || registry.calls != 0 {
				t.Fatalf("cached inventory = %+v, %v; device reads = %d", cached, err, registry.calls)
			}
			err = service.AssignHistory(t.Context(), "source", "target")
			if !test.wantAssigned && !errors.Is(err, storage.ErrInvalidAssignment) {
				t.Fatalf("unavailable target assignment = %v", err)
			}
			if test.wantAssigned && err != nil {
				t.Fatal(err)
			}
			lines, err := db.SIMLines(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range lines {
				if line.ProfileID != "source" {
					continue
				}
				if !test.wantAssigned && (line.DeletionState != "deleted" || line.SuccessorID != "") {
					t.Fatalf("rejected assignment changed source: %+v", line)
				}
				if test.wantAssigned && (line.DeletionState != "assigned" || line.SuccessorID != "target") {
					t.Fatalf("assignment did not preserve successor: %+v", line)
				}
			}
		})
	}
}

type profileInventoryStub struct{ esim.Inventory }

func (s profileInventoryStub) ProfileInventory(ctx context.Context, _ *modem.Modem) (*esim.Inventory, error) {
	return &s.Inventory, ctx.Err()
}

func TestDeletionRequiresCurrentProfileInventory(t *testing.T) {
	for _, tt := range []struct {
		name           string
		switchOnLookup int
		wantState      storage.ProfileDeletionState
	}{
		{"confirmed absence", 0, "deleted"},
		{"switch while reading profiles", 1, "pending"},
		{"switch before saving deletion", 2, "pending"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			store := openTestStore(t)
			device := &modem.Modem{
				EquipmentIdentifier: "device", PrimarySIMSlot: 1,
				SIM: &modem.SIM{Slot: 1, Active: true, Identifier: "active", ATR: []byte{0x3B, 0x80, 0x81, 0x2F, 0x82, 0xAC}},
			}
			if err := store.RecordSIMProfile(ctx, storage.SIMProfile{
				ProfileID: "removed", ModemID: "device", Kind: "esim", SEID: "se",
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.MarkProfileDeletion(ctx, "removed", "pending"); err != nil {
				t.Fatal(err)
			}
			service := &Service{
				store: store, registry: &inventorySource{device: device, switchOnLookup: tt.switchOnLookup},
				esim: profileInventoryStub{esim.Inventory{SEs: []esim.SecureElement{{ID: "se"}}}},
			}
			lines, err := service.List(ctx, true)
			if err != nil || len(lines) != 2 {
				t.Fatalf("inventory = %+v, error = %v", lines, err)
			}
			for _, line := range lines {
				if tt.switchOnLookup == 1 && (line.Present || line.Active || line.CanCall || line.CanMessage) {
					t.Errorf("superseded SIM still available: %+v", line)
				}
			}
			stored, err := store.SIMLines(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range stored {
				if line.ProfileID == "removed" && line.DeletionState != tt.wantState {
					t.Errorf("saved deletion state = %q, want %q", line.DeletionState, tt.wantState)
				}
			}
		})
	}
}

type inventorySource struct {
	device         *modem.Modem
	replacement    *modem.Modem
	switching      bool
	switchOnLookup int
	err            error
	calls          int
	lookups        int
}

func (s *inventorySource) Inventory(ctx context.Context) ([]modem.InventoryEntry, error) {
	s.calls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.err != nil {
		return nil, s.err
	}
	return []modem.InventoryEntry{{Modem: s.device, Snapshot: s.device.Snapshot(), Switching: s.switching}}, nil
}

func (s *inventorySource) InventoryByID(ctx context.Context, id string) (modem.InventoryEntry, error) {
	if err := ctx.Err(); err != nil {
		return modem.InventoryEntry{}, err
	}
	device := s.device
	if s.replacement != nil {
		device = s.replacement
	}
	if device.EquipmentIdentifier != id {
		return modem.InventoryEntry{}, modem.ErrNotFound
	}
	s.lookups++
	switching := s.switchOnLookup > 0 && s.lookups >= s.switchOnLookup
	return modem.InventoryEntry{Modem: device, Snapshot: device.Snapshot(), Switching: switching}, nil
}
