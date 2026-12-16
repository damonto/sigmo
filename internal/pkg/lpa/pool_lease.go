package lpa

import (
	"context"
	"fmt"
)

func lease(ctx context.Context, entry *poolEntry) (*Lease, error) {
	if entry == nil {
		return nil, errPoolRequired
	}
	select {
	case <-entry.done:
		return nil, entry.err
	default:
	}
	var releaseSIMSlot func()
	if entry.modem != nil {
		var err error
		releaseSIMSlot, err = entry.modem.ReserveSIMSlot(ctx)
		if err != nil {
			return nil, fmt.Errorf("reserve pooled LPA SIM slot: %w", err)
		}
	}
	select {
	case <-ctx.Done():
		releaseReservation(releaseSIMSlot)
		return nil, ctx.Err()
	case <-entry.done:
		releaseReservation(releaseSIMSlot)
		return nil, entry.err
	case <-entry.gate:
	}
	select {
	case <-entry.done:
		entry.gate <- struct{}{}
		releaseReservation(releaseSIMSlot)
		return nil, entry.err
	default:
	}
	if entry.lockKey != "" {
		if err := operationLocks.LockContext(ctx, entry.lockKey); err != nil {
			entry.gate <- struct{}{}
			releaseReservation(releaseSIMSlot)
			return nil, err
		}
		select {
		case <-entry.done:
			operationLocks.Unlock(entry.lockKey)
			entry.gate <- struct{}{}
			releaseReservation(releaseSIMSlot)
			return nil, entry.err
		default:
		}
	}
	return newPoolLease(ctx, entry, releaseSIMSlot), nil
}

func newPoolLease(ctx context.Context, entry *poolEntry, releaseSIMSlot func()) *Lease {
	entry.client.operation.use(ctx)
	return newLease(entry.client, func(disposition leaseDisposition) error {
		defer func() {
			if entry.lockKey != "" {
				operationLocks.Unlock(entry.lockKey)
			}
			entry.gate <- struct{}{}
			releaseReservation(releaseSIMSlot)
		}()

		entry.client.operation.reset()
		if disposition == leaseReusable {
			return nil
		}
		if entry.pool != nil {
			entry.pool.mu.Lock()
			if entry.pool.entries[entry.key] == entry {
				delete(entry.pool.entries, entry.key)
				closePoolEntryLocked(entry, errPoolEntryRetired)
			}
			entry.pool.mu.Unlock()
		}
		return entry.client.discard()
	})
}

func releaseReservation(release func()) {
	if release != nil {
		release()
	}
}
