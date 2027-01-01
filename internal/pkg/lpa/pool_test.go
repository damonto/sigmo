package lpa

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/damonto/euicc-go/driver"
	euicclpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/sigmo/internal/pkg/modem"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

func TestOwnedClientsDoNotExposeRawClient(t *testing.T) {
	for name, typ := range map[string]reflect.Type{
		"Client": reflect.TypeOf(Client{}),
		"Lease":  reflect.TypeOf(Lease{}),
	} {
		if _, ok := typ.FieldByName("Client"); ok {
			t.Fatalf("%s exposes the raw eUICC client", name)
		}
	}
}

func TestLeaseSerializesAPDUOperations(t *testing.T) {
	entry := &poolEntry{client: &Client{}, gate: make(chan struct{}, 1)}
	entry.gate <- struct{}{}

	first, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatalf("first lease: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := lease(ctx, entry); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second lease error = %v, want deadline exceeded", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("release first lease: %v", err)
	}
	second, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatalf("second lease after release: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("release second lease: %v", err)
	}
}

func TestLeaseReservesSIMSlotUntilClose(t *testing.T) {
	m := new(modem.Modem)
	entry := &poolEntry{key: currentPoolSlot(m, 1).elementKey(SEIDDefault), client: &Client{}, gate: make(chan struct{}, 1)}
	entry.gate <- struct{}{}

	client, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatalf("lease() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := m.ReserveSIMSlot(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ReserveSIMSlot() during lease error = %v, want %v", err, context.DeadlineExceeded)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("release lease: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second release lease: %v", err)
	}

	release, err := m.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatalf("ReserveSIMSlot() after lease error = %v", err)
	}
	release()
}

func TestLeaseCancellationReleasesGateAndSIMReservation(t *testing.T) {
	m := new(modem.Modem)
	key := "test:lease-cancellation"
	operationLocks.Lock(key)
	locked := true
	t.Cleanup(func() {
		if locked {
			operationLocks.Unlock(key)
		}
	})
	entry := &poolEntry{
		key:     currentPoolSlot(m, 1).elementKey(SEIDDefault),
		client:  &Client{},
		gate:    make(chan struct{}, 1),
		lockKey: key,
	}
	entry.gate <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := lease(ctx, entry); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lease() error = %v, want %v", err, context.DeadlineExceeded)
	}

	operationLocks.Unlock(key)
	locked = false
	client, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatalf("lease() after cancellation error = %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("release lease: %v", err)
	}
}

func TestLeaseBindsCallerContextForPersistentClient(t *testing.T) {
	base := t.Context()
	entry := &poolEntry{
		client: &Client{clientView: clientView{ctx: base}},
		gate:   make(chan struct{}, 1),
	}
	entry.gate <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())

	client, err := lease(ctx, entry)
	if err != nil {
		t.Fatalf("lease() error = %v", err)
	}
	cancel()
	if !errors.Is(client.ctx.Err(), context.Canceled) {
		t.Fatalf("operation context error = %v, want %v", client.ctx.Err(), context.Canceled)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("release lease: %v", err)
	}
	next, err := lease(base, entry)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if next.ctx != base || client.ctx.Err() == nil {
		t.Fatal("reusing the card changed the lifetime of a lease")
	}
}

type pooledTestChannel struct {
	fakeSmartCardChannel
	failed bool
}

func (c *pooledTestChannel) Reusable() bool { return !c.failed }

func TestLeaseCloseRetiresFailedSession(t *testing.T) {
	channel := &pooledTestChannel{}
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{AID: supportedAIDs[0]}, func(context.Context) (driver.SmartCardChannel, error) {
		return channel, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	key := poolKey{}
	pool := &Pool{entries: make(map[poolKey]*poolEntry)}
	entry := newPoolEntry(pool, key, client, "")
	pool.entries[key] = entry
	first := newPoolLease(t.Context(), entry, nil)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if pool.entry(key) != entry || channel.disconnects != 0 {
		t.Fatal("retired healthy session")
	}
	second, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	channel.failed = true
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if pool.entry(key) != nil || channel.closeLogicalChannels != 1 || channel.disconnects != 1 {
		t.Fatalf("entry retained = %t, logical closes = %d, disconnects = %d", pool.entry(key) != nil, channel.closeLogicalChannels, channel.disconnects)
	}
	if _, err := lease(t.Context(), entry); !errors.Is(err, errPoolEntryRetired) {
		t.Fatalf("lease after failure: %v", err)
	}
}

func TestLeaseInvalidateRetiresAndClosesPersistentClient(t *testing.T) {
	var closes atomic.Int32
	key := poolKey{}
	pool := &Pool{entries: make(map[poolKey]*poolEntry)}
	entry := &poolEntry{
		pool: pool,
		key:  key,
		client: &Client{shutdown: func() error {
			closes.Add(1)
			return nil
		}},
		gate: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	entry.gate <- struct{}{}
	pool.entries[key] = entry

	client, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatalf("lease() error = %v", err)
	}
	if err := client.Invalidate(); err != nil {
		t.Fatalf("Invalidate() error = %v", err)
	}
	if got := closes.Load(); got != 1 {
		t.Fatalf("persistent client close calls = %d, want 1", got)
	}
	if pool.entries[key] != nil {
		t.Fatal("retired entry remains in pool")
	}
	if _, err := lease(t.Context(), entry); !errors.Is(err, errPoolEntryRetired) {
		t.Fatalf("lease() after refresh close error = %v, want %v", err, errPoolEntryRetired)
	}
}

func TestLeaseInvalidateReleasesResourcesAfterDisconnectError(t *testing.T) {
	disconnectErr := errors.New("disconnect pooled client")
	m := new(modem.Modem)
	key := currentPoolSlot(m, 1).elementKey(SEIDDefault)
	lockKey := "test:lease-invalidate-error"
	pool := &Pool{entries: make(map[poolKey]*poolEntry)}
	entry := &poolEntry{
		pool:    pool,
		key:     key,
		client:  &Client{shutdown: func() error { return disconnectErr }},
		gate:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		lockKey: lockKey,
	}
	entry.gate <- struct{}{}
	pool.entries[key] = entry

	client, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatalf("lease() error = %v", err)
	}
	if err := client.Invalidate(); !errors.Is(err, disconnectErr) {
		t.Fatalf("Invalidate() error = %v, want %v", err, disconnectErr)
	}

	select {
	case <-entry.gate:
		entry.gate <- struct{}{}
	default:
		t.Fatal("lease gate was not released")
	}

	lockCtx, cancelLock := context.WithTimeout(t.Context(), time.Second)
	defer cancelLock()
	if err := operationLocks.LockContext(lockCtx, lockKey); err != nil {
		t.Fatalf("LPA lock after Invalidate() error = %v", err)
	}
	operationLocks.Unlock(lockKey)

	slotCtx, cancelSlot := context.WithTimeout(t.Context(), time.Second)
	defer cancelSlot()
	release, err := m.ReserveSIMSlot(slotCtx)
	if err != nil {
		t.Fatalf("ReserveSIMSlot() after Invalidate() error = %v", err)
	}
	release()
}

func TestLeaseRejectsRetiredEntry(t *testing.T) {
	entryErr := errors.New("entry retired")
	entry := &poolEntry{
		client: &Client{},
		gate:   make(chan struct{}, 1),
		done:   make(chan struct{}),
		err:    entryErr,
	}
	entry.gate <- struct{}{}
	close(entry.done)

	if _, err := lease(t.Context(), entry); !errors.Is(err, entryErr) {
		t.Fatalf("lease() error = %v, want %v", err, entryErr)
	}
}

func TestRetireWakesOnlyWaitersForTheOldModem(t *testing.T) {
	old := &modem.Modem{EquipmentIdentifier: "modem"}
	replacement := &modem.Modem{EquipmentIdentifier: "modem"}
	oldCreate, oldDiscover := make(chan struct{}), make(chan struct{})
	newCreate, newDiscover := make(chan struct{}), make(chan struct{})
	p := &Pool{
		creating: map[poolKey]chan struct{}{
			currentPoolSlot(old, 1).elementKey(SEIDDefault):         oldCreate,
			currentPoolSlot(replacement, 1).elementKey(SEIDDefault): newCreate,
		},
		discovering: map[poolSlot]chan struct{}{
			{modem: old}:         oldDiscover,
			{modem: replacement}: newDiscover,
		},
	}
	p.retire(t.Context(), old)
	for _, ready := range []chan struct{}{oldCreate, oldDiscover} {
		select {
		case <-ready:
		default:
			t.Fatal("retired modem still has blocked waiters")
		}
	}
	for _, ready := range []chan struct{}{newCreate, newDiscover} {
		select {
		case <-ready:
			t.Fatal("retirement interrupted a replacement modem")
		default:
		}
	}
}

func TestPoolCloseClosesPersistentClientOnce(t *testing.T) {
	var closes atomic.Int32
	entry := &poolEntry{
		client: &Client{shutdown: func() error {
			closes.Add(1)
			return nil
		}},
		gate: make(chan struct{}, 1),
	}
	entry.gate <- struct{}{}
	p := &Pool{
		cancel:      func() {},
		entries:     map[poolKey]*poolEntry{{}: entry},
		creating:    make(map[poolKey]chan struct{}),
		failures:    make(map[poolKey]error),
		secureElems: make(map[poolSlot][]SE),
	}

	if err := p.Close(t.Context()); err != nil {
		t.Fatalf("Pool.Close() error = %v", err)
	}
	if err := p.Close(t.Context()); err != nil {
		t.Fatalf("second Pool.Close() error = %v", err)
	}
	if got := closes.Load(); got != 1 {
		t.Fatalf("client close calls = %d, want 1", got)
	}
}

func TestPoolCloseHonorsContextWhileEntryIsLeased(t *testing.T) {
	closed := make(chan struct{})
	entry := &poolEntry{
		client: &Client{shutdown: func() error {
			close(closed)
			return nil
		}},
		gate: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	entry.gate <- struct{}{}
	p := &Pool{entries: map[poolKey]*poolEntry{{}: entry}}
	borrowed, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = borrowed.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := p.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Pool.Close() error = %v, want context deadline", err)
	}
	select {
	case <-closed:
		t.Fatal("client closed while leased")
	default:
	}
	if err := borrowed.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("timed-out shutdown did not release the returned client")
	}
}

func TestPoolCloseRetryWaitsForOriginalCleanup(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	want := errors.New("close transport")
	entry := &poolEntry{
		client: &Client{shutdown: func() error {
			close(started)
			<-release
			return want
		}},
		gate: make(chan struct{}, 1),
	}
	entry.gate <- struct{}{}
	p := &Pool{entries: map[poolKey]*poolEntry{{}: entry}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- p.Close(ctx) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("cleanup did not start")
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first Close() = %v, want cancellation", err)
	}
	if err := p.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close() while cleanup is running = %v, want cancellation", err)
	}
	unblock()
	retry, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := p.Close(retry); !errors.Is(err, want) {
		t.Fatalf("Close() after cleanup = %v, want %v", err, want)
	}
}

func TestPoolCloseKeepsModemLockUntilTimedOutCloseFinishes(t *testing.T) {
	key := "test:timed-out-pool-close"
	closeStarted := make(chan struct{})
	releaseClose := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseClose) }) }
	t.Cleanup(release)
	entry := &poolEntry{
		client: &Client{shutdown: func() error {
			close(closeStarted)
			<-releaseClose
			return nil
		}},
		gate:    make(chan struct{}, 1),
		lockKey: key,
	}
	entry.gate <- struct{}{}
	p := &Pool{entries: map[poolKey]*poolEntry{{}: entry}}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := p.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Pool.Close() error = %v, want context deadline", err)
	}
	select {
	case <-closeStarted:
	case <-time.After(time.Second):
		t.Fatal("client close did not start")
	}
	lockCtx, cancelLock := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancelLock()
	if err := operationLocks.LockContext(lockCtx, key); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("LockContext() error = %v, want lock held until close finishes", err)
	}

	release()
	assertLockReleased(t, key)
}

func TestPoolRoutesDefaultSEOnlyToActiveSlot(t *testing.T) {
	m := &modem.Modem{
		EquipmentIdentifier: "test-modem",
		PrimarySIMSlot:      2,
		SIMSlots:            []uint32{1, 2},
	}
	wantClient := &Client{clientView: clientView{client: &euicclpa.Client{}}}
	key := currentPoolSlot(m, 2).elementKey(SEIDDefault)
	entry := &poolEntry{key: key, client: wantClient, gate: make(chan struct{}, 1), done: make(chan struct{})}
	entry.gate <- struct{}{}
	p := &Pool{
		entries:  map[poolKey]*poolEntry{key: entry},
		creating: make(map[poolKey]chan struct{}),
		failures: map[poolKey]error{
			currentPoolSlot(m, 1).elementKey(SEIDDefault): ErrNoSupportedAID,
		},
		discovering: make(map[poolSlot]chan struct{}),
		secureElems: map[poolSlot][]SE{
			currentPoolSlot(m, 1): {defaultSE},
			currentPoolSlot(m, 2): {defaultSE},
		},
	}

	ses, err := p.SecureElements(t.Context(), m)
	if err != nil {
		t.Fatalf("SecureElements() error = %v", err)
	}
	if len(ses) != 1 || ses[0].ID != SEIDDefault {
		t.Fatalf("SecureElements() = %#v, want one default SE", ses)
	}

	client, err := p.Acquire(t.Context(), m, SEIDDefault)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if client.owner != wantClient {
		t.Fatal("Acquire() did not lease the active slot 2 client")
	}
	if err := client.Close(); err != nil {
		t.Fatalf("release client: %v", err)
	}
}

func TestExposeTargetsDisambiguatesDuplicateSEIDs(t *testing.T) {
	targets := exposeTargets([]poolTarget{
		{se: defaultSE, poolSlot: poolSlot{slot: 1}},
		{se: defaultSE, poolSlot: poolSlot{slot: 2}},
	})

	if got := targets[0].se.ID; got != SEIDDefault {
		t.Fatalf("first SE ID = %q, want %q", got, SEIDDefault)
	}
	if got := targets[1].se.ID; got != "default-slot2" {
		t.Fatalf("second SE ID = %q, want %q", got, "default-slot2")
	}
	if targets[0].se.Label == targets[1].se.Label {
		t.Fatalf("duplicate labels were not disambiguated: %q", targets[0].se.Label)
	}
}

func TestPoolSlotsUsesOnlyActiveSlot(t *testing.T) {
	m := &modem.Modem{
		PrimarySIMSlot: 2,
		SIMSlots:       []uint32{1, 2},
	}

	got := poolSlots(m)
	want := []uint8{2}
	if !slices.Equal(got, want) {
		t.Fatalf("poolSlots() = %v, want %v", got, want)
	}
}

func TestWarmableEUICCState(t *testing.T) {
	tests := []struct {
		name        string
		snapshot    modem.ModemSnapshot
		wantReady   bool
		wantSettled bool
	}{
		{name: "classification pending", snapshot: modem.ModemSnapshot{Status: wwanmodem.Status{SIM: wwanmodem.SIMStateReady}, SIM: &modem.SIM{Identifier: "8901"}}},
		{name: "eUICC initializing", snapshot: modem.ModemSnapshot{SIM: &modem.SIM{Identifier: "8901", ATR: []byte{0x3B, 0x80, 0x81, 0x2F, 0x82, 0xAC}}}},
		{name: "eUICC ready", snapshot: modem.ModemSnapshot{Status: wwanmodem.Status{SIM: wwanmodem.SIMStateReady}, SIM: &modem.SIM{Identifier: "8901", ATR: []byte{0x3B, 0x80, 0x81, 0x2F, 0x82, 0xAC}}}, wantReady: true, wantSettled: true},
		{name: "physical SIM", snapshot: modem.ModemSnapshot{Status: wwanmodem.Status{SIM: wwanmodem.SIMStateReady}, SIM: &modem.SIM{Identifier: "8901", ATR: []byte{0x3B, 0x00}}}, wantSettled: true},
		{name: "SIM absent", snapshot: modem.ModemSnapshot{Status: wwanmodem.Status{SIM: wwanmodem.SIMStateAbsent}}, wantSettled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotReady, gotSettled := warmableEUICCState(tt.snapshot)
			if gotReady != tt.wantReady || gotSettled != tt.wantSettled {
				t.Fatalf("warmableEUICCState() = %t, %t, want %t, %t", gotReady, gotSettled, tt.wantReady, tt.wantSettled)
			}
		})
	}
}

func TestInvalidateSIMSlotClosesOnlyAffectedEntries(t *testing.T) {
	m := &modem.Modem{EquipmentIdentifier: "test-modem"}
	var slot1Closes atomic.Int32
	var slot2Closes atomic.Int32
	newEntry := func(closes *atomic.Int32) *poolEntry {
		entry := &poolEntry{
			client: &Client{shutdown: func() error {
				closes.Add(1)
				return nil
			}},
			gate: make(chan struct{}, 1),
			done: make(chan struct{}),
		}
		entry.gate <- struct{}{}
		return entry
	}
	key1 := currentPoolSlot(m, 1).elementKey(SEIDDefault)
	key2 := currentPoolSlot(m, 2).elementKey(SEIDDefault)
	p := &Pool{
		entries: map[poolKey]*poolEntry{
			key1: newEntry(&slot1Closes),
			key2: newEntry(&slot2Closes),
		},
		failures: map[poolKey]error{
			key1: ErrNoSupportedAID,
			key2: ErrNoSupportedAID,
		},
		secureElems: map[poolSlot][]SE{
			currentPoolSlot(m, 1): {defaultSE},
			currentPoolSlot(m, 2): {defaultSE},
		},
	}

	p.mu.Lock()
	slot1, finish1 := p.beginOperationLocked(t.Context(), currentPoolSlot(m, 1))
	slot2, finish2 := p.beginOperationLocked(t.Context(), currentPoolSlot(m, 2))
	p.mu.Unlock()
	defer finish1()
	defer finish2()

	if err := p.invalidateSIMSlot(t.Context(), m, 1); err != nil {
		t.Fatalf("invalidateSIMSlot() error = %v", err)
	}
	if !errors.Is(context.Cause(slot1), errSIMSlotChanged) || slot2.Err() != nil {
		t.Fatalf("slot 1 cause = %v, slot 2 cause = %v", context.Cause(slot1), context.Cause(slot2))
	}
	if got := slot1Closes.Load(); got != 1 {
		t.Fatalf("slot 1 close calls = %d, want 1", got)
	}
	if got := slot2Closes.Load(); got != 0 {
		t.Fatalf("slot 2 close calls = %d, want 0", got)
	}
	if p.entries[key1] != nil || p.entries[key2] == nil {
		t.Fatalf("entries after invalidation = %#v, want only slot 2", p.entries)
	}
	if _, ok := p.secureElems[currentPoolSlot(m, 1)]; ok {
		t.Fatal("slot 1 secure element cache was not cleared")
	}
	if _, ok := p.secureElems[currentPoolSlot(m, 2)]; !ok {
		t.Fatal("slot 2 secure element cache was cleared")
	}
	if _, ok := p.failures[key1]; ok {
		t.Fatal("slot 1 failure cache was not cleared")
	}
	if _, ok := p.failures[key2]; !ok {
		t.Fatal("slot 2 failure cache was cleared")
	}
}

func TestSIMChangeDiscardsIdleClientWhileReplacementUsesSlot(t *testing.T) {
	m := &modem.Modem{PrimarySIMSlot: 1}
	p := newInventoryPool()
	p.addInventoryCard(m, 1, SEIDDefault, &inventoryCard{})
	entry := p.entries[currentPoolSlot(m, 1).elementKey(SEIDDefault)]
	entry.lockKey = t.Name()

	// Another channel can own the same modem and slot after detachment.
	operationLocks.Lock(entry.lockKey)
	defer operationLocks.Unlock(entry.lockKey)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := p.invalidateSIMSlot(ctx, m, 1); err != nil {
		t.Fatalf("discarding old client blocked on the replacement lock: %v", err)
	}
}
