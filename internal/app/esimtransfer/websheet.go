package esimtransfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/damonto/ts43-go"

	"github.com/damonto/sigmo/internal/app/websheet"
)

func (s *transferRunner) handleWebsheet(ctx context.Context, session *wsSession, active *transferState, result *ts43.Result, event ts43.WebsheetEvent) (*ts43.Result, error) {
	if s.websheets == nil {
		return result, errWebsheetUnavailable
	}
	websheetSession, err := s.websheets.Create(ctx, websheet.Request{
		URL:         event.Websheet.URL,
		UserData:    event.Websheet.UserData,
		ContentType: event.Websheet.ContentsType,
		Title:       "Carrier websheet",
	})
	if err != nil {
		return result, err
	}
	defer s.websheets.Delete(websheetSession.Info().ID)

	info := websheetSession.Info()
	session.sendIfConnected(wsServerMessage{Type: wsTypeProgress, Stage: stageWebsheet})
	session.sendIfConnected(wsServerMessage{Type: wsTypeWebsheet, Websheet: &info})

	for {
		callback, err := websheetSession.WaitCallback(ctx)
		if err != nil {
			return result, err
		}
		answer, err := ts43WebsheetResult(callback)
		if err != nil {
			return result, err
		}
		next, err := active.ts43Client.Continue(ctx, result, ts43.ContinueRequest{Websheet: answer})
		if err != nil {
			if errors.Is(err, ts43.ErrWebsheetDismissed) {
				if next.State == ts43.StatePendingActivation {
					// The page closed after installation. Activation can still continue.
					return next, nil
				}
				return next, errCarrierDismissed
			}
			return next, err
		}
		// These callbacks can leave the current carrier page open while
		// configuration or activation waits for another status update.
		switch answer.Event {
		case ts43.WebsheetEventProfileReadyWithActivationCode,
			ts43.WebsheetEventProfileReadyWithDefaultSMDP,
			ts43.WebsheetEventCheckProfileServiceStatus,
			ts43.WebsheetEventDeleteToken:
			if ready, ok := next.Event.(ts43.DownloadReadyEvent); ok {
				next, err = s.downloadAndCompleteActivation(ctx, session, active, next, ready.Config)
				if err != nil {
					return next, err
				}
			}
			page, ok := next.Event.(ts43.WebsheetEvent)
			if transferPending(next) || (ok && page == event) {
				result = next
				continue
			}
		}
		return next, nil
	}
}

func ts43WebsheetResult(callback websheet.Callback) (*ts43.WebsheetResult, error) {
	// The broker and ts43-go use the same carrier callback JSON format.
	data, err := json.Marshal(callback)
	if err != nil {
		return nil, err
	}
	var result ts43.WebsheetResult
	if err := result.UnmarshalText(data); err != nil {
		return nil, err
	}
	switch result.Event {
	case ts43.WebsheetEventVoWiFiEntitlementChanged, ts43.WebsheetEventVoWiFiDismissFlow:
		return nil, fmt.Errorf("unexpected VoWiFi callback %q during transfer", callback.Event)
	}
	return &result, nil
}
