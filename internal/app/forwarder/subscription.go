package forwarder

import (
	"context"
	"log/slog"
	"time"

	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modemtask"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

var modemSubscriptionRetryDelay = time.Second

// Run subscribes to incoming SMS on the latest generation of each modem.
func (r *Relay) Run(ctx context.Context) error {
	return modemtask.RunByEquipment(ctx, r.registry, r.runModemSubscription)
}

func (r *Relay) runModemSubscription(ctx context.Context, m *modem.Modem) {
	for ctx.Err() == nil {
		if !modemSMSReady(m) {
			if err := sleepRelayContext(ctx, modemSubscriptionRetryDelay); err != nil {
				return
			}
			continue
		}
		err := m.Messaging().Subscribe(ctx, func(message *modem.SMS) error {
			if !incomingModemSMS(message) {
				return nil
			}
			return r.forwardModemSMS(ctx, m, message)
		})
		if ctx.Err() != nil {
			return
		}
		slog.Error("modem message subscription stopped", "error", err, "imei", m.EquipmentIdentifier, "generation", m.Generation())
		if err := sleepRelayContext(ctx, modemSubscriptionRetryDelay); err != nil {
			return
		}
	}
}

func modemSMSReady(m *modem.Modem) bool {
	return m != nil && m.Snapshot().Status.SIM == wwanmodem.SIMStateReady
}

func incomingModemSMS(message *modem.SMS) bool {
	return message != nil && incomingMessageState(message.State)
}

func sleepRelayContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
