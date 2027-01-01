package lpa

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

// ErrModemRetired means the caller must acquire a lease on the replacement generation.
var ErrModemRetired = modem.ErrModemRetired

var (
	errPoolClosed       = errors.New("LPA client pool is closed")
	errPoolRequired     = errors.New("LPA client pool is required")
	errPoolEntryRetired = errors.New("LPA client entry is retired")
)

// Pool owns long-lived, slot-scoped eUICC clients. A client is retained until
// its SIM identity changes, its modem generation retires, or the pool closes.
// A lease serializes APDU operations because an eUICC channel is not safe for
// concurrent use.
type Pool struct {
	store    *settings.Store
	registry *modem.Registry

	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu          sync.Mutex
	closeDone   chan struct{}
	closeErr    error
	entries     map[poolKey]*poolEntry
	creating    map[poolKey]chan struct{}
	failures    map[poolKey]error
	discovering map[poolSlot]chan struct{}
	secureElems map[poolSlot][]SE
	operations  map[*modem.SIMOperation]poolSlot
	warming     map[*modem.Modem]*poolWarmup
	unsubscribe func()
}

type poolKey struct {
	poolSlot
	seID string
}

type poolEntry struct {
	pool    *Pool
	key     poolKey
	client  *Client
	gate    chan struct{}
	done    chan struct{}
	err     error
	lockKey string
	cache   cardReadCache
}

func newPoolEntry(pool *Pool, key poolKey, client *Client, lockKey string) *poolEntry {
	entry := &poolEntry{
		pool:    pool,
		key:     key,
		client:  client,
		gate:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		lockKey: lockKey,
	}
	// Idle entries keep card data but must not retain the opening request.
	client.ctx = context.Background()
	client.cache = &entry.cache
	return entry
}

// NewPool starts eager LPA creation for each modem's active SIM slot and
// subscribes to future modem generations. Entries are refreshed after a SIM
// change and closed on modem replacement or pool shutdown.
func NewPool(ctx context.Context, store *settings.Store, registry *modem.Registry) (*Pool, error) {
	if store == nil {
		return nil, errors.New("settings store is required")
	}
	if registry == nil {
		return nil, errors.New("modem registry is required")
	}
	ctx, cancel := context.WithCancel(ctx)
	pool := &Pool{
		store:       store,
		registry:    registry,
		cancel:      cancel,
		entries:     make(map[poolKey]*poolEntry),
		creating:    make(map[poolKey]chan struct{}),
		failures:    make(map[poolKey]error),
		discovering: make(map[poolSlot]chan struct{}),
		secureElems: make(map[poolSlot][]SE),
	}
	unsubscribe, err := registry.Subscribe(ctx, func(event modem.ModemEvent) error {
		pool.handleModemEvent(ctx, event)
		return nil
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("subscribe LPA modem lifecycle: %w", err)
	}
	pool.unsubscribe = unsubscribe

	modems, err := registry.Modems(ctx)
	if err != nil {
		listErr := fmt.Errorf("list modems for LPA clients: %w", err)
		closeCtx, cancelClose := context.WithTimeout(context.WithoutCancel(ctx), poolCloseTimeout)
		closeErr := pool.Close(closeCtx)
		cancelClose()
		if closeErr != nil {
			return nil, errors.Join(listErr, fmt.Errorf("close lpa client pool: %w", closeErr))
		}
		return nil, listErr
	}
	for _, current := range modems {
		pool.warm(ctx, current)
	}
	return pool, nil
}

// Acquire returns a serialized lease of the client for the selected eUICC.
// Call Close when the operation completes.
func (p *Pool) Acquire(ctx context.Context, m *modem.Modem, seID string) (*Lease, error) {
	if p == nil {
		return nil, errPoolRequired
	}
	if m == nil {
		return nil, errors.New("modem is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	seID = strings.TrimSpace(seID)
	if seID == "" {
		return nil, ErrSERequired
	}
	targets, err := p.targets(ctx, m)
	if err != nil {
		return nil, err
	}
	for _, target := range targets {
		if target.se.ID == seID {
			client, err := p.acquireTarget(ctx, target)
			if err != nil {
				return nil, err
			}
			if err := client.checkTransferTarget(ctx); err != nil {
				return nil, errors.Join(err, client.Close())
			}
			return client, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrSENotFound, seID)
}

func (p *Pool) entry(key poolKey) *poolEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closeDone != nil {
		return nil
	}
	return p.entries[key]
}

func (p *Pool) createAndLease(ctx context.Context, key poolKey, aid []byte) (*Lease, error) {
	p.mu.Lock()
	if err := p.admissionErrorLocked(key.modem); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	if key.modem.SIMIdentity() != key.activation {
		p.mu.Unlock()
		return nil, errSIMSlotChanged
	}
	if err := p.failures[key]; err != nil {
		p.mu.Unlock()
		return nil, err
	}
	if entry := p.entries[key]; entry != nil {
		p.mu.Unlock()
		return lease(ctx, entry)
	}
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	if ready := p.creating[key]; ready != nil {
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ready:
			return p.createAndLease(ctx, key, aid)
		}
	}
	ready := make(chan struct{})
	p.creating[key] = ready
	p.wg.Add(1)
	defer p.wg.Done()
	defer p.finishCreation(key, ready)
	ctx, finish := p.beginOperationLocked(ctx, key.poolSlot)
	p.mu.Unlock()

	client, err := p.openAndLease(ctx, key, aid)
	return finishAcquisition(ctx, client, err, finish)
}

// openAndLease runs once per key. The new lease takes ownership of both
// reservations only after the pool accepts the client for this SIM activation.
func (p *Pool) openAndLease(ctx context.Context, key poolKey, aid []byte) (*Lease, error) {
	current := p.store.Snapshot()
	reservation, err := reserveChannel(ctx, key.modem)
	if err != nil {
		return nil, err
	}
	if reservation.slot != key.slot || key.modem.SIMIdentity() != key.activation {
		reservation.release()
		return nil, errSIMSlotChanged
	}
	client, err := newClientForSlot(ctx, modemClientConfig{
		modem:    key.modem,
		settings: &current,
		reader:   modem.CardReader{Slot: key.slot},
		aid:      aid,
	})
	p.mu.Lock()
	abortCreation := func(cause error) (*Lease, error) {
		p.mu.Unlock()
		var closeErr error
		if modem.SIMCleanupContext(ctx).Err() != nil || errors.Is(cause, errSIMSlotChanged) {
			closeErr = client.discard()
		} else {
			closeErr = client.Close()
		}
		reservation.release()
		return nil, errors.Join(cause, closeErr)
	}
	if cause := context.Cause(ctx); cause != nil {
		return abortCreation(errors.Join(cause, err))
	}
	if key.modem.SIMIdentity() != key.activation {
		return abortCreation(errors.Join(errSIMSlotChanged, err))
	}
	if err != nil {
		if errors.Is(err, errCacheableNoSupportedAID) {
			if p.failures == nil {
				p.failures = make(map[poolKey]error)
			}
			p.failures[key] = err
		}
		return abortCreation(err)
	}
	entry := newPoolEntry(p, key, client, reservation.key)
	p.entries[key] = entry
	p.mu.Unlock()
	return newPoolLease(ctx, entry, reservation.releaseSIMSlot), nil
}

func (p *Pool) finishCreation(key poolKey, ready chan<- struct{}) {
	p.mu.Lock()
	if p.creating[key] == ready {
		delete(p.creating, key)
		close(ready)
	}
	p.mu.Unlock()
}
