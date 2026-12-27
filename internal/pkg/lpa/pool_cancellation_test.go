package lpa

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"testing/synctest"

	"github.com/damonto/euicc-go/driver"
	euicclpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

func TestRetireCancelsBlockedSIMReservations(t *testing.T) {
	for _, stage := range []string{"discovery", "creation", "lease"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				old := &modem.Modem{PrimarySIMSlot: 1}
				release, err := old.ReserveSIMSlot(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				p := newInventoryPool()
				switch stage {
				case "creation":
					p.creating = make(map[poolKey]chan struct{})
					p.store = settings.NewMemoryStore(settings.Default())
					p.secureElems[poolSEKey{modem: old, slot: 1}] = []SE{defaultSE}
				case "lease":
					p.addInventoryCard(old, 1, SEIDDefault, &inventoryCard{})
				}
				done := make(chan error, 1)
				go func() {
					lease, err := p.Acquire(t.Context(), old, SEIDDefault)
					if lease != nil {
						_ = lease.Close()
					}
					done <- err
				}()
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("acquisition finished before retirement: %v", err)
				default:
				}
				p.retire(t.Context(), old)
				synctest.Wait()
				select {
				case err := <-done:
					if !errors.Is(err, ErrModemRetired) {
						t.Fatalf("Acquire() error = %v, want retirement", err)
					}
				default:
					t.Fatal("acquisition still waits for the retired SIM slot")
				}
				if len(p.operations) != 0 {
					t.Fatal("retained a canceled operation")
				}
			})
		})
	}
}

func TestSIMChangeCancelsQueuedAcquisitions(t *testing.T) {
	for _, stage := range []string{"discovery", "creation"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := &modem.Modem{PrimarySIMSlot: 1}
				release, err := m.ReserveSIMSlot(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				p := newInventoryPool()
				p.creating = make(map[poolKey]chan struct{})
				p.store = settings.NewMemoryStore(settings.Default())
				if stage == "creation" {
					p.secureElems[poolSEKey{modem: m, slot: 1}] = []SE{defaultSE}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 2)
				for range 2 {
					go func() {
						_, err := p.SecureElements(ctx, m)
						done <- err
					}()
				}
				synctest.Wait()
				if err := p.invalidateSIMSlots(t.Context(), m, 1); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				for range 2 {
					select {
					case err := <-done:
						if !errors.Is(err, errSIMSlotChanged) {
							t.Fatalf("SecureElements() error = %v, want SIM change", err)
						}
					default:
						t.Fatal("queued acquisition retried on the replacement SIM")
					}
				}
			})
		})
	}
}

func TestDiscoveredTargetCannotLeaseReplacementSIM(t *testing.T) {
	m := &modem.Modem{PrimarySIMSlot: 1}
	p := newInventoryPool()
	p.addInventoryCard(m, 1, SEIDDefault, &inventoryCard{})
	targets, err := p.targets(t.Context(), m)
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %v, err = %v", targets, err)
	}
	if err := p.invalidateSIMSlots(t.Context(), m, 1); err != nil {
		t.Fatal(err)
	}
	p.addInventoryCard(m, 1, SEIDDefault, &inventoryCard{})
	if _, err := lease(t.Context(), targets[0].entry); !errors.Is(err, errSIMSlotChanged) {
		t.Fatalf("old target lease error = %v, want SIM change", err)
	}
	if err := acquireInventoryLease(t, p, m, SEIDDefault).Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRetireDiscardsIdleLogicalChannel(t *testing.T) {
	device := &modem.Modem{PrimarySIMSlot: 1}
	card := new(recordingAPDUChannel)
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p := newInventoryPool()
	key := poolKey{modem: device, slot: 1, seID: SEIDDefault}
	entry := newPoolEntry(p, key, client, "")
	p.entries[key] = entry
	if err := newPoolLease(t.Context(), entry, nil).Close(); err != nil {
		t.Fatal(err)
	}
	p.retire(t.Context(), device)
	if card.disconnects != 1 || card.closeLogicalChannels != 0 {
		t.Fatalf("disconnects = %d, logical closes = %d", card.disconnects, card.closeLogicalChannels)
	}
}

func TestSIMChangeAfterRequestCancellationStopsCleanup(t *testing.T) {
	p := newInventoryPool()
	m := &modem.Modem{PrimarySIMSlot: 1}
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.mu.Lock()
	ctx, finish := p.beginOperationLocked(request, poolSEKey{modem: m, slot: 1})
	p.mu.Unlock()
	defer finish()
	card := new(recordingAPDUChannel)
	channel := &contextSmartCardChannel{operation: newOperationContext(ctx), SmartCardChannel: card}
	cancel()
	cleanup := modem.SIMCleanupContext(ctx)
	if cleanup.Err() != nil {
		t.Fatal("caller cancellation prevented cleanup")
	}
	if err := p.invalidateSIMSlots(t.Context(), m, 1); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(context.Cause(cleanup), modem.ErrSIMActivationChanged) {
		t.Fatal("cleanup survived SIM change")
	}
	if err := channel.CloseLogicalChannel(1); err != nil {
		t.Fatal(err)
	}
	if card.disconnects != 1 || card.closeLogicalChannels != 0 {
		t.Fatalf("disconnects = %d, logical closes = %d", card.disconnects, card.closeLogicalChannels)
	}
}

type failedSessionCard struct {
	recordingAPDUChannel
	onClose func()
}

func (*failedSessionCard) Reusable() bool { return false }

func (c *failedSessionCard) CloseLogicalChannelContext(ctx context.Context, channel byte) error {
	c.onClose()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return c.recordingAPDUChannel.CloseLogicalChannelContext(ctx, channel)
}

func TestFailedLeaseCleanupStopsOnSIMChange(t *testing.T) {
	p := newInventoryPool()
	m := &modem.Modem{PrimarySIMSlot: 1}
	card := &failedSessionCard{onClose: func() {
		// The failed entry has left the pool, but the driver is still closing it.
		if err := p.invalidateSIMSlots(t.Context(), m, 1); err != nil {
			t.Fatal(err)
		}
	}}
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	key := poolKey{modem: m, slot: 1, seID: SEIDDefault}
	entry := newPoolEntry(p, key, client, "")
	p.entries[key] = entry
	entry.gate <- struct{}{}
	borrowed, err := lease(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	err = borrowed.Close()
	if !errors.Is(err, modem.ErrSIMActivationChanged) || card.closeLogicalChannels != 0 || card.disconnects != 1 {
		t.Fatalf("close error = %v, logical closes = %d, disconnects = %d", err, card.closeLogicalChannels, card.disconnects)
	}
}

type blockingCard struct {
	recordingAPDUChannel
	started chan struct{}
}

func (c *blockingCard) TransmitContext(ctx context.Context, _ []byte) ([]byte, error) {
	close(c.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPoolCancelsAPDUBeforeWaitingForLease(t *testing.T) {
	for _, reason := range []error{ErrModemRetired, errSIMSlotChanged, errPoolClosed} {
		t.Run(reason.Error(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				device := &modem.Modem{PrimarySIMSlot: 1}
				card := &blockingCard{started: make(chan struct{})}
				client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
					return card, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				p := newInventoryPool()
				key := poolKey{modem: device, slot: 1, seID: SEIDDefault}
				entry := newPoolEntry(p, key, client, "")
				entry.gate <- struct{}{}
				p.entries[key] = entry
				p.secureElems[poolSEKey{modem: device, slot: 1}] = []SE{defaultSE}
				borrowed := acquireInventoryLease(t, p, device, SEIDDefault)
				done := make(chan error, 1)
				go func() {
					_, err := borrowed.owner.channel.Transmit([]byte{0})
					done <- errors.Join(err, borrowed.Close())
				}()
				<-card.started
				switch reason {
				case ErrModemRetired:
					p.retire(t.Context(), device)
				case errSIMSlotChanged:
					err = p.invalidateSIMSlots(t.Context(), device, 1)
				case errPoolClosed:
					err = p.Close(t.Context())
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := <-done; !errors.Is(err, reason) {
					t.Fatalf("APDU error = %v, want %v", err, reason)
				}
				if card.disconnects != 1 || reason != errPoolClosed && card.closeLogicalChannels != 0 {
					t.Fatalf("disconnects = %d, logical closes = %d", card.disconnects, card.closeLogicalChannels)
				}
				if t.Context().Err() != nil || len(p.operations) != 0 {
					t.Fatal("cancellation affected the caller or leaked an operation")
				}
			})
		})
	}
}

func TestRetireCancelsExplicitDownloadContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newInventoryPool()
		m := &modem.Modem{PrimarySIMSlot: 1}
		p.addInventoryCard(m, 1, SEIDDefault, &inventoryCard{})
		entry := p.entries[poolKey{modem: m, slot: 1, seID: SEIDDefault}]
		entry.client.operation = newOperationContext(t.Context())
		client := acquireInventoryLease(t, p, m, SEIDDefault)
		started, proceed := make(chan struct{}), make(chan struct{})
		ac := &euicclpa.ActivationCode{SMDP: &url.URL{Scheme: "https", Host: "example.invalid"}}
		opts := &euicclpa.DownloadOptions{
			OnProgress: func(euicclpa.DownloadStage) {
				close(started)
				<-proceed
			},
		}
		result := make(chan error, 1)
		go func() {
			_, err := client.DownloadProfile(t.Context(), ac, opts)
			result <- errors.Join(err, client.Close())
		}()
		<-started
		go p.retire(t.Context(), m)
		synctest.Wait()
		close(proceed)
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("DownloadProfile() error = %v, want cancellation", err)
		}
	})
}

func TestShutdownClosesIdleChannel(t *testing.T) {
	card := new(recordingAPDUChannel)
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p := newInventoryPool()
	m := &modem.Modem{PrimarySIMSlot: 1}
	key := poolKey{modem: m, slot: 1, seID: SEIDDefault}
	entry := newPoolEntry(p, key, client, "")
	p.entries[key] = entry
	entry.gate <- struct{}{}
	if err := p.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if card.disconnects != 1 || card.closeLogicalChannels != 1 {
		t.Fatalf("shutdown idle channel: disconnects = %d, logical closes = %d", card.disconnects, card.closeLogicalChannels)
	}
}

func TestCanceledLeaseReturnsAvailableGate(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 32 {
		entry := &poolEntry{done: make(chan struct{}), gate: make(chan struct{}, 1)}
		entry.gate <- struct{}{}
		lease, err := reserveLease(ctx, entry)
		if lease != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled reservation returned lease %v with error %v", lease, err)
		}
		select {
		case <-entry.gate:
		default:
			t.Fatal("canceled lease retained the entry gate")
		}
	}
}
