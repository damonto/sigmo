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

func TestGenerationCloseCancelsLeaseBeforePoolEvent(t *testing.T) {
	m := &modem.Modem{PrimarySIMSlot: 1}
	p := newInventoryPool()
	card := new(recordingAPDUChannel)
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	key := currentPoolSlot(m, 1).elementKey(SEIDDefault)
	entry := newPoolEntry(p, key, client, "")
	entry.gate <- struct{}{}
	p.entries[key] = entry
	p.secureElems[currentPoolSlot(m, 1)] = []SE{defaultSE}
	borrowed := acquireInventoryLease(t, p, m, SEIDDefault)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := borrowed.EID(); !errors.Is(err, ErrModemRetired) {
		t.Fatalf("operation after retirement = %v", err)
	}
	if err := borrowed.CheckProvisioning(t.Context()); !errors.Is(err, ErrModemRetired) {
		t.Fatalf("provisioning check after retirement = %v", err)
	}
	if err := borrowed.CheckProfileCapacity(t.Context()); !errors.Is(err, ErrModemRetired) {
		t.Fatalf("capacity check after retirement = %v", err)
	}
	if err := borrowed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acquire(t.Context(), m, SEIDDefault); !errors.Is(err, ErrModemRetired) {
		t.Fatalf("late lease = %v", err)
	}
	p.handleModemEvent(t.Context(), modem.ModemEvent{Type: modem.ModemEventRemoved, Modem: m})
	if len(p.entries) != 0 || len(p.operations) != 0 || len(p.secureElems) != 0 || card.disconnects != 1 || card.closeLogicalChannels != 0 {
		t.Fatalf("stale pool state or invalid cleanup: entries=%d, operations=%d, targets=%d, disconnects=%d, logical closes=%d",
			len(p.entries), len(p.operations), len(p.secureElems), card.disconnects, card.closeLogicalChannels)
	}
}

func TestQueuedLeaseRejectsSameICCIDReactivationBeforeEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &modem.Modem{PrimarySIMSlot: 1, SIM: &modem.SIM{Identifier: "same"}}
		p := newInventoryPool()
		p.addInventoryCard(m, 1, SEIDDefault, &inventoryCard{})
		release, err := m.ReserveSIMSlot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() {
			lease, err := p.Acquire(t.Context(), m, SEIDDefault)
			if lease != nil {
				err = errors.Join(err, lease.Close())
			}
			result <- err
		}()
		synctest.Wait()
		m.InvalidateSIMActivation()
		release()
		if err := <-result; !errors.Is(err, errSIMSlotChanged) {
			t.Fatalf("queued lease error = %v", err)
		}
		if len(p.entries) != 0 || len(p.operations) != 0 {
			t.Fatal("old channel retained after reactivation")
		}
	})
}

func TestAcquireRejectsIdleChannelFromPreviousActivation(t *testing.T) {
	m := &modem.Modem{PrimarySIMSlot: 1, SIM: &modem.SIM{Identifier: "same"}}
	p := newInventoryPool()
	p.addInventoryCard(m, 1, SEIDDefault, &inventoryCard{})
	release, err := m.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m.InvalidateSIMActivation()
	release()

	borrowed, err := p.Acquire(t.Context(), m, SEIDDefault)
	if borrowed != nil || !errors.Is(err, errSIMSlotChanged) {
		t.Fatalf("acquire after reactivation = %v, %v", borrowed, err)
	}
	if len(p.entries) != 0 || len(p.operations) != 0 {
		t.Fatal("old channel retained after reactivation")
	}
}

func TestSecureElementsRejectsPreviousActivationBeforeEvent(t *testing.T) {
	m := &modem.Modem{PrimarySIMSlot: 1, SIM: &modem.SIM{Identifier: "same"}}
	p := newInventoryPool()
	p.addInventoryCard(m, 1, SEID1, &inventoryCard{})
	release, err := m.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m.InvalidateSIMActivation()
	release()

	targets, err := p.SecureElements(t.Context(), m)
	if len(targets) != 0 || !errors.Is(err, errSIMSlotChanged) {
		t.Fatalf("discovery after reactivation = %v, %v", targets, err)
	}
}

func TestDelayedSIMChangePreservesReplacementLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &modem.Modem{PrimarySIMSlot: 1, SIM: &modem.SIM{Identifier: "same"}}
		p := newInventoryPool()
		previous := currentPoolSlot(m, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p.warm(ctx, m)
		synctest.Wait()
		oldWarmup := p.warming[m]
		p.mu.Lock()
		oldOperation, finish := p.beginOperationLocked(t.Context(), previous)
		p.mu.Unlock()
		defer finish()
		release, err := m.ReserveSIMSlot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		m.InvalidateSIMActivation()
		release()
		p.addInventoryCard(m, 1, SEIDDefault, &inventoryCard{})
		key := currentPoolSlot(m, 1).elementKey(SEIDDefault)
		borrowed := acquireInventoryLease(t, p, m, SEIDDefault)

		p.warm(ctx, m)
		synctest.Wait()
		warmup := p.warming[m]
		if warmup == nil || warmup == oldWarmup {
			t.Fatal("expected a new warmup for the replacement activation")
		}
		done := make(chan struct{})
		go func() {
			p.handleModemEvent(ctx, modem.ModemEvent{
				Type: modem.ModemEventSIMChanged, Modem: m, PreviousSIM: previous.activation, CurrentSIM: key.activation,
			})
			close(done)
		}()
		synctest.Wait()
		if p.warming[m] != warmup {
			t.Error("delayed SIM change restarted the replacement warmup")
		}
		leaseErr := borrowed.ctx.Err()
		if err := borrowed.Close(); err != nil {
			t.Error(err)
		}
		cancel()
		<-done
		if !errors.Is(context.Cause(oldOperation), errSIMSlotChanged) || leaseErr != nil || p.entry(key) == nil {
			t.Errorf("previous operation = %v, replacement lease = %v, retained = %t", context.Cause(oldOperation), leaseErr, p.entry(key) != nil)
		}
		if err := p.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPooledChannelShutdownAfterCreationReturns(t *testing.T) {
	m := &modem.Modem{PrimarySIMSlot: 1}
	p := newInventoryPool()
	key := currentPoolSlot(m, 1).elementKey(SEIDDefault)
	p.mu.Lock()
	ctx, finish := p.beginOperationLocked(t.Context(), currentPoolSlot(m, 1))
	p.mu.Unlock()
	card := new(recordingAPDUChannel)
	client, err := NewWithChannelFactory(ctx, ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	entry := newPoolEntry(p, key, client, "")
	p.entries[key] = entry
	l, err := finishAcquisition(ctx, newPoolLease(ctx, entry, nil), nil, finish)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if card.disconnects != 1 || card.closeLogicalChannels != 1 {
		t.Fatalf("shutdown idle channel: disconnects=%d, logical closes=%d", card.disconnects, card.closeLogicalChannels)
	}
}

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
					p.secureElems[currentPoolSlot(old, 1)] = []SE{defaultSE}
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
					p.secureElems[currentPoolSlot(m, 1)] = []SE{defaultSE}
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
				if err := p.invalidateSIMSlot(t.Context(), m, 1); err != nil {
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
	if err := p.invalidateSIMSlot(t.Context(), m, 1); err != nil {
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
	key := currentPoolSlot(device, 1).elementKey(SEIDDefault)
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
	ctx, finish := p.beginOperationLocked(request, currentPoolSlot(m, 1))
	p.mu.Unlock()
	defer finish()
	card := new(recordingAPDUChannel)
	channel := &contextSmartCardChannel{cleanup: modem.SIMCleanupContext(ctx), SmartCardChannel: card}
	cancel()
	cleanup := modem.SIMCleanupContext(ctx)
	if cleanup.Err() != nil {
		t.Fatal("caller cancellation prevented cleanup")
	}
	if err := p.invalidateSIMSlot(t.Context(), m, 1); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(context.Cause(cleanup), modem.ErrSIMActivationChanged) {
		t.Fatal("cleanup survived SIM change")
	}
	if _, err := channel.Transmit(context.WithoutCancel(ctx), []byte{0}); !errors.Is(err, modem.ErrSIMActivationChanged) || card.transmitCtx != nil {
		t.Fatalf("detached cleanup reached the replacement card: %v", err)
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
		if err := p.invalidateSIMSlot(t.Context(), m, 1); err != nil {
			t.Fatal(err)
		}
	}}
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	key := currentPoolSlot(m, 1).elementKey(SEIDDefault)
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

func (c *blockingCard) Transmit(ctx context.Context, _ []byte) ([]byte, error) {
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
				key := currentPoolSlot(device, 1).elementKey(SEIDDefault)
				entry := newPoolEntry(p, key, client, "")
				entry.gate <- struct{}{}
				p.entries[key] = entry
				p.secureElems[currentPoolSlot(device, 1)] = []SE{defaultSE}
				borrowed := acquireInventoryLease(t, p, device, SEIDDefault)
				done := make(chan error, 1)
				go func() {
					_, err := borrowed.EID()
					done <- errors.Join(err, borrowed.Close())
				}()
				<-card.started
				switch reason {
				case ErrModemRetired:
					p.retire(t.Context(), device)
				case errSIMSlotChanged:
					err = p.invalidateSIMSlot(t.Context(), device, 1)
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
		if err := <-result; !errors.Is(err, context.Canceled) || !errors.Is(err, ErrModemRetired) {
			t.Fatalf("DownloadProfile() error = %v, want cancellation on modem retirement", err)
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
	key := currentPoolSlot(m, 1).elementKey(SEIDDefault)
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

func TestRetirementWhileShutdownWaitsForChannelLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		card := new(recordingAPDUChannel)
		client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
			return card, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		m := &modem.Modem{PrimarySIMSlot: 1}
		p := newInventoryPool()
		key := currentPoolSlot(m, 1).elementKey(SEIDDefault)
		entry := newPoolEntry(p, key, client, t.Name())
		p.entries[key] = entry
		entry.gate <- struct{}{}
		operationLocks.Lock(entry.lockKey)
		defer operationLocks.Unlock(entry.lockKey)
		done := make(chan error, 1)
		go func() { done <- p.Close(t.Context()) }()
		synctest.Wait()
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if card.disconnects != 1 || card.closeLogicalChannels != 0 {
			t.Fatalf("after retirement: disconnects=%d logical closes=%d", card.disconnects, card.closeLogicalChannels)
		}
	})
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
