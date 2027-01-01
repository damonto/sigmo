package esim

import (
	"context"
	"fmt"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

type provisioning struct {
	clients *lpa.Pool
	records *storage.Store
}

func (p *provisioning) Discovery(ctx context.Context, modem *mmodem.Modem, seID string) ([]Discovery, error) {
	client, err := p.clients.Acquire(ctx, modem, seID)
	if err != nil {
		return nil, fmt.Errorf("create LPA client: %w", err)
	}
	defer func() {
		if cerr := client.Close(); cerr != nil {
			client.Logger().Warn("close LPA client", "error", cerr)
		}
	}()

	imeiValue, err := modem.ThreeGPP().IMEI(ctx)
	if err != nil {
		return nil, fmt.Errorf("read modem IMEI: %w", err)
	}

	entries, err := client.Discovery(ctx, imeiValue)
	if err != nil {
		return nil, fmt.Errorf("discover profiles: %w", err)
	}

	response := make([]Discovery, 0, len(entries))
	for _, entry := range entries {
		if entry.EventType != sgp22.EventUnspecified && entry.EventType != sgp22.EventDownload {
			continue
		}
		response = append(response, Discovery{
			EventID: entry.EventID,
			Address: entry.Address,
		})
	}
	return response, nil
}
