package ims

import (
	"context"
	"errors"
	"log/slog"
	"time"

	imsgo "github.com/damonto/ims-go"
	"github.com/damonto/ims-go/wfcsetup"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

var retryDelays = []time.Duration{
	30 * time.Second,
	60 * time.Second,
	120 * time.Second,
	240 * time.Second,
	300 * time.Second,
	600 * time.Second,
}

type retryAction uint8

const (
	stopStaleSession retryAction = iota
	stopUnavailable
	waitForUplink
	stopActivation
	waitForActivation
	stopExhausted
	retryAfterDelay
)

// connectionRetry classifies failures in priority order. Waiting for the
// uplink or a carrier prompt does not consume the connection retry budget.
func connectionRetry(err error, retry int, recheck bool) (retryAction, time.Duration) {
	switch {
	case errors.Is(err, mmodem.ErrSIMActivationChanged), errors.Is(err, mmodem.ErrSIMChanged):
		return stopStaleSession, 0
	case errors.Is(err, ErrUnavailable), imsgo.ConnectRetryBlocked(err):
		return stopUnavailable, 0
	case errors.Is(err, ErrWiFiCallingUnderlayUnavailable):
		return waitForUplink, retryDelays[0]
	}
	setupErr, setupFailed := errors.AsType[*wfcsetup.Error](err)
	// A deadline during the carrier's wait can resume with the remaining delay.
	// An exhausted protocol recheck (ErrPending) is already final for this run.
	interruptedWait := setupFailed && setupErr.Result.Action == wfcsetup.ActionWait &&
		errors.Is(setupErr, context.DeadlineExceeded) && !errors.Is(setupErr, context.Canceled)
	switch {
	case errors.Is(err, wfcsetup.ErrDenied), recheck && setupFailed && !interruptedWait:
		return stopActivation, 0
	case errors.Is(err, wfcsetup.ErrUserActionRequired):
		return waitForActivation, 0
	case retry >= len(retryDelays):
		return stopExhausted, 0
	}
	return retryAfterDelay, max(retryDelays[retry], imsgo.ConnectRetryAfter(err))
}

func (c *coordinator) connectWithRetry(ctx context.Context, modem *mmodem.Modem, attempt connectAttempt) (*connectedIMS, error) {
	modemID := modem.EquipmentIdentifier
	retry := 0
	for {
		client, err := c.connectOnce(ctx, modem, attempt)
		if err == nil {
			return client, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		action, delay := connectionRetry(err, retry, attempt.wfcRecheck)
		if action == stopStaleSession {
			return nil, err
		}
		c.recordSessionError(modemID, attempt.sessionID, err)
		c.failProgress(modemID, attempt.sessionID, err)

		switch action {
		case stopUnavailable:
			slog.Warn("IMS access unavailable", "imei", modem.EquipmentIdentifier, "access", c.routeName(), "error", err)
			return nil, err
		case waitForUplink:
			c.markWaitingForUplink(modem.EquipmentIdentifier, attempt.sessionID)
			c.enterProgress(modemID, attempt.sessionID, progressUplinkWait, imsgo.ProgressWaiting, delay)
			slog.Info("Wi-Fi Calling waiting for uplink", "imei", modem.EquipmentIdentifier, "retryIn", delay, "error", err)
			if err := sleep(ctx, delay); err != nil {
				return nil, err
			}
			c.markConnecting(modemID, attempt.sessionID)
			retry = 0
		case stopActivation:
			c.updateProgress(modemID, attempt.sessionID, func(p *ConnectionProgress) { p.recordFailure(err) })
			return nil, err
		case waitForActivation:
			slog.Warn("Wi-Fi Calling requires carrier websheet", "imei", modem.EquipmentIdentifier, "error", err)
			if err := c.waitForWebsheet(ctx, modem.EquipmentIdentifier, attempt.sessionID); err != nil {
				if errors.Is(err, ErrWebsheetDismissed) {
					slog.Info("Wi-Fi Calling carrier websheet dismissed", "imei", modem.EquipmentIdentifier)
					c.stopAsyncSession(ctx, modem.EquipmentIdentifier, attempt.sessionID)
				}
				return nil, err
			}
			attempt.wfcRecheck = true
			retry = 0
		case stopExhausted:
			if errors.Is(err, wfcsetup.ErrPending) {
				c.updateProgress(modemID, attempt.sessionID, func(p *ConnectionProgress) { p.recordFailure(err) })
			}
			slog.Warn("IMS access connection attempts exhausted", "imei", modem.EquipmentIdentifier, "access", c.routeName(), "error", err)
			return nil, err
		case retryAfterDelay:
			retry++
			c.enterProgress(modemID, attempt.sessionID, progressRetry, imsgo.ProgressWaiting, delay)
			slog.Warn("IMS access connect", "imei", modem.EquipmentIdentifier, "access", c.routeName(), "retryIn", delay, "error", err)
			if err := sleep(ctx, delay); err != nil {
				return nil, err
			}
		}
		c.beginProgress(modemID, attempt.sessionID)
	}
}
