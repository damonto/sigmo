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
var ErrModemRetired = errors.New("modem generation is retired")

var (
	errPoolClosed       = errors.New("LPA client pool is closed")
	errPoolModemRetired = ErrModemRetired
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
	discovering map[poolSEKey]chan struct{}
	secureElems map[poolSEKey][]SE
	slotEpoch   map[poolSEKey]uint64
	retired     map[*modem.Modem]struct{}
	warming     map[*modem.Modem]*poolWarmup
	unsubscribe func()
}

type poolKey struct {
	modem *modem.Modem
	slot  uint8
	seID  string
}

type poolEntry struct {
	pool    *Pool
	key     poolKey
	modem   *modem.Modem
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
		modem:   key.modem,
		client:  client,
		gate:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		lockKey: lockKey,
	}
	client.clientView.cache = &entry.cache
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
		discovering: make(map[poolSEKey]chan struct{}),
		secureElems: make(map[poolSEKey][]SE),
		slotEpoch:   make(map[poolSEKey]uint64),
		retired:     make(map[*modem.Modem]struct{}),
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
	p.mu.Lock()
	if p.closeDone != nil {
		p.mu.Unlock()
		return nil, errPoolClosed
	}
	if p.isRetiredLocked(m) {
		p.mu.Unlock()
		return nil, errPoolModemRetired
	}
	p.mu.Unlock()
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
			key := poolKey{modem: m, slot: target.slot, seID: target.sourceID}
			entry := p.entry(key)
			if entry == nil {
				return nil, fmt.Errorf("%w: %s", ErrSENotFound, seID)
			}
			return lease(ctx, entry)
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
	if p.closeDone != nil {
		p.mu.Unlock()
		return nil, errPoolClosed
	}
	if p.isRetiredLocked(key.modem) {
		p.mu.Unlock()
		return nil, errPoolModemRetired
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
	seKey := poolSEKey{modem: key.modem, slot: key.slot}
	epoch := p.slotEpoch[seKey]
	p.mu.Unlock()

	return p.openAndLease(ctx, key, aid, epoch)
}

// openAndLease runs once per key. The new lease takes ownership of both
// reservations only after the pool accepts the client for this slot epoch.
func (p *Pool) openAndLease(ctx context.Context, key poolKey, aid []byte, epoch uint64) (*Lease, error) {
	current := p.store.Snapshot()
	releaseSIMSlot, err := key.modem.ReserveSIMSlot(ctx)
	if err != nil {
		return nil, fmt.Errorf("reserve pooled LPA SIM slot: %w", err)
	}
	activeSlot, err := modem.ActiveSIMSlot(key.modem)
	if err != nil {
		releaseSIMSlot()
		return nil, err
	}
	if activeSlot != key.slot {
		releaseSIMSlot()
		return nil, errSIMSlotChanged
	}

	lockKey := lpaLockKey(key.modem, key.slot)
	if err := operationLocks.LockContext(ctx, lockKey); err != nil {
		releaseSIMSlot()
		return nil, fmt.Errorf("reserve LPA client: %w", err)
	}
	client, err := newClientForSlot(ctx, modemClientConfig{
		modem:    key.modem,
		settings: &current,
		slot:     key.slot,
		aid:      aid,
	})
	p.mu.Lock()
	abortCreation := func(cause error) (*Lease, error) {
		p.mu.Unlock()
		closeErr := client.Close()
		operationLocks.Unlock(lockKey)
		releaseSIMSlot()
		return nil, errors.Join(cause, closeErr)
	}
	seKey := poolSEKey{modem: key.modem, slot: key.slot}
	if p.slotEpoch[seKey] != epoch {
		return abortCreation(errors.Join(errSIMSlotChanged, err))
	}
	if err != nil {
		if p.closeDone == nil && !p.isRetiredLocked(key.modem) && errors.Is(err, errCacheableNoSupportedAID) {
			if p.failures == nil {
				p.failures = make(map[poolKey]error)
			}
			p.failures[key] = err
		}
		return abortCreation(err)
	}
	if err := ctx.Err(); err != nil {
		return abortCreation(err)
	}
	if p.closeDone != nil {
		return abortCreation(errPoolClosed)
	}
	if p.isRetiredLocked(key.modem) {
		return abortCreation(errPoolModemRetired)
	}
	entry := newPoolEntry(p, key, client, lockKey)
	p.entries[key] = entry
	p.mu.Unlock()
	return newPoolLease(ctx, entry, releaseSIMSlot), nil
}

func (p *Pool) finishCreation(key poolKey, ready chan<- struct{}) {
	p.mu.Lock()
	if p.creating[key] == ready {
		delete(p.creating, key)
		close(ready)
	}
	p.mu.Unlock()
}
