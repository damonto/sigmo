package wwan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/uim"
)

var qmiRefreshFilePaths = [][]byte{
	qmiICCIDFilePath,
	{0x3F, 0x00, 0x7F, 0xFF, 0x6F, 0x07},
}

type qmiRefreshClient interface {
	WatchRefreshAll(ctx context.Context, session uim.SessionType, aid []byte) (<-chan qcom.RefreshEvent, error)
	WatchRefreshFiles(ctx context.Context, req qcom.RefreshWatchConfig) (<-chan qcom.RefreshEvent, error)
}

func (u *qmiSession) WatchSIMRefresh(ctx context.Context) (<-chan SIMRefreshEvent, error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return nil, fmt.Errorf("open QMI UIM client: %w", err)
	}
	refreshClient, ok := client.(qmiRefreshClient)
	if !ok {
		release(nil)
		return nil, ErrUnsupported
	}

	ctx, cancel := context.WithCancel(ctx)
	events, registration, err := watchQMIRefresh(ctx, refreshClient, u.slot)
	release(err)
	if err != nil {
		cancel()
		return nil, err
	}
	slog.Info("watching QMI UIM refresh", "imei", u.imei, "slot", u.slot, "registration", registration)

	// Register under the same lock that prevents new watchers during Close.
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		cancel()
		return nil, wwanmodem.ErrClosed
	}
	if u.refreshDone == nil {
		u.refreshDone = make(chan struct{})
	}
	out := make(chan SIMRefreshEvent, 8)
	u.refreshWG.Go(func() {
		defer close(out)
		defer cancel()
		u.forwardRefresh(ctx, client, events, out)
	})
	return out, nil
}

func (u *qmiSession) forwardRefresh(ctx context.Context, client qmiClient, events <-chan qcom.RefreshEvent, out chan<- SIMRefreshEvent) {
	for {
		select {
		case <-u.refreshDone:
			return
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			mapped := SIMRefreshEvent{Stage: SIMRefreshStage(event.Stage), Mode: SIMRefreshMode(event.Mode)}
			reset := simRefreshInvalidatesQMIClient(mapped)
			if reset {
				// Readers can query the new SIM as soon as the reset is visible.
				u.evictClient(u.slot, client)
			}
			select {
			case out <- mapped:
			case <-ctx.Done():
				return
			case <-u.refreshDone:
				return
			}
			if reset {
				return
			}
		}
	}
}

func simRefreshInvalidatesQMIClient(event SIMRefreshEvent) bool {
	if event.Stage != SIMRefreshEndWithSuccess && event.Stage != SIMRefreshEndWithFailure {
		return false
	}
	return event.Mode == SIMRefreshReset || event.Mode == SIMRefreshInitFullFCN
}

func watchQMIRefresh(ctx context.Context, client qmiRefreshClient, slot uint8) (<-chan qcom.RefreshEvent, string, error) {
	cardSession, err := qmiCardSession(slot)
	if err != nil {
		return nil, "", err
	}

	type registration struct {
		name    string
		session uim.SessionType
	}
	registrations := []registration{
		{name: "card-session-all", session: cardSession},
		{name: "primary-gw-all", session: uim.SessionTypePrimaryGW},
	}
	var errs error
	unsupported := true
	for _, registration := range registrations {
		events, watchErr := client.WatchRefreshAll(ctx, registration.session, nil)
		if watchErr == nil {
			return events, registration.name, nil
		}
		unsupported = unsupported && isUnsupportedQMICommand(watchErr)
		errs = errors.Join(errs, fmt.Errorf("register %s: %w", registration.name, watchErr))
		if err := ctx.Err(); err != nil {
			return nil, "", errors.Join(errs, err)
		}
	}

	files := make([]qcom.RefreshFile, 0, len(qmiRefreshFilePaths))
	for _, path := range qmiRefreshFilePaths {
		files = append(files, qcom.RefreshFile{Path: slices.Clone(path)})
	}
	events, err := client.WatchRefreshFiles(ctx, qcom.RefreshWatchConfig{
		Session: uim.SessionTypePrimaryGW,
		Files:   files,
	})
	if err != nil {
		errs = errors.Join(errs, fmt.Errorf("register primary-gw files: %w", err))
		if unsupported && isUnsupportedQMICommand(err) {
			return nil, "", errors.Join(ErrUnsupported, errs)
		}
		return nil, "", errs
	}
	return events, "primary-gw-files", nil
}
