package lpa

import (
	"context"
	"errors"
	"time"

	"github.com/damonto/sigmo/internal/pkg/modem"
)

var errPoolSIMChanged = errors.Join(errSIMSlotChanged, modem.ErrSIMActivationChanged)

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
		// A caller may already hold a lease on the next activation when this
		// notification arrives. Only the previous activation has ended.
		err := p.invalidateSIM(ctx, event.Modem, 0, &event.PreviousSIM)
		if err != nil && event.Modem != nil {
			event.Modem.Logger().Debug("refresh LPA clients after SIM change", "error", err)
		}
		p.warm(ctx, event.Modem)
	}
}

// admissionErrorLocked checks the pool and generation before registering work
// under p.mu. A device may have retired before its event reaches this pool.
func (p *Pool) admissionErrorLocked(m *modem.Modem) error {
	if p.closeDone != nil {
		return errPoolClosed
	}
	if m.Retired() || m.SIMReloadPending() {
		return ErrModemRetired
	}
	return nil
}

// Track work before releasing the pool lock, including discovery and channel
// creation, which do not have a pool entry yet. A successful acquisition keeps
// its cancellation registered until the borrower returns the lease.
func (p *Pool) beginOperationLocked(ctx context.Context, key poolSlot) (context.Context, func()) {
	return p.trackOperationLocked(ctx, key, false)
}

func (p *Pool) trackOperationLocked(ctx context.Context, key poolSlot, local bool) (context.Context, func()) {
	ctx, op := key.modem.BeginSIMOperation(ctx, modem.CardReader{Slot: key.slot, Managed: local})
	if p.operations == nil {
		p.operations = make(map[*modem.SIMOperation]poolSlot)
	}
	p.operations[op] = key
	return ctx, func() {
		p.mu.Lock()
		delete(p.operations, op)
		p.mu.Unlock()
		op.Finish()
	}
}

func (p *Pool) cancelAndDetachLocked(matches func(poolSlot) bool, cause error) []<-chan error {
	for op, key := range p.operations {
		if matches(key) {
			op.Cancel(cause)
		}
	}
	return p.detachEntriesLocked(matches, cause)
}

// Register closers before unlocking so shutdown joins clients detached earlier.
func (p *Pool) detachEntriesLocked(matches func(poolSlot) bool, cause error) []<-chan error {
	var results []<-chan error
	for key, entry := range p.entries {
		if matches(key.poolSlot) {
			closePoolEntryLocked(entry, cause)
			delete(p.entries, key)
			done := make(chan error, 1)
			p.wg.Go(func() { done <- entry.closeAfterLease() })
			results = append(results, done)
		}
	}
	for key := range p.secureElems {
		if matches(key) {
			delete(p.secureElems, key)
		}
	}
	for key := range p.failures {
		if matches(key.poolSlot) {
			delete(p.failures, key)
		}
	}
	return results
}

func (p *Pool) invalidateSIMSlot(ctx context.Context, m *modem.Modem, slot uint8) error {
	return p.invalidateSIM(ctx, m, max(slot, 1), nil)
}

// Reader takeover affects every activation in the slot. A registry event
// identifies its previous activation even when the slot number is unchanged.
func (p *Pool) invalidateSIM(ctx context.Context, m *modem.Modem, slot uint8, previous *modem.SIMIdentity) error {
	if p == nil || m == nil {
		return nil
	}
	p.mu.Lock()
	if p.closeDone != nil || m.Retired() {
		p.mu.Unlock()
		return nil
	}
	matchesActivation := func(id modem.SIMIdentity) bool { return previous == nil || id == *previous }
	results := p.cancelAndDetachLocked(func(key poolSlot) bool {
		return key.modem == m && (slot == 0 || key.slot == slot) && matchesActivation(key.activation)
	}, errPoolSIMChanged)
	if job := p.warming[m]; job != nil && matchesActivation(job.activation) {
		p.cancelWarmupLocked(m)
	}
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
	cause := errors.Join(ErrModemRetired, modem.ErrSIMActivationChanged)
	results := p.cancelAndDetachLocked(func(key poolSlot) bool { return key.modem == m }, cause)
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
	results := p.cancelAndDetachLocked(func(poolSlot) bool { return true }, errPoolClosed)
	p.wakeWaitersLocked(nil)
	unsubscribe := p.unsubscribe
	p.unsubscribe = nil
	go func() {
		if unsubscribe != nil {
			unsubscribe()
		}
		p.wg.Wait()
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
	if errors.Is(entry.err, modem.ErrSIMActivationChanged) {
		return entry.client.discard()
	}
	// Shutdown can overlap retirement after the last borrower has returned.
	// Bind the final logical close to the activation that opened the channel.
	ctx, operation := entry.key.modem.BeginSIMOperation(context.Background(), modem.CardReader{Slot: entry.key.slot})
	defer operation.Finish()
	if entry.key.modem != nil {
		release, err := entry.key.modem.ReserveSIMSlot(ctx)
		if err != nil {
			return entry.client.discard()
		}
		defer release()
	}
	if entry.lockKey != "" {
		if err := operationLocks.LockContext(ctx, entry.lockKey); err != nil {
			return entry.client.discard()
		}
		defer operationLocks.Unlock(entry.lockKey)
	}
	if entry.key.modem.SIMIdentity() != entry.key.activation || entry.checkPhysicalOwner(ctx) != nil {
		return entry.client.discard()
	}
	if ch := entry.client.channel; ch != nil {
		ch.cleanup = modem.SIMCleanupContext(ctx)
	}
	return entry.client.Close()
}

const poolCloseTimeout = 30 * time.Second
