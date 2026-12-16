package forwarder

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/damonto/sigmo/internal/pkg/storage"
)

const (
	callDirectionIncoming = "incoming"
	callStateRinging      = "ringing"
)

func (r *Relay) ForwardCall(ctx context.Context, call storage.Call) error {
	if !freshIncomingCall(call, time.Now()) {
		return nil
	}
	if !r.reserveCallNotification(call.ID) {
		slog.Debug("skipping known incoming call", "imei", call.ModemID, "call_id", call.ID)
		return nil
	}

	r.mu.Lock()
	notifier := r.notifier
	r.mu.Unlock()
	if err := r.send(ctx, notifier, r.formatStoredCall(ctx, call)); err != nil {
		r.releaseCallNotification(call.ID)
		return err
	}
	return nil
}

func freshIncomingCall(call storage.Call, now time.Time) bool {
	if call.Direction != callDirectionIncoming || call.State != callStateRinging {
		return false
	}
	timestamp := call.StartedAt
	if timestamp.IsZero() {
		timestamp = call.UpdatedAt
	}
	if timestamp.IsZero() {
		return true
	}
	diff := now.Sub(timestamp)
	if diff < 0 {
		diff = -diff
	}
	return diff <= incomingNotificationFreshnessWindow
}

func (r *Relay) reserveCallNotification(callID string) bool {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.notifiedCalls[callID]; ok {
		return false
	}
	r.notifiedCalls[callID] = struct{}{}
	return true
}

func (r *Relay) releaseCallNotification(callID string) {
	r.mu.Lock()
	delete(r.notifiedCalls, strings.TrimSpace(callID))
	r.mu.Unlock()
}
