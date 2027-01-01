package esim

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	elpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

// DownloadOptions contains the interaction and fallback information for this installation.
type DownloadOptions struct {
	Interaction      elpa.DownloadOptions
	ConfirmationCode string
	TargetICCID      string
}

// DownloadResult describes a confirmed installation and any outstanding follow-up.
type DownloadResult struct {
	ICCID             sgp22.ICCID
	NotificationError error
	RecordNotSaved    bool
}

// ProfileDownloader returns the installation outcome on the current channel.
type ProfileDownloader interface {
	DownloadProfile(context.Context, *elpa.ActivationCode, *elpa.DownloadOptions) (*elpa.ProfileResult, error)
}

func (p *provisioning) Download(ctx context.Context, modem *mmodem.Modem, seID string, activationCode *elpa.ActivationCode, opts DownloadOptions) (DownloadResult, error) {
	imei, err := modem.ThreeGPP().IMEI(ctx)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("read modem IMEI: %w", err)
	}
	opts.Interaction.Device.IMEI = imei
	client, err := p.clients.Acquire(ctx, modem, seID)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("create LPA client: %w", err)
	}
	defer func() {
		if cerr := client.Close(); cerr != nil {
			client.Logger().Warn("close LPA client", "error", cerr)
		}
	}()

	result, err := InstallProfile(ctx, client, p.records, activationCode, opts)
	if err != nil {
		return result, fmt.Errorf("download profile: %w", err)
	}
	return result, nil
}

// InstallProfile uses the caller's leased channel and archives only a successful card receipt.
func InstallProfile(ctx context.Context, client ProfileDownloader, records *storage.Store, code *elpa.ActivationCode, opts DownloadOptions) (DownloadResult, error) {
	record := storage.ESIMDownloadRecord{ConfirmationCode: opts.ConfirmationCode}
	if code != nil {
		record.MatchingID = code.MatchingID
		if code.SMDP != nil {
			record.SMDP = code.SMDP.Host
		}
	}
	interaction := opts.Interaction
	var previewICCID sgp22.ICCID
	if confirm := interaction.Confirm; confirm != nil {
		interaction.Confirm = func(ctx context.Context, info *sgp22.ProfileInfo, strong bool) error {
			if err := confirm(ctx, info, strong); err != nil {
				return err
			}
			previewICCID = info.ICCID
			record.Name = profileDisplayName(info)
			if record.Name == "" {
				record.Name = info.ServiceProviderName
			}
			return nil
		}
	}
	if getCode := interaction.GetConfirmationCode; getCode != nil {
		interaction.GetConfirmationCode = func(ctx context.Context) (string, error) {
			value, err := getCode(ctx)
			if err == nil {
				record.ConfirmationCode = value
			}
			return value, err
		}
	}
	outcome, downloadErr := client.DownloadProfile(ctx, code, &interaction)
	if outcome == nil || !outcome.Installed || outcome.Installation == nil {
		if downloadErr == nil {
			downloadErr = errors.New("eSIM installation was not confirmed")
		}
		return DownloadResult{}, downloadErr
	}
	receipt := outcome.Installation
	result := DownloadResult{ICCID: installedICCID(receipt, previewICCID, opts.TargetICCID)}
	// A pending installation receipt is a warning. A failure delivering a
	// follow-up RPM notification belongs to that separate operation.
	if failure, ok := downloadErr.(*elpa.OperationError); ok && failure.Notification != nil && !errors.Is(failure.Notification, elpa.ErrFollowupRPM) {
		result.NotificationError = &elpa.OperationError{Notification: failure.Notification}
		downloadErr = failure.WithoutNotification()
	}
	if len(result.ICCID) == 0 {
		slog.Warn("installed eSIM has no identifiable ICCID")
		result.RecordNotSaved = true
		return result, downloadErr
	}
	record.ICCID = result.ICCID.String()
	record.DownloadedAt = time.Now().UTC()
	if record.SMDP == "" && receipt.Notification != nil {
		record.SMDP = receipt.Notification.Address
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := records.SaveESIMDownloadRecord(saveCtx, record); err != nil {
		slog.Warn("archive installed eSIM download", "error", err)
		result.RecordNotSaved = true
	}
	return result, downloadErr
}

func installedICCID(receipt *sgp22.LoadBoundProfilePackageResponse, preview sgp22.ICCID, target string) sgp22.ICCID {
	if receipt.Notification != nil && validICCID(receipt.Notification.ICCID) {
		return receipt.Notification.ICCID
	}
	if validICCID(preview) {
		return preview
	}
	if iccid, err := sgp22.NewICCID(target); err == nil && validICCID(iccid) {
		return iccid
	}
	return nil
}

func validICCID(iccid sgp22.ICCID) bool {
	return len(iccid) == 10 && strings.Trim(iccid.String(), "0123456789") == ""
}
