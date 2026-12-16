package lpa

import (
	"context"
	"errors"
	"fmt"

	"github.com/damonto/sigmo/internal/pkg/modem"
)

type poolSEKey struct {
	modem *modem.Modem
	slot  uint8
}

type poolTarget struct {
	se       SE
	slot     uint8
	sourceID string
}

// SecureElements returns usable eUICC targets from the active SIM slot.
// Discovery and successful clients are retained by the pool, so a read-only
// refresh does not reopen a QMI or MBIM smart-card client.
func (p *Pool) SecureElements(ctx context.Context, m *modem.Modem) ([]SE, error) {
	if p == nil {
		return nil, errPoolRequired
	}
	if m == nil {
		return nil, errors.New("modem is required")
	}
	targets, err := p.targets(ctx, m)
	if err != nil {
		return nil, err
	}
	ses := make([]SE, len(targets))
	for i, target := range targets {
		ses[i] = target.se
	}
	return ses, nil
}

func (p *Pool) targets(ctx context.Context, m *modem.Modem) ([]poolTarget, error) {
	var (
		targets []poolTarget
		errs    error
	)
	for _, slot := range poolSlots(m) {
		ses, err := p.secureElementsForSlot(ctx, m, slot)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("discover eUICC in SIM slot %d: %w", slot, err))
			continue
		}
		for _, se := range ses {
			key := poolKey{modem: m, slot: slot, seID: se.ID}
			if p.entry(key) == nil {
				client, err := p.createAndLease(ctx, key, se.AID)
				if err != nil {
					errs = errors.Join(errs, fmt.Errorf("create LPA client for SIM slot %d SE %s: %w", slot, se.ID, err))
					continue
				}
				if err := client.Close(); err != nil {
					errs = errors.Join(errs, fmt.Errorf("release LPA client for SIM slot %d SE %s: %w", slot, se.ID, err))
					continue
				}
			}
			targets = append(targets, poolTarget{se: se, slot: slot, sourceID: se.ID})
		}
	}
	if len(targets) == 0 {
		if errs != nil {
			return nil, errs
		}
		return nil, ErrNoSupportedAID
	}
	return exposeTargets(targets), nil
}

func exposeTargets(targets []poolTarget) []poolTarget {
	counts := make(map[string]int, len(targets))
	for _, target := range targets {
		counts[target.sourceID]++
	}
	seen := make(map[string]bool, len(counts))
	for i := range targets {
		target := &targets[i]
		if counts[target.sourceID] == 1 {
			continue
		}
		target.se.Label = fmt.Sprintf("%s (SIM slot %d)", target.se.Label, target.slot)
		if seen[target.sourceID] {
			target.se.ID = fmt.Sprintf("%s-slot%d", target.sourceID, target.slot)
		}
		seen[target.sourceID] = true
	}
	return targets
}

func (p *Pool) secureElementsForSlot(ctx context.Context, m *modem.Modem, slot uint8) ([]SE, error) {
	key := poolSEKey{modem: m, slot: slot}
	p.mu.Lock()
	if p.closeDone != nil {
		p.mu.Unlock()
		return nil, errPoolClosed
	}
	if p.isRetiredLocked(m) {
		p.mu.Unlock()
		return nil, errPoolModemRetired
	}
	if cached, ok := p.secureElems[key]; ok {
		out := cloneSEs(cached)
		p.mu.Unlock()
		return out, nil
	}
	if p.discovering == nil {
		p.discovering = make(map[poolSEKey]chan struct{})
	}
	if ready := p.discovering[key]; ready != nil {
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ready:
			return p.secureElementsForSlot(ctx, m, slot)
		}
	}
	ready := make(chan struct{})
	p.discovering[key] = ready
	p.wg.Add(1)
	defer p.wg.Done()
	epoch := p.slotEpoch[key]
	p.mu.Unlock()
	current, err := discoverSEsForSlot(ctx, m, slot)
	p.mu.Lock()
	if p.discovering[key] == ready {
		delete(p.discovering, key)
		close(ready)
	}
	if p.slotEpoch[key] != epoch {
		p.mu.Unlock()
		return nil, errSIMSlotChanged
	}
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	if p.closeDone != nil {
		p.mu.Unlock()
		return nil, errPoolClosed
	}
	if p.isRetiredLocked(m) {
		p.mu.Unlock()
		return nil, errPoolModemRetired
	}
	p.secureElems[key] = cloneSEs(current)
	p.mu.Unlock()
	return current, nil
}

func cloneSEs(values []SE) []SE {
	result := make([]SE, len(values))
	for i, value := range values {
		result[i] = value
		result[i].AID = append([]byte(nil), value.AID...)
	}
	return result
}

func poolSlots(m *modem.Modem) []uint8 {
	slot, err := modem.ActiveSIMSlot(m)
	if err != nil {
		return nil
	}
	return []uint8{slot}
}
