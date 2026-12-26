package modem

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/damonto/wwan-go/modem/controlproxy"
	"github.com/damonto/wwan-go/qcom"
)

func (r *Registry) ensureStarted(ctx context.Context) (startErr error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.RLock()
	started, closed := r.started, r.closed
	r.mu.RUnlock()
	if closed {
		return errRegistryClosed
	}
	if started {
		return nil
	}
	defer func() {
		if startErr != nil {
			// No watcher owns these listeners until startup succeeds. Release
			// them before allowing the next Start attempt.
			startErr = errors.Join(startErr, r.proxy.Close())
			r.proxy = controlproxy.Manager{}
		}
	}()
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	opened, err := r.openInitialModems(ctx)
	if err != nil {
		cancel()
		return err
	}
	if err := ctx.Err(); err != nil {
		cancel()
		return errors.Join(err, closeOpenedModems(opened))
	}
	stopStartupCancel := context.AfterFunc(ctx, cancel)
	stream, err := r.watchDevices(runCtx)
	stopStartupCancel()
	if ctxErr := ctx.Err(); ctxErr != nil {
		cancel()
		return errors.Join(ctxErr, closeOpenedModems(opened))
	}
	if err == nil && stream == nil {
		err = errors.New("modem device watcher returned a nil stream")
	}
	if err != nil {
		cancel()
		return errors.Join(fmt.Errorf("watch modem devices: %w", err), closeOpenedModems(opened))
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		cancel()
		return errors.Join(errRegistryClosed, closeOpenedModems(opened))
	}
	r.modems = opened
	r.started = true
	r.cancel = cancel
	r.mu.Unlock()
	for _, modem := range opened {
		r.watchModem(runCtx, modem)
	}
	r.wg.Add(1)
	go r.watchLoop(runCtx, stream)
	return nil
}

func closeOpenedModems(modems map[string]*Modem) error {
	var result error
	for _, modem := range modems {
		if modem == nil {
			continue
		}
		result = errors.Join(result, modem.Close())
	}
	if result == nil {
		return nil
	}
	return fmt.Errorf("close opened modems: %w", result)
}

func (r *Registry) openInitialModems(ctx context.Context) (map[string]*Modem, error) {
	devices, _, err := r.discoverPresent(ctx)
	if err != nil {
		return nil, err
	}
	opened := make(map[string]*Modem, len(devices))
	for _, device := range devices {
		key := physicalDeviceKey(device)
		if key == "" {
			continue
		}
		if r.cidRecoveryState(key) == cidRecoverySuspended {
			slog.Warn("skip opening modem while QMI client ID recovery is suspended", "device", controlPortPath(device), "physical_path", key)
			continue
		}
		modem, _, err := r.openGeneration(ctx, device)
		if err != nil {
			if ctx.Err() != nil {
				return nil, errors.Join(ctx.Err(), closeOpenedModems(opened))
			}
			if errors.Is(err, qcom.QMIErrorClientIDsExhausted) {
				r.advanceCIDRecoveryState(key)
			}
			r.scheduleOpenRetry(key)
			slog.Warn("open discovered modem", "device", controlPortPath(device), "physical_path", key, "error", err)
			continue
		}
		if previous := opened[key]; previous != nil {
			if err := previous.Close(); err != nil {
				opened[key] = modem
				return nil, errors.Join(
					fmt.Errorf("close duplicate discovered modem: %w", err),
					closeOpenedModems(opened),
				)
			}
		}
		opened[key] = modem
		r.clearOpenRetry(key)
	}
	return opened, nil
}
