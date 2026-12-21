package esim

import (
	"context"
	"fmt"

	"github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

type provisioning struct {
	clients *lpa.Pool
}

func newProvisioning(clients *lpa.Pool) *provisioning {
	return &provisioning{clients: clients}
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
		response = append(response, Discovery{
			EventID: entry.EventID,
			Address: entry.Address,
		})
	}
	return response, nil
}
