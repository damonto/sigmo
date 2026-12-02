package storage

import (
	"errors"
	"testing"
)

func TestCreateSIMAutomationRejectsDuplicateLine(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	profile := SIMProfile{ProfileID: "line", ModemID: "modem", Kind: "esim", SEID: "se"}
	if err := store.RecordSIMProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	task := SIMAutomation{
		ID: "first", ProfileID: profile.ProfileID, ModemID: profile.ModemID, SEID: profile.SEID,
		Action: "{}", ScheduledAt: 1, NextAt: 1,
	}
	if _, err := store.CreateSIMAutomation(ctx, task); err != nil {
		t.Fatal(err)
	}

	task.ID = "second"
	if _, err := store.CreateSIMAutomation(ctx, task); !errors.Is(err, ErrSIMAutomationExists) {
		t.Fatalf("CreateSIMAutomation() error = %v, want %v", err, ErrSIMAutomationExists)
	}
}
