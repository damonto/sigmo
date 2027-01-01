package lpa

import (
	"context"
	"errors"
	"fmt"

	euicchttp "github.com/damonto/euicc-go/http"
	"github.com/damonto/sigmo/internal/pkg/modem"
)

func lease(ctx context.Context, entry *poolEntry) (*Lease, error) {
	if entry == nil {
		return nil, errPoolRequired
	}
	if entry.pool == nil {
		return reserveLease(ctx, entry)
	}
	p := entry.pool
	p.mu.Lock()
	select {
	case <-entry.done:
		p.mu.Unlock()
		return nil, entry.err
	default:
	}
	ctx, finish := p.beginOperationLocked(ctx, entry.key.poolSlot)
	p.mu.Unlock()
	client, err := reserveLease(ctx, entry)
	// The channel may have been idle across a reactivation of the same ICCID.
	if err == nil && entry.key.modem.SIMIdentity() != entry.key.activation {
		err = errors.Join(errSIMSlotChanged, client.Invalidate())
		client = nil
	}
	return finishAcquisition(ctx, client, err, finish)
}

func finishAcquisition(ctx context.Context, client *Lease, err error, finish func()) (*Lease, error) {
	if err != nil {
		err = operationError(ctx, err)
		finish()
		return nil, err
	}
	client.finish = finish
	return client, nil
}

func reserveLease(ctx context.Context, entry *poolEntry) (_ *Lease, err error) {
	select {
	case <-entry.done:
		return nil, entry.err
	default:
	}
	var releaseSIMSlot func()
	if entry.key.modem != nil {
		releaseSIMSlot, err = entry.key.modem.ReserveSIMSlot(ctx)
		if err != nil {
			return nil, fmt.Errorf("reserve pooled LPA SIM slot: %w", err)
		}
		defer func() {
			if err != nil {
				releaseSIMSlot()
			}
		}()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-entry.done:
		return nil, entry.err
	case <-entry.gate:
	}
	defer func() {
		if err != nil {
			entry.gate <- struct{}{}
		}
	}()
	select {
	case <-entry.done:
		return nil, entry.err
	default:
	}
	if entry.lockKey != "" {
		if err := operationLocks.LockContext(ctx, entry.lockKey); err != nil {
			return nil, err
		}
		defer func() {
			if err != nil {
				operationLocks.Unlock(entry.lockKey)
			}
		}()
		select {
		case <-entry.done:
			return nil, entry.err
		default:
		}
	}
	if err := entry.checkPhysicalOwner(ctx); err != nil {
		return nil, err
	}
	return newPoolLease(ctx, entry, releaseSIMSlot), nil
}

// An external reader can take ownership while a caller waits for the SIM slot, entry
// gate or operation lock, without changing the modem's SIM identity.
func (entry *poolEntry) checkPhysicalOwner(ctx context.Context) error {
	if entry.key.modem == nil {
		return ctx.Err()
	}
	reader, err := entry.key.modem.CardReader(ctx, entry.key.slot)
	if err != nil {
		return fmt.Errorf("check pooled eUICC ownership: %w", err)
	}
	if reader.Managed {
		return errSIMSlotChanged
	}
	return ctx.Err()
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
	return newLease(entry.client, modem.CardReader{Slot: entry.key.slot}, func(disposition leaseDisposition) error {
		if previous != nil {
			raw.HTTP = previous
		}
		// An interrupted channel may now belong to the next card. Disconnect
		// the transport without issuing a logical close against that card.
		if modem.SIMCleanupContext(ctx).Err() != nil {
			disposition = leaseInvalidated
		}
		return releasePoolLease(entry, releaseSIMSlot, disposition)
	})
}

func releasePoolLease(entry *poolEntry, releaseSIMSlot func(), disposition leaseDisposition) error {
	defer func() {
		// A SIM change must still interrupt cleanup of a failed session.
		entry.client.operation.reset()
		if entry.lockKey != "" {
			operationLocks.Unlock(entry.lockKey)
		}
		entry.gate <- struct{}{}
		releaseReservation(releaseSIMSlot)
	}()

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
