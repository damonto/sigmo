package modem

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	wwanmodem "github.com/damonto/wwan-go/modem"
)

func (r *Registry) watchLoop(ctx context.Context, stream <-chan wwanmodem.Result[wwanmodem.DeviceEvent]) {
	defer r.wg.Done()
	for ctx.Err() == nil {
		if stream != nil {
			err := r.consumeDeviceStream(ctx, stream)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Error("modem device watcher stopped", "error", err)
			}
		}
		if err := r.reconcile(ctx); err != nil && ctx.Err() == nil {
			slog.Error("reconcile modems after watcher stop", "error", err)
		}
		if err := sleepContext(ctx, registryWatchRetryDelay); err != nil {
			return
		}
		next, err := r.watchDevices(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("restart modem device watcher", "error", err)
			}
			stream = nil
			continue
		}
		if next == nil {
			slog.Error("restart modem device watcher", "error", errors.New("watcher returned a nil stream"))
			stream = nil
			continue
		}
		stream = next
	}
}

func (r *Registry) consumeDeviceStream(ctx context.Context, stream <-chan wwanmodem.Result[wwanmodem.DeviceEvent]) error {
	retry := time.NewTicker(registryWatchRetryDelay)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry.C:
			r.retryProxyPorts(ctx)
			if err := r.proxy.Refresh(); err != nil {
				slog.Warn("restore modem control proxy", "error", err)
			}
			if r.hasPendingOpens() {
				if err := r.reconcile(ctx); err != nil && ctx.Err() == nil {
					slog.Warn("retry opening discovered modems", "error", err)
				}
			}
		case result, ok := <-stream:
			if !ok {
				return errors.New("modem device stream closed")
			}
			if result.Err != nil {
				return result.Err
			}
			r.applyDeviceEvent(ctx, result.Value)
		case failure := <-r.failures:
			r.handleModemFailure(ctx, failure)
		case request := <-r.reloads:
			modem, err := r.reloadModem(ctx, request.modem)
			request.result <- modemReloadResult{modem: modem, err: err}
		}
	}
}

// Only the device loop replaces or removes modem generations while it runs.
func (r *Registry) retryProxyPorts(ctx context.Context) {
	for _, modem := range r.modems {
		modem.pendingProxyPorts = slices.DeleteFunc(modem.pendingProxyPorts, func(port wwanmodem.Port) bool {
			return r.prepareProxyPort(ctx, port) == nil
		})
	}
}

func (r *Registry) watchModem(ctx context.Context, modem *Modem) {
	r.trackSIMIdentity(modem)
	modem.startRuntimeWatchers(ctx, runtimeCallbacks{
		onFailure: func(err error) {
			if r.failures == nil {
				return
			}
			select {
			case r.failures <- modemFailure{modem: modem, err: err}:
			case <-ctx.Done():
			}
		},
		onSIMChange: func(previousSlot uint32, previousIdentifier string) {
			r.publishSIMChanged(modem, previousSlot, previousIdentifier)
		},
		onNumberChange: func() {
			r.publishNumberChanged(modem)
		},
	})
}

func (r *Registry) publishNumberChanged(current *Modem) {
	r.mu.RLock()
	path := r.keyForModemLocked(current)
	if path == "" || r.closed {
		r.mu.RUnlock()
		return
	}
	subscribers := append([]subscription(nil), r.subs...)
	r.mu.RUnlock()
	r.publish(subscribers, ModemEvent{
		Type: ModemEventNumberChanged, Modem: current, Path: path, Generation: current.Generation(),
	})
}
