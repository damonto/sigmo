package lpa

import (
	"context"
	"fmt"

	euicchttp "github.com/damonto/euicc-go/http"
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
	// Legacy notification methods inherit the lease context. Discovery and download
	// can still narrow it through the native HTTP client.
	raw := entry.client.rawClient()
	var previous *euicchttp.Client
	if raw != nil && raw.HTTP != nil {
		previous = raw.HTTP
		raw.HTTP = previous.WithContext(ctx)
	}
	return newLease(entry.client, func(disposition leaseDisposition) error {
		if previous != nil {
			raw.HTTP = previous
		}
		return releasePoolLease(entry, releaseSIMSlot, disposition)
	})
}

func releasePoolLease(entry *poolEntry, releaseSIMSlot func(), disposition leaseDisposition) error {
	defer func() {
		if entry.lockKey != "" {
			operationLocks.Unlock(entry.lockKey)
		}
		entry.gate <- struct{}{}
		releaseReservation(releaseSIMSlot)
	}()

	entry.client.operation.reset()
	if disposition == leaseReusable && entry.client.channel.reusable() {
		return nil
	}
	if entry.pool != nil {
		entry.pool.mu.Lock()
		if entry.pool.entries[entry.key] == entry {
			delete(entry.pool.entries, entry.key)
			closePoolEntryLocked(entry, errPoolEntryRetired)
		} else if disposition == leaseReusable {
			// A concurrent SIM change or shutdown owns cleanup after the gate opens.
			entry.pool.mu.Unlock()
			return nil
		}
		entry.pool.mu.Unlock()
	}
	if disposition == leaseInvalidated {
		return entry.client.discard()
	}
	return entry.client.Close()
}

func releaseReservation(release func()) {
	if release != nil {
		release()
	}
}
