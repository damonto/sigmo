package simprofile

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

const profileIconTimeout = 5 * time.Second

type activeProfileReader interface {
	ActiveProfile(context.Context, *modem.Modem, modem.SIMIdentity) (*sgp22.ProfileInfo, error)
}

type displayRegistry interface {
	Inventory(context.Context) ([]modem.InventoryEntry, error)
	Subscribe(context.Context, func(modem.ModemEvent) error) (func(), error)
}

// RunDisplayRefresh fills missing eSIM branding on startup and when devices change.
// The periodic scan also retries transient failures and observes nickname invalidations.
func RunDisplayRefresh(ctx context.Context, registry displayRegistry, store *storage.Store, reader activeProfileReader) error {
	wake := make(chan struct{}, 1)
	unsubscribe, err := registry.Subscribe(ctx, func(event modem.ModemEvent) error {
		switch event.Type {
		case modem.ModemEventAdded, modem.ModemEventChanged, modem.ModemEventSIMChanged:
			select {
			case wake <- struct{}{}:
			default:
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("subscribe to SIM display changes: %w", err)
	}
	defer unsubscribe()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		entries, err := registry.Inventory(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("list modems for SIM display refresh", "error", err)
		}
		for _, entry := range entries {
			if err := refreshDisplay(ctx, store, reader, entry); err != nil && ctx.Err() == nil {
				entry.Modem.Logger().Debug("refresh SIM display", "error", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

func refreshDisplay(ctx context.Context, store *storage.Store, reader activeProfileReader, entry modem.InventoryEntry) error {
	device, snapshot := entry.Modem, entry.Snapshot
	identity := snapshot.SIMIdentity
	if entry.Switching || snapshot.Locked() || snapshot.SIMKind() != modem.SIMKindEUICC ||
		!device.MatchesSIMActivation(identity) || device.ReaderAssigned() {
		return nil
	}
	revision := store.SIMDisplayRevision()
	if _, known, err := store.ReadSIMDisplay(ctx, identity.ICCID); known || err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, profileIconTimeout)
	defer cancel()
	profile, err := reader.ActiveProfile(ctx, device, identity)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if profile == nil || !device.MatchesSIMActivation(identity) || device.ReaderAssigned() {
		return nil
	}
	label, icon := esim.ProfileDisplay(profile)
	return store.RecordSIMProfile(ctx, storage.SIMProfile{
		ProfileID: identity.ICCID, ModemID: device.EquipmentIdentifier, Kind: storage.ProfileKindESIM,
		Label: label, Icon: icon, DisplayKnown: true, DisplayRevision: revision,
	})
}
