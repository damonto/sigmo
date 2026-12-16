package forwarder

import (
	"context"
	"log/slog"
	"sync"

	"github.com/damonto/sigmo/internal/pkg/notify"
	notifyevent "github.com/damonto/sigmo/internal/pkg/notify/event"
)

func (r *Relay) send(ctx context.Context, notifier *notify.Notifier, event notifyevent.Event) error {
	var wg sync.WaitGroup
	var notifierErr, webPushErr error
	wg.Go(func() {
		notifierErr = notifier.Send(ctx, r.store.Locale(), event)
	})
	if r.webPush != nil {
		wg.Go(func() {
			webPushErr = r.webPush.Send(ctx, event)
		})
	}
	wg.Wait()
	if webPushErr != nil {
		slog.Warn("send web push", "kind", event.Kind(), "error", webPushErr)
	}
	return notifierErr
}
