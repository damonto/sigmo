package modem

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// SwitchSIMSlot keeps the active-slot reservation through both the modem
// command and the registry refresh that observes the selected physical card.
func (r *Registry) SwitchSIMSlot(ctx context.Context, current *Modem, slot uint32) (*Modem, error) {
	if current == nil {
		return nil, errModemRequired
	}
	if r == nil {
		return nil, errors.New("modem registry is required")
	}
	if err := current.validatePrimarySIMSlot(slot); err != nil {
		return nil, fmt.Errorf("set primary SIM slot: %w", err)
	}
	target := current.SIMIdentity()
	var result *Modem
	err := r.WithSIMChange(ctx, current, func(ctx context.Context, active *Modem) error {
		if active != current {
			return ErrSIMChanged
		}
		release, err := active.ReserveSIMSlot(ctx)
		if err != nil {
			return fmt.Errorf("reserve SIM slot: %w", err)
		}
		defer release()
		snapshot := current.Snapshot()
		if snapshot.SIMIdentity != target || current.SIMReloadPending() {
			return ErrSIMChanged
		}
		previousICCID := ""
		if snapshot.SIM != nil {
			previousICCID = snapshot.SIM.Identifier
		}
		if err := current.setPrimarySIMSlot(ctx, slot); err != nil {
			err = fmt.Errorf("set primary SIM slot: %w", err)
			if !IsTransientRestartError(err) {
				return err
			}
		}
		result, err = r.EnsureSIMVisible(ctx, current, SIMTarget{
			Slot:              slot,
			PreviousSlot:      snapshot.PrimarySIMSlot,
			PreviousICCID:     previousICCID,
			RequireActiveSlot: true,
			RequireClassified: true,
		})
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("wait for modem: %w", err)
		}
		return err
	})
	return result, err
}

// EnsureSIMVisible waits for the selected target on the current modem generation.
func (r *Registry) EnsureSIMVisible(ctx context.Context, current *Modem, target SIMTarget) (*Modem, error) {
	if current == nil {
		return nil, errModemRequired
	}
	previous := current.SIMIdentity()
	if target.PreviousSlot != 0 {
		previous.Slot = target.PreviousSlot
	}
	if iccid := strings.TrimSpace(target.PreviousICCID); iccid != "" {
		previous.ICCID = iccid
	}
	result, err := r.ensureSIMVisible(ctx, current, target)
	if err != nil {
		return nil, err
	}
	if !result.ReloadObserved {
		r.publishSIMChanged(result.Modem, previous)
	}
	return result.Modem, nil
}
