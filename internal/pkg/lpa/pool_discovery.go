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
	se   SE
	slot uint8
	// A replacement SIM can expose the same SE ID. Pin the local
	// activation or the pooled entry until the caller takes the lease.
	activation *modem.SIMIdentity
	entry      *poolEntry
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
		identity := m.SIMIdentity()
		reader, err := m.CardReader(ctx, slot)
		if err != nil {
			return nil, fmt.Errorf("check local eUICC ownership: %w", err)
		}
		if reader.Managed {
			// The former physical SIM may still have a cached client or a
			// negative AID result. Never lend either to a local reader.
			if err := p.invalidateSIMSlots(ctx, m, uint32(slot)); err != nil {
				return nil, fmt.Errorf("retire previous SIM clients: %w", err)
			}
			p.mu.Lock()
			closed, retired := p.closeDone != nil, p.isRetiredLocked(m)
			p.mu.Unlock()
			if closed {
				return nil, errPoolClosed
			}
			if retired {
				return nil, errPoolModemRetired
			}
			if m.SIMIdentity() != identity {
				return nil, errSIMSlotChanged
			}
			targets = append(targets, poolTarget{se: defaultSE, slot: slot, activation: &identity})
			continue
		}
		// Keep the whole lookup on one activation. Waiters share another
		// caller's discovery or creation, but must never retry its AID on
		// the next SIM after that caller releases them.
		p.mu.Lock()
		slotCtx, finish := p.beginOperationLocked(ctx, poolSEKey{modem: m, slot: slot})
		p.mu.Unlock()
		defer finish()
		ses, err := p.secureElementsForSlot(slotCtx, m, slot)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("discover eUICC in SIM slot %d: %w", slot, operationError(slotCtx, err)))
			continue
		}
		for _, se := range ses {
			key := poolKey{modem: m, slot: slot, seID: se.ID}
			entry := p.entry(key)
			if entry == nil {
				client, err := p.createAndLease(slotCtx, key, se.AID)
				if err != nil {
					errs = errors.Join(errs, fmt.Errorf("create LPA client for SIM slot %d SE %s: %w", slot, se.ID, err))
					continue
				}
				if err := client.Close(); err != nil {
					errs = errors.Join(errs, fmt.Errorf("release LPA client for SIM slot %d SE %s: %w", slot, se.ID, err))
					continue
				}
				entry = p.entry(key)
				if entry == nil {
					errs = errors.Join(errs, fmt.Errorf("%w: %s", ErrSENotFound, se.ID))
					continue
				}
			}
			targets = append(targets, poolTarget{se: se, slot: slot, entry: entry})
		}
		if cause := context.Cause(slotCtx); cause != nil {
			return nil, errors.Join(cause, errs)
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
		counts[target.se.ID]++
	}
	seen := make(map[string]bool, len(counts))
	for i := range targets {
		target := &targets[i]
		id := target.se.ID
		if counts[id] == 1 {
			continue
		}
		target.se.Label = fmt.Sprintf("%s (SIM slot %d)", target.se.Label, target.slot)
		if seen[id] {
			target.se.ID = fmt.Sprintf("%s-slot%d", id, target.slot)
		}
		seen[id] = true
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
	ctx, finish := p.beginOperationLocked(ctx, key)
	defer finish()
	p.mu.Unlock()
	current, err := discoverSEsForSlot(ctx, m, slot)
	p.mu.Lock()
	if p.discovering[key] == ready {
		delete(p.discovering, key)
		close(ready)
	}
	if cause := context.Cause(ctx); cause != nil {
		p.mu.Unlock()
		return nil, cause
	}
	if err != nil {
		p.mu.Unlock()
		return nil, err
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
