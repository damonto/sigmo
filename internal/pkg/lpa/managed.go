package lpa

import (
	"context"

	"github.com/damonto/sigmo/internal/pkg/modem"
)

// CheckProvisioning verifies that the current reader can maintain an RSP
// session. Transfers check this before changing the source or contacting
// the carrier. The download itself checks again on the same lease.
func (l *Lease) CheckProvisioning(ctx context.Context) error {
	if !l.reader.Managed {
		return ctx.Err()
	}
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return operationError(ctx, modem.CheckProvisioning(ctx, l.owner.channel.SmartCardChannel))
}

// Reader identifies the reserved slot and who controls its activation.
func (l *Lease) Reader() modem.CardReader {
	return l.reader
}

func (p *Pool) acquireTarget(ctx context.Context, m *modem.Modem, target poolTarget) (*Lease, error) {
	if target.activation == nil {
		return lease(ctx, target.entry)
	}
	return p.acquireManaged(ctx, m, target, nil)
}

// Managed channels are scoped to one activation. Close the channel when
// the borrower returns it instead of pooling it across activations.
func (p *Pool) acquireManaged(ctx context.Context, m *modem.Modem, target poolTarget, open ChannelFactory) (*Lease, error) {
	p.mu.Lock()
	if p.closeDone != nil {
		p.mu.Unlock()
		return nil, errPoolClosed
	}
	if p.isRetiredLocked(m) {
		p.mu.Unlock()
		return nil, errPoolModemRetired
	}
	ctx, finish := p.trackOperationLocked(ctx, poolSEKey{modem: m, slot: target.slot}, true)
	p.wg.Add(1)
	p.mu.Unlock()

	current := p.store.Snapshot()
	reader := modem.CardReader{Slot: target.slot, Managed: true}
	client, err := newModemClient(ctx, modemClientConfig{
		modem: m, settings: &current, reader: reader, activation: target.activation, open: open,
	})
	var session *Lease
	if err == nil {
		session = newLease(client, reader, func(leaseDisposition) error { return client.Close() })
	}
	return finishAcquisition(ctx, session, err, func() {
		finish()
		p.wg.Done()
	})
}
