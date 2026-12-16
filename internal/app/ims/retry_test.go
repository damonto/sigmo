package ims

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/damonto/ims-go/wfcsetup"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func TestConnectionRetry(t *testing.T) {
	pending := func(delay time.Duration) error {
		return &wfcsetup.Error{Err: wfcsetup.ErrPending, Result: wfcsetup.Result{RetryAfter: delay}}
	}
	transient := errors.New("connection lost")
	for _, tt := range []struct {
		name    string
		err     error
		retry   int
		recheck bool
		action  retryAction
		delay   time.Duration
	}{
		{name: "SIM changed during carrier prompt", err: errors.Join(wfcsetup.ErrUserActionRequired, mmodem.ErrSIMChanged), action: stopStaleSession},
		{name: "activation retired", err: mmodem.ErrSIMActivationChanged, action: stopStaleSession},
		{name: "unavailable", err: ErrUnavailable, action: stopUnavailable},
		{name: "uplink wait after final attempt", err: ErrWiFiCallingUnderlayUnavailable, retry: len(retryDelays), action: waitForUplink, delay: 30 * time.Second},
		{name: "carrier denied", err: wfcsetup.ErrDenied, action: stopActivation},
		{name: "carrier prompt", err: wfcsetup.ErrUserActionRequired, action: waitForActivation},
		{name: "failed recheck", err: pending(time.Minute), recheck: true, action: stopActivation},
		{name: "network error after prompt", err: transient, recheck: true, action: retryAfterDelay, delay: 30 * time.Second},
		{name: "carrier extends delay", err: fmt.Errorf("setup: %w", pending(5*time.Minute)), retry: 1, action: retryAfterDelay, delay: 5 * time.Minute},
		{name: "backoff exceeds carrier delay", err: pending(time.Second), retry: 1, action: retryAfterDelay, delay: time.Minute},
		{name: "exhausted", err: transient, retry: len(retryDelays), action: stopExhausted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			action, delay := connectionRetry(tt.err, tt.retry, tt.recheck)
			if action != tt.action || delay != tt.delay {
				t.Fatalf("connectionRetry() = %v, %v, want %v, %v", action, delay, tt.action, tt.delay)
			}
		})
	}
}
