package modem

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	devicewwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
)

func TestGenerationRetiresBeforeSubscribersRun(t *testing.T) {
	for _, event := range []ModemEventType{ModemEventRemoved, ModemEventChanged} {
		t.Run(event.String(), func(t *testing.T) {
			current := simRefreshTestModem("/sys/test", 1, true)
			replacement := simRefreshTestModem(current.Path(), 2, true)
			closed := false
			current.watchCancel = func() { closed = true }
			r := &Registry{started: true, modems: map[string]*Modem{current.Path(): current}}
			defer r.Close()
			operation, op := current.BeginSIMOperation(t.Context(), CardReader{Slot: 1, Managed: true})
			defer op.Finish()
			var published bool
			r.subs = []subscription{{fn: func(got ModemEvent) error {
				if got.Type != event {
					t.Fatalf("event = %v, want %v", got.Type, event)
				}
				published = true
				if !current.Retired() || !errors.Is(context.Cause(operation), ErrModemRetired) || closed {
					t.Fatalf("retired=%v, cause=%v, closed=%v", current.Retired(), context.Cause(operation), closed)
				}
				if _, err := current.ReserveSIMSlot(t.Context()); !errors.Is(err, ErrModemRetired) {
					t.Fatalf("late reservation error = %v", err)
				}
				return nil
			}}}
			if event == ModemEventRemoved {
				r.removeModem(current.Path(), current)
			} else {
				r.installReplacement(t.Context(), replacement.Path(), replacement, replacement.Generation(), current.Path(), current)
			}
			if !published || !closed || replacement.Retired() {
				t.Fatalf("published=%v, closed=%v, replacement retired=%v", published, closed, replacement.Retired())
			}
		})
	}
}

func TestSIMOperationLifetimes(t *testing.T) {
	m := simRefreshTestModem("/sys/test", 1, true)
	defer m.Close()
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	physical, local := CardReader{Slot: 1}, CardReader{Slot: 1, Managed: true}
	ctx, op := m.BeginSIMOperation(request, physical)
	managed, reader := m.BeginSIMOperation(t.Context(), local)
	cleanup := SIMCleanupContext(ctx)
	m.InvalidateSIMActivation()
	if ctx.Err() != nil {
		t.Fatal("the pre-command invalidation interrupted its own owner")
	}
	cancel()
	if cleanup.Err() != nil {
		t.Fatal("request cancellation prevented cleanup on the same activation")
	}
	m.applyActiveSIMIdentity(1, "different")
	if !errors.Is(context.Cause(cleanup), ErrSIMActivationChanged) || managed.Err() != nil {
		t.Fatalf("cleanup = %v, managed operation = %v", context.Cause(cleanup), context.Cause(managed))
	}
	op.Finish()
	m.publishSIMRefresh(devicewwan.SIMRefreshEvent{Stage: devicewwan.SIMRefreshStart, Mode: devicewwan.SIMRefreshReset})
	if !errors.Is(context.Cause(managed), ErrModemRetired) || !errors.Is(context.Cause(SIMCleanupContext(managed)), ErrSIMActivationChanged) {
		t.Fatalf("reset left the previous reader active: %v", context.Cause(managed))
	}
	reader.Finish()
	late, rejected := m.BeginSIMOperation(t.Context(), physical)
	defer rejected.Finish()
	if !errors.Is(context.Cause(late), ErrModemRetired) || len(m.simSlot.operations) != 0 {
		t.Fatalf("new request = %v, remaining operations = %d", context.Cause(late), len(m.simSlot.operations))
	}
}

func TestRetirementStopsSlotWaitersAndBackgroundReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := new(Modem)
		release, err := m.ReserveSIMSlot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		result := make(chan error, 1)
		go func() {
			_, err := m.ReserveSIMSlot(t.Context())
			result <- err
		}()
		synctest.Wait()
		m.retire()
		if err := <-result; !errors.Is(err, ErrModemRetired) {
			t.Fatalf("reservation error = %v", err)
		}

		other := new(Modem)
		go func() {
			result <- other.ReadSIMInBackground(t.Context(), func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			})
		}()
		synctest.Wait()
		other.retire()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("background read error = %v", err)
		}
	})
}

func TestPauseBackgroundSIMReadsOverlaps(t *testing.T) {
	m := new(Modem)
	ctx := t.Context()
	var resume func()
	err := m.ReadSIMInBackground(ctx, func(readCtx context.Context) error {
		resume = m.PauseBackgroundSIMReads()
		return readCtx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("active background read: %v", err)
	}
	second := m.PauseBackgroundSIMReads()
	resume()
	resume()
	read := func(context.Context) error { return nil }
	if err := m.ReadSIMInBackground(ctx, read); !errors.Is(err, context.Canceled) {
		t.Fatalf("second caller still waiting: %v", err)
	}
	second()
	if err := m.ReadSIMInBackground(ctx, read); err != nil {
		t.Fatalf("background read after both callers finished: %v", err)
	}
}

func TestBackgroundSIMReadYieldsAfterReadStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := new(Modem)
		interrupted := make(chan struct{})
		finish := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- m.ReadSIMInBackground(t.Context(), func(ctx context.Context) error {
				<-ctx.Done()
				close(interrupted)
				<-finish
				// Card initialization tolerates missing optional files.
				return nil
			})
		}()
		synctest.Wait()
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := m.ReserveSIMSlot(canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled reservation: %v", err)
		}
		synctest.Wait()
		select {
		case <-interrupted:
			t.Fatal("canceled waiter interrupted a read")
		default:
		}
		acquired := make(chan func(), 1)
		go func() {
			release, err := m.ReserveSIMSlot(t.Context())
			if err != nil {
				t.Errorf("reserve slot: %v", err)
			}
			acquired <- release
		}()
		synctest.Wait()
		select {
		case <-interrupted:
		default:
			t.Fatal("foreground reservation did not interrupt the read")
		}
		select {
		case <-acquired:
			t.Fatal("acquired the slot before the reader stopped")
		default:
		}
		close(finish)
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("interrupted read: %v", err)
		}
		release := <-acquired
		release()
		if err := m.ReadSIMInBackground(t.Context(), func(ctx context.Context) error { return ctx.Err() }); err != nil {
			t.Fatalf("reuse slot: %v", err)
		}
	})
}

func TestBackgroundSIMReadPreservesReportedCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	readErr := fmt.Errorf("read SIM: %w", context.Canceled)
	err := new(Modem).ReadSIMInBackground(ctx, func(context.Context) error {
		cancel()
		return readErr
	})
	if err != readErr {
		t.Fatalf("interrupted read = %v, want original error %v", err, readErr)
	}
}
