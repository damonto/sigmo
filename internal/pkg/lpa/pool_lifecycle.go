package lpa

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/damonto/sigmo/internal/pkg/modem"
)

func (p *Pool) handleModemEvent(ctx context.Context, event modem.ModemEvent) {
	if p == nil {
		return
	}
	switch event.Type {
	case modem.ModemEventAdded:
		p.warm(ctx, event.Modem)
	case modem.ModemEventChanged:
		p.retire(ctx, event.Previous)
		p.warm(ctx, event.Modem)
	case modem.ModemEventRemoved:
		p.retire(ctx, event.Modem)
	case modem.ModemEventSIMChanged:
		if err := p.invalidateSIMSlots(ctx, event.Modem, event.PreviousSIMSlot, event.SIMSlot); err != nil && event.Modem != nil {
			event.Modem.Logger().Debug("refresh LPA clients after SIM change", "error", err)
		}
		p.warm(ctx, event.Modem)
	}
}

// Track work before releasing the pool lock, including discovery and channel
// creation, which do not have a pool entry yet. A successful acquisition keeps
// its cancellation registered until the borrower returns the lease.
type poolOperation struct {
	key    poolSEKey
	cancel context.CancelCauseFunc
	local  bool
}

func (p *Pool) beginOperationLocked(ctx context.Context, key poolSEKey) (context.Context, func()) {
	return p.trackOperationLocked(ctx, key, false)
}

func (p *Pool) trackOperationLocked(ctx context.Context, key poolSEKey, local bool) (context.Context, func()) {
	ctx, cancel := modem.WithSIMOperation(ctx)
	op := &poolOperation{key: key, cancel: cancel, local: local}
	if p.operations == nil {
		p.operations = make(map[*poolOperation]struct{})
	}
	p.operations[op] = struct{}{}
	return ctx, func() {
		p.mu.Lock()
		delete(p.operations, op)
		p.mu.Unlock()
		cancel(nil)
	}
}

// detachEntriesLocked invalidates the affected clients and their discovery
// results together. A nil slot list retires the whole modem generation.
// Register each closer before unlocking so shutdown also joins clients
// detached by an earlier SIM or modem event. A nil modem selects all clients.
func (p *Pool) detachEntriesLocked(m *modem.Modem, slots []uint8, reason error) []<-chan error {
	matches := func(device *modem.Modem, slot uint8) bool {
		return m == nil || device == m && (slots == nil || slices.Contains(slots, slot))
	}
	// The card driver must distinguish removal from caller cancellation.
	// Only a still-current activation can receive a logical channel close.
	cause := reason
	if reason == errPoolModemRetired || reason == errSIMSlotChanged {
		cause = errors.Join(reason, modem.ErrSIMActivationChanged)
	}
	for op := range p.operations {
		// Local management deliberately withdraws the offered SIM. A
		// retired modem generation must still stop its local operations.
		if op.local && reason == errSIMSlotChanged {
			continue
		}
		if matches(op.key.modem, op.key.slot) {
			op.cancel(cause)
		}
	}
	var results []<-chan error
	for key, entry := range p.entries {
		if matches(key.modem, key.slot) {
			closePoolEntryLocked(entry, cause)
			delete(p.entries, key)
			done := make(chan error, 1)
			p.wg.Go(func() { done <- entry.closeAfterLease() })
			results = append(results, done)
		}
	}
	for key := range p.secureElems {
		if matches(key.modem, key.slot) {
			delete(p.secureElems, key)
		}
	}
	for key := range p.failures {
		if matches(key.modem, key.slot) {
			delete(p.failures, key)
		}
	}
	return results
}

func normalizedPoolSlots(values ...uint32) []uint8 {
	slots := make(map[uint8]struct{}, len(values))
	for _, current := range values {
		if current <= math.MaxUint8 {
			// Match ActiveSIMSlot's fallback when the modem omits the slot.
			slots[uint8(max(current, 1))] = struct{}{}
		}
	}
	result := make([]uint8, 0, len(slots))
	for slot := range slots {
		result = append(result, slot)
	}
	slices.Sort(result)
	return result
}

func (p *Pool) invalidateSIMSlots(ctx context.Context, m *modem.Modem, values ...uint32) error {
	if p == nil || m == nil {
		return nil
	}
	slots := normalizedPoolSlots(values...)
	if len(slots) == 0 {
		return nil
	}

	p.mu.Lock()
	if p.closeDone != nil || p.isRetiredLocked(m) {
		p.mu.Unlock()
		return nil
	}
	// An in-flight discovery belongs to the previous SIM identity. Its
	// replacement is warmed after the invalidated entries have been released.
	results := p.detachEntriesLocked(m, slots, errSIMSlotChanged)
	p.cancelWarmupLocked(m)
	p.mu.Unlock()
	return waitForEntryCleanup(ctx, results)
}

func (p *Pool) retire(ctx context.Context, m *modem.Modem) {
	if p == nil || m == nil {
		return
	}
	p.mu.Lock()
	if p.closeDone != nil {
		p.mu.Unlock()
		return
	}
	if p.retired == nil {
		p.retired = make(map[*modem.Modem]struct{})
	}
	p.retired[m] = struct{}{}
	results := p.detachEntriesLocked(m, nil, errPoolModemRetired)
	p.cancelWarmupLocked(m)
	p.wakeWaitersLocked(m)
	p.mu.Unlock()
	if err := waitForEntryCleanup(ctx, results); err != nil {
		m.Logger().Debug("close retired LPA clients", "error", err)
	}
}

// Close stops admission and waits for pool work and borrowed clients. A
// timeout ends only this wait. Later calls join the same shutdown and get
// its result, including any errors from closing the clients.
func (p *Pool) Close(ctx context.Context) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.closeDone == nil {
		p.startShutdownLocked()
	}
	done := p.closeDone
	p.mu.Unlock()

	select {
	case <-done:
		return p.closeErr
	case <-ctx.Done():
		// Prefer a completed shutdown when both channels are ready.
		select {
		case <-done:
			return p.closeErr
		default:
			return ctx.Err()
		}
	}
}

func (p *Pool) startShutdownLocked() {
	p.closeDone = make(chan struct{})
	if p.cancel != nil {
		p.cancel()
	}
	for m := range p.warming {
		p.cancelWarmupLocked(m)
	}
	results := p.detachEntriesLocked(nil, nil, errPoolClosed)
	p.wakeWaitersLocked(nil)
	unsubscribe := p.unsubscribe
	p.unsubscribe = nil
	go func() {
		if unsubscribe != nil {
			unsubscribe()
		}
		p.wg.Wait()
		p.mu.Lock()
		p.retired = nil
		p.mu.Unlock()
		p.closeErr = waitForEntryCleanup(context.Background(), results)
		close(p.closeDone)
	}()
}

// wakeWaitersLocked makes blocked callers recheck pool and modem state.
// Removing each channel first transfers responsibility for closing it from
// the in-flight operation to this method. A nil modem selects all waiters.
func (p *Pool) wakeWaitersLocked(m *modem.Modem) {
	for key, ready := range p.creating {
		if m == nil || key.modem == m {
			delete(p.creating, key)
			close(ready)
		}
	}
	for key, ready := range p.discovering {
		if m == nil || key.modem == m {
			delete(p.discovering, key)
			close(ready)
		}
	}
}

func (p *Pool) isRetiredLocked(m *modem.Modem) bool {
	_, ok := p.retired[m]
	return ok
}

func closePoolEntryLocked(entry *poolEntry, err error) {
	if entry == nil {
		return
	}
	if entry.done == nil {
		entry.done = make(chan struct{})
	}
	select {
	case <-entry.done:
		return
	default:
	}
	entry.err = err
	close(entry.done)
}

func waitForEntryCleanup(ctx context.Context, results []<-chan error) error {
	var result error
	for _, done := range results {
		select {
		case err := <-done:
			result = errors.Join(result, err)
		case <-ctx.Done():
			return errors.Join(result, ctx.Err())
		}
	}
	return result
}

func (entry *poolEntry) closeAfterLease() error {
	<-entry.gate
	// Discard only releases this transport. The replacement may already
	// own the slot lock, which is needed only for a logical channel close.
	if errors.Is(entry.err, modem.ErrSIMActivationChanged) {
		return entry.client.discard()
	}
	if entry.lockKey != "" {
		operationLocks.Lock(entry.lockKey)
		defer operationLocks.Unlock(entry.lockKey)
	}
	return entry.client.Close()
}

const poolCloseTimeout = 30 * time.Second
