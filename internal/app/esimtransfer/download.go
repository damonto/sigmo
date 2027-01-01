package esimtransfer

import (
	"context"
	"errors"
	"fmt"

	elpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/ts43-go"

	"github.com/damonto/sigmo/internal/app/esim"
	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

type targetProfileClient interface {
	ilpa.ProvisioningLease
	CheckProfileCapacity(context.Context) error
	esim.ProfileDownloader
	Discovery(context.Context, string) ([]*sgp22.EventEntry, error)
	Close() error
}

func (s *transferRunner) downloadAndCompleteActivation(ctx context.Context, session *wsSession, active *transferState, result *ts43.Result, downloadConfig ts43.DownloadConfig) (*ts43.Result, error) {
	if active.downloadStarted {
		return result, errors.New("transfer download already started")
	}
	client, err := active.acquireTarget(ctx)
	if err != nil {
		return result, err
	}
	active.downloadStarted = true
	iccid, err := s.downloadProfile(ctx, session, active.target, client, downloadConfig)
	if closeErr := client.Close(); closeErr != nil {
		return result, errors.Join(err, fmt.Errorf("close transfer target: %w", closeErr))
	}
	if err != nil {
		return result, err
	}
	session.sendIfConnected(wsServerMessage{Type: wsTypeProgress, Stage: stageEnabling})
	if err := s.enableModemProfile(ctx, active.target, active.targetSEID, iccid, active.targetCard); err != nil {
		return result, err
	}
	active.targetChannel.iccid = iccid.String()
	if active.targetCard.Reader.Managed {
		if err := s.verifyActivatedTarget(ctx, active); err != nil {
			return result, err
		}
	}
	session.sendIfConnected(wsServerMessage{Type: wsTypeProgress, Stage: stageCompleting})
	next, err := active.ts43Client.CompleteActivation(ctx, result, ts43.ActivationResult{ICCID: iccid.String()})
	if err != nil {
		active.Logger().Warn("complete TS.43 activation", "iccid", iccid.String(), "error", err)
	}
	return next, err
}

func (s *transferRunner) downloadProfile(ctx context.Context, session *wsSession, target *mmodem.Modem, targetLPA esim.ProfileDownloader, downloadConfig ts43.DownloadConfig) (sgp22.ICCID, error) {
	ac, err := activationCode(downloadConfig)
	if err != nil {
		return nil, err
	}
	imei := downloadConfig.IMEI
	if imei == "" {
		imei, err = target.ThreeGPP().IMEI(ctx)
		if err != nil {
			return nil, fmt.Errorf("read target IMEI: %w", err)
		}
	}
	session.sendIfConnected(wsServerMessage{Type: wsTypeProgress, Stage: stageDownloading})
	interaction := elpa.DownloadOptions{
		Device: elpa.DeviceInfo{IMEI: imei},
		OnProgress: func(stage elpa.DownloadStage) {
			session.sendIfConnected(wsServerMessage{Type: wsTypeProgress, Stage: transferStage(stage)})
		},
		Confirm: func(ctx context.Context, info *sgp22.ProfileInfo, strong bool) error {
			preview := profilePreviewFrom(info)
			session.sendIfConnected(wsServerMessage{
				Type:    wsTypePreview,
				Profile: &preview,
			})
			if strong || ctx.Err() != nil {
				return elpa.ErrPostponed
			}
			reply, err := session.ask(ctx, wsServerMessage{Type: wsTypeUserInput, Input: &wsUserInputPrompt{
				Text:        fmt.Sprintf("Install %s from %s (%s)?", info.ProfileName, info.ServiceProviderName, info.ICCID),
				AcceptLabel: "Install", RejectLabel: "Cancel",
			}})
			if err != nil || reply.Accept == nil {
				return elpa.ErrPostponed
			}
			if !*reply.Accept {
				return elpa.ErrRejected
			}
			return nil
		},
	}
	result, err := esim.InstallProfile(ctx, targetLPA, s.records, ac, esim.DownloadOptions{
		Interaction: interaction, TargetICCID: downloadConfig.ProfileICCID,
	})
	session.recordNotSaved = result.RecordNotSaved
	if err != nil {
		return nil, fmt.Errorf("download transferred profile: %w", err)
	}
	if result.NotificationError != nil {
		return nil, fmt.Errorf("send transferred profile installation notification: %w", result.NotificationError)
	}
	if len(result.ICCID) == 0 {
		return nil, errors.New("transferred profile ICCID is missing")
	}
	return result.ICCID, nil
}

func activationCode(downloadConfig ts43.DownloadConfig) (*elpa.ActivationCode, error) {
	if downloadConfig.ActivationCode != "" {
		var ac elpa.ActivationCode
		if err := ac.UnmarshalText([]byte(downloadConfig.ActivationCode)); err != nil {
			return nil, err
		}
		return &ac, nil
	}
	var smdp ilpa.SMDPAddress
	if err := smdp.UnmarshalText([]byte(downloadConfig.SMDPFQDN)); err != nil {
		return nil, err
	}
	return &elpa.ActivationCode{
		SMDP:       smdp.URL(),
		MatchingID: downloadConfig.MatchingID,
	}, nil
}
