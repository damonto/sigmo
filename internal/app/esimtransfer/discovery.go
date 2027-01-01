package esimtransfer

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/ts43-go"
)

func smdsDownloadConfig(ctx context.Context, targetLPA targetProfileClient, event ts43.SMDSDiscoveryEvent) (ts43.DownloadConfig, error) {
	if err := ctx.Err(); err != nil {
		return ts43.DownloadConfig{}, err
	}
	targetIMEI := event.TargetIMEI
	if targetIMEI == "" {
		return ts43.DownloadConfig{}, errors.New("target IMEI is required for SM-DS discovery")
	}
	entries, err := targetLPA.Discovery(ctx, targetIMEI)
	if err != nil {
		return ts43.DownloadConfig{}, fmt.Errorf("discover SM-DS profiles: %w", err)
	}
	entry, err := uniqueDownloadEvent(entries)
	if err != nil {
		return ts43.DownloadConfig{}, err
	}
	return ts43.DownloadConfig{SMDPFQDN: entry.Address, MatchingID: entry.EventID, IMEI: targetIMEI}, nil
}

// Both discovery servers can report the same order. TS.43 provides no
// matching ID at this stage to choose between distinct pending orders.
func uniqueDownloadEvent(entries []sgp22.EventEntry) (*sgp22.EventEntry, error) {
	var selected *sgp22.EventEntry
	for i := range entries {
		entry := &entries[i]
		if entry.Address == "" || entry.EventID == "" {
			continue
		}
		// SGP.22 v2 omits the event type. In v3 only 1 denotes download.
		if entry.EventType != sgp22.EventUnspecified && entry.EventType != sgp22.EventDownload {
			continue
		}
		if selected == nil {
			selected = entry
		} else if selected.EventID != entry.EventID || !strings.EqualFold(selected.Address, entry.Address) {
			return nil, errors.New("SM-DS returned multiple download orders for this eUICC")
		}
	}
	if selected == nil {
		return nil, errors.New("SM-DS returned no downloadable profiles")
	}
	return selected, nil
}
