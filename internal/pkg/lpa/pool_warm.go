package lpa

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/damonto/sigmo/internal/pkg/modem"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

// poolWarmup identifies one attempt so its cleanup cannot remove a replacement
// started after a SIM change canceled the original attempt.
type poolWarmup struct {
	activation modem.SIMIdentity
	cancel     context.CancelFunc
}

func (p *Pool) warm(ctx context.Context, m *modem.Modem) {
	if p == nil || m == nil || ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	activation := m.SIMIdentity()
	previous := p.warming[m]
	if p.admissionErrorLocked(m) != nil || previous != nil && previous.activation == activation {
		p.mu.Unlock()
		return
	}
	if previous != nil {
		previous.cancel()
	}
	ctx, cancel := context.WithCancel(ctx)
	job := &poolWarmup{activation: activation, cancel: cancel}
	if p.warming == nil {
		p.warming = make(map[*modem.Modem]*poolWarmup)
	}
	p.warming[m] = job
	p.wg.Go(func() {
		select {
		case <-m.Done():
			cancel()
		case <-ctx.Done():
		}
	})
	p.wg.Go(func() {
		defer cancel()
		defer func() {
			p.mu.Lock()
			if p.warming[m] == job {
				delete(p.warming, m)
			}
			p.mu.Unlock()
		}()
		p.warmModem(ctx, m, job.activation)
	})
	p.mu.Unlock()
}

func (p *Pool) cancelWarmupLocked(m *modem.Modem) {
	if job := p.warming[m]; job != nil {
		job.cancel()
		delete(p.warming, m)
	}
}

func (p *Pool) warmModem(ctx context.Context, m *modem.Modem, activation modem.SIMIdentity) {
	if !waitForWarmableEUICC(ctx, m, activation) {
		return
	}
	for _, slot := range poolSlots(m) {
		source := poolSlot{modem: m, slot: slot, activation: activation}
		// A local reader has no modem channel to keep warm. A discovery
		// failure must not trigger a probe against a fallback SIM.
		if reader, err := m.CardReader(ctx, slot); reader.Managed || err != nil {
			continue
		}
		se, err := p.secureElementsForSlot(ctx, source)
		if err != nil {
			m.Logger().Debug("discover eUICC secure elements for LPA pool", "slot", slot, "error", err)
			continue
		}
		for _, currentSE := range se {
			key := source.elementKey(currentSE.ID)
			client, err := p.createAndLease(ctx, key, currentSE.AID)
			if err != nil {
				if !errors.Is(err, ErrNoSupportedAID) && ctx.Err() == nil {
					m.Logger().Debug("create LPA client", "slot", slot, "seId", currentSE.ID, "error", err)
				}
				continue
			}
			// The prewarm lease has no operation to run.
			if err := client.Close(); err != nil {
				m.Logger().Debug("release prewarmed LPA client", "slot", slot, "seId", currentSE.ID, "error", err)
			}
		}
	}
}

func waitForWarmableEUICC(ctx context.Context, m *modem.Modem, activation modem.SIMIdentity) bool {
	const pollInterval = 100 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return false
		}
		snapshot := m.Snapshot()
		if snapshot.SIMIdentity != activation {
			return false
		}
		ready, settled := warmableEUICCState(snapshot)
		if settled {
			return ready
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

func warmableEUICCState(snapshot modem.ModemSnapshot) (ready, settled bool) {
	switch snapshot.SIMKind() {
	case modem.SIMKindEUICC:
		isReady := snapshot.Status.SIM == wwanmodem.SIMStateReady &&
			snapshot.SIM != nil && strings.TrimSpace(snapshot.SIM.Identifier) != ""
		return isReady, isReady
	case modem.SIMKindPhysical:
		return false, true
	default:
		return false, snapshot.Status.SIM == wwanmodem.SIMStateAbsent
	}
}
