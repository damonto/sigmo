package modem

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	devicewwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
)

var (
	simSettleDelay         = 100 * time.Millisecond
	simVisiblePollInterval = time.Second
	simProbeTimeout        = 3 * time.Second
)

// SIMTarget describes the slot, profile and readiness required after a SIM change.
type SIMTarget struct {
	Slot              uint32
	ICCID             string
	PreviousSlot      uint32
	PreviousICCID     string
	RequireActiveSlot bool
	RequireClassified bool
	RequireEUICC      bool
	AllowLocked       bool
}

type simRefreshResult struct {
	Modem          *Modem
	ReloadObserved bool
}

type currentModemRead struct {
	Modem          *Modem
	SIMVisible     bool
	ReloadObserved bool
}

func (t SIMTarget) valid() bool { return t.Slot != 0 || strings.TrimSpace(t.ICCID) != "" }

func (r *Registry) ensureSIMVisible(ctx context.Context, current *Modem, target SIMTarget) (simRefreshResult, error) {
	if current == nil {
		return simRefreshResult{}, errModemRequired
	}
	if !target.valid() {
		return simRefreshResult{}, errors.New("SIM target is required")
	}
	provisioned := make(map[uint64]bool)
	active := current
	reloadObserved := false
	for {
		read, err := r.readCurrentModemWithReload(ctx, active, target, reloadObserved)
		if read.Modem != nil {
			active = read.Modem
		}
		reloadObserved = reloadObserved || read.ReloadObserved
		if err == nil && read.SIMVisible {
			return simRefreshResult{Modem: active, ReloadObserved: reloadObserved}, nil
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			slog.Debug("read modem while waiting for SIM", "imei", current.EquipmentIdentifier, "error", err)
		}
		if errors.Is(err, ErrNotFound) {
			if err := waitForSIMRefresh(ctx, active, simVisiblePollInterval); err != nil {
				return simRefreshResult{}, err
			}
			continue
		}

		probeTimedOut := errors.Is(err, context.DeadlineExceeded)
		if !probeTimedOut {
			if err := sleepContext(ctx, simSettleDelay); err != nil {
				return simRefreshResult{}, err
			}
			read, err = r.readCurrentModemWithReload(ctx, active, target, reloadObserved)
			if read.Modem != nil {
				active = read.Modem
			}
			reloadObserved = reloadObserved || read.ReloadObserved
			if err == nil && read.SIMVisible {
				return simRefreshResult{Modem: active, ReloadObserved: reloadObserved}, nil
			}
			probeTimedOut = errors.Is(err, context.DeadlineExceeded)
		}

		generation := active.Generation()
		if !target.RequireActiveSlot && !probeTimedOut && !provisioned[generation] && !active.SIMReloadPending() {
			provisionCtx, cancel := context.WithTimeout(ctx, simProbeTimeout)
			provisionErr := r.activateProvisioningTransport(provisionCtx, active, target)
			cancel()
			if provisionErr == nil || errors.Is(provisionErr, devicewwan.ErrUnsupported) {
				provisioned[generation] = true
			}
			if provisionErr != nil && !errors.Is(provisionErr, devicewwan.ErrUnsupported) {
				slog.Warn("activate modem provisioning while waiting for SIM", "imei", active.EquipmentIdentifier, "generation", generation, "error", provisionErr)
			}
		}
		if err := ctx.Err(); err != nil {
			return simRefreshResult{}, err
		}
		if err := waitForSIMRefresh(ctx, active, simVisiblePollInterval); err != nil {
			return simRefreshResult{}, err
		}
	}
}

func waitForSIMRefresh(ctx context.Context, modem *Modem, timeout time.Duration) error {
	if timeout <= 0 {
		return ctx.Err()
	}
	_, _, refresh := modem.currentSIMRefresh()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-refresh:
		return nil
	case <-timer.C:
		return nil
	}
}

func (r *Registry) activateProvisioningTransport(ctx context.Context, current *Modem, target SIMTarget) error {
	slot, err := deviceTargetSlot(current, target)
	if err != nil {
		return err
	}
	device, err := openQMIDeviceForSlot(current, slot, r.deviceOpener())
	if err != nil {
		return err
	}
	return device.ActivateProvisioningIfSIMMissing(ctx)
}

func (r *Registry) deviceOpener() deviceControlOpener {
	if r == nil {
		return nil
	}
	return r.openDevice
}

func (r *Registry) readCurrentModem(ctx context.Context, current *Modem, target SIMTarget) (currentModemRead, error) {
	return r.readCurrentModemWithReload(ctx, current, target, false)
}

func (r *Registry) readCurrentModemWithReload(ctx context.Context, current *Modem, target SIMTarget, reloadObserved bool) (currentModemRead, error) {
	modem, err := r.findModem(current.EquipmentIdentifier)
	if err != nil {
		return currentModemRead{Modem: current, ReloadObserved: true}, err
	}
	reloaded := modem.Generation() != current.Generation() || modem.Path() != current.Path()
	observedReload := reloadObserved || reloaded
	if modem.SIMReloadPending() {
		return currentModemRead{Modem: modem, ReloadObserved: observedReload}, nil
	}
	// A PIN-locked profile can hide its ICCID and active slot. Accept that
	// state only after the registry has observed the modem generation created
	// by the profile refresh, never from the generation that issued the switch.
	if activeSIMTargetReady(modem, target) || (observedReload && lockedSIMTargetReady(modem, target)) {
		return r.confirmCurrentReadyModem(currentModemRead{Modem: modem, SIMVisible: true, ReloadObserved: observedReload})
	}
	if target.RequireActiveSlot {
		if shouldRefreshSIMClassification(modem, target) {
			probeCtx, cancel := context.WithTimeout(ctx, simProbeTimeout)
			_, refreshErr := modem.SIMs().Primary(probeCtx)
			cancel()
			if refreshErr != nil {
				return currentModemRead{Modem: modem, ReloadObserved: observedReload}, fmt.Errorf("refresh active SIM metadata: %w", refreshErr)
			}
		}
		return r.confirmCurrentReadyModem(currentModemRead{
			Modem:          modem,
			SIMVisible:     activeSIMTargetReady(modem, target),
			ReloadObserved: observedReload,
		})
	}
	probeCtx, cancel := context.WithTimeout(ctx, simProbeTimeout)
	defer cancel()
	read, err := r.readCurrentSIM(probeCtx, modem, target, reloaded)
	if err != nil {
		read.ReloadObserved = observedReload
		return read, err
	}
	read.ReloadObserved = observedReload
	return r.confirmCurrentReadyModem(read)
}

// confirmCurrentReadyModem prevents an in-flight SIM probe from reporting a
// retired modem generation as ready.
func (r *Registry) confirmCurrentReadyModem(read currentModemRead) (currentModemRead, error) {
	if read.Modem == nil || !read.SIMVisible {
		return read, nil
	}
	if read.Modem.SIMReloadPending() {
		read.SIMVisible = false
		return read, nil
	}
	current, err := r.findModem(read.Modem.EquipmentIdentifier)
	if err != nil {
		read.SIMVisible = false
		read.ReloadObserved = true
		return read, err
	}
	if current != read.Modem {
		return currentModemRead{Modem: current, ReloadObserved: true}, nil
	}
	return read, nil
}

func (r *Registry) readCurrentSIM(ctx context.Context, modem *Modem, target SIMTarget, reloaded bool) (currentModemRead, error) {
	slot, err := deviceTargetSlot(modem, target)
	if err != nil {
		return currentModemRead{Modem: modem, ReloadObserved: reloaded}, err
	}
	device, err := openDeviceForSlot(modem, slot, r.deviceOpener())
	if err != nil {
		return currentModemRead{Modem: modem, ReloadObserved: reloaded}, err
	}
	state, err := device.SIMState(ctx, devicewwan.Target{Slot: target.Slot, ICCID: strings.TrimSpace(target.ICCID)})
	if err != nil {
		return currentModemRead{Modem: modem, ReloadObserved: reloaded}, fmt.Errorf("read SIM state: %w", err)
	}
	if state.Ready && state.ICCID != "" {
		modem.applyActiveSIMIdentity(state.Slot, state.ICCID)
		if targetRequiresClassification(target) && modem.Snapshot().SIMKind() == SIMKindUnknown {
			// SIMState only confirms the profile identity. Refresh the full SIM
			// metadata so ATR-based eUICC classification can settle before an
			// operation is reported as complete.
			if _, metadataErr := modem.SIMs().Primary(ctx); metadataErr != nil && ctx.Err() != nil {
				return currentModemRead{Modem: modem, ReloadObserved: reloaded}, ctx.Err()
			}
		}
	}
	visible := state.Matches && state.Ready
	if visible && targetRequiresClassification(target) {
		visible = target.matchesKind(modem.Snapshot().SIMKind())
	}
	return currentModemRead{
		Modem:          modem,
		SIMVisible:     visible,
		ReloadObserved: reloaded,
	}, nil
}
