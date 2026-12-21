package esim

import (
	"context"
	"errors"
	"fmt"

	elpa "github.com/damonto/euicc-go/lpa"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func (p *provisioning) Download(ctx context.Context, modem *mmodem.Modem, seID string, activationCode *elpa.ActivationCode, opts *elpa.DownloadOptions) error {
	if opts == nil {
		return errors.New("download options required")
	}
	options := *opts
	imei, err := modem.ThreeGPP().IMEI(ctx)
	if err != nil {
		return fmt.Errorf("read modem IMEI: %w", err)
	}
	options.Device.IMEI = imei
	client, err := p.clients.Acquire(ctx, modem, seID)
	if err != nil {
		return fmt.Errorf("create LPA client: %w", err)
	}
	defer func() {
		if cerr := client.Close(); cerr != nil {
			client.Logger().Warn("close LPA client", "error", cerr)
		}
	}()

	if err := client.Download(ctx, activationCode, &options); err != nil {
		return fmt.Errorf("download profile: %w", err)
	}
	return nil
}
