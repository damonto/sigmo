package forwarder

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	notifyevent "github.com/damonto/sigmo/internal/pkg/notify/event"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

func (r *Relay) formatStoredMessage(modemID string, message storage.Message) notifyevent.SMSEvent {
	return notifyevent.SMSEvent{
		ID:       fmt.Sprintf("%s:%d", modemID, message.ID),
		ModemID:  modemID,
		Modem:    r.modemLabel(modemID),
		From:     message.Sender,
		To:       message.Recipient,
		Time:     message.Timestamp,
		Text:     strings.TrimSpace(message.Text),
		Incoming: message.Incoming,
	}
}

func (r *Relay) formatStoredCall(ctx context.Context, call storage.Call) notifyevent.CallEvent {
	return notifyevent.CallEvent{
		ID:       call.ID,
		ModemID:  call.ModemID,
		Modem:    r.modemLabel(call.ModemID),
		From:     strings.TrimSpace(call.Number),
		To:       r.modemNumber(ctx, call.ModemID),
		Time:     call.StartedAt,
		State:    call.State,
		Incoming: call.Direction == callDirectionIncoming,
	}
}

// modemNumber returns the modem's own number, or "" when the modem is not
// registered. A missing number must not block the notification itself.
func (r *Relay) modemNumber(ctx context.Context, modemID string) string {
	if r.registry == nil {
		return ""
	}
	m, err := r.registry.Find(ctx, modemID)
	if err != nil {
		slog.Debug("resolve modem number for call notification", "imei", modemID, "error", err)
		return ""
	}
	return strings.TrimSpace(m.Snapshot().Number)
}

func (r *Relay) modemLabel(modemID string) string {
	if alias := strings.TrimSpace(r.store.FindModem(modemID).Alias); alias != "" {
		return alias
	}
	return strings.TrimSpace(modemID)
}
