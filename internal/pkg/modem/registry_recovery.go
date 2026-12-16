package modem

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
)

const registryFailureRecoveryAttempts = 3

func (r *Registry) handleModemFailure(ctx context.Context, failure modemFailure) {
	if failure.modem == nil {
		return
	}
	r.mu.RLock()
	key := r.keyForModemLocked(failure.modem)
	r.mu.RUnlock()
	if key == "" {
		return
	}

	if errors.Is(failure.err, errSIMRefreshReload) {
		r.mu.Lock()
		change := r.holdSIMChangeLocked(failure.modem)
		r.mu.Unlock()
		defer r.releaseSIMChange(failure.modem.EquipmentIdentifier, change)
	}

	clientIDsExhausted := errors.Is(failure.err, qcom.QMIErrorClientIDsExhausted)
	recoverySuspended := clientIDsExhausted && r.advanceCIDRecoveryState(key) == cidRecoverySuspended
	message := "modem transport stopped"
	if clientIDsExhausted {
		message = "modem QMI client IDs exhausted"
	}
	slog.Warn(message, "imei", failure.modem.EquipmentIdentifier, "generation", failure.modem.Generation(), "error", failure.err)
	r.removeModem(key, failure.modem)
	if ctx.Err() != nil {
		return
	}
	if recoverySuspended {
		slog.Error("suspend modem recovery until device reconnects", "imei", failure.modem.EquipmentIdentifier, "generation", failure.modem.Generation(), "error", failure.err)
		return
	}
	r.scheduleOpenRetry(key)
	if err := r.recoverRemovedModem(ctx, failure.modem); err != nil {
		slog.Error("recover modem after transport stop", "imei", failure.modem.EquipmentIdentifier, "generation", failure.modem.Generation(), "error", err)
	}
}

func (r *Registry) reloadModem(ctx context.Context, current *Modem) (*Modem, error) {
	if current == nil {
		return nil, errModemRequired
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	r.mu.RLock()
	key := r.keyForModemLocked(current)
	replacement := r.newerGenerationLocked(current)
	r.mu.RUnlock()
	if key == "" {
		if replacement != nil {
			return replacement, nil
		}
		return nil, fmt.Errorf("%w: modem generation %d", ErrNotFound, current.Generation())
	}

	slog.Info("reload modem generation", "imei", current.EquipmentIdentifier, "generation", current.Generation())
	r.removeModem(key, current)
	r.scheduleOpenRetry(key)
	if err := r.recoverRemovedModem(ctx, current); err != nil {
		return nil, err
	}

	r.mu.RLock()
	replacement = r.newerGenerationLocked(current)
	r.mu.RUnlock()
	if replacement == nil {
		return nil, fmt.Errorf("%w: replacement for modem generation %d", ErrNotFound, current.Generation())
	}
	return replacement, nil
}

func (r *Registry) recoverRemovedModem(ctx context.Context, failed *Modem) error {
	var result error
	for attempt := range registryFailureRecoveryAttempts {
		if attempt > 0 {
			if err := sleepContext(ctx, registryWatchRetryDelay); err != nil {
				return errors.Join(result, err)
			}
		}
		if err := r.reconcile(ctx); err != nil {
			result = errors.Join(result, err)
		}
		current, err := r.findModem(failed.EquipmentIdentifier)
		if err == nil && samePhysicalModem(failed, current) {
			return nil
		}
		if err == nil {
			err = errors.New("recovered modem does not match failed physical device")
		}
		result = errors.Join(result, err)
		if r.cidRecoveryState(failed.Path()) == cidRecoverySuspended {
			break
		}
	}
	return result
}

func (r *Registry) cidRecoveryState(key string) cidRecoveryState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cidRecoveryStates[key]
}

func (r *Registry) advanceCIDRecoveryState(key string) cidRecoveryState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cidRecoveryStates == nil {
		r.cidRecoveryStates = make(map[string]cidRecoveryState)
	}
	state := cidRecoveryRetried
	if r.cidRecoveryStates[key] >= cidRecoveryRetried {
		state = cidRecoverySuspended
	}
	r.cidRecoveryStates[key] = state
	return state
}

func (r *Registry) clearCIDRecoveryState(key string) {
	r.mu.Lock()
	delete(r.cidRecoveryStates, key)
	r.mu.Unlock()
}

func (r *Registry) clearAbsentRecoveryStates(present map[string]wwanmodem.Device) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.cidRecoveryStates {
		if _, ok := present[key]; !ok {
			delete(r.cidRecoveryStates, key)
		}
	}
	for key := range r.pendingOpens {
		if _, ok := present[key]; !ok {
			delete(r.pendingOpens, key)
		}
	}
}
