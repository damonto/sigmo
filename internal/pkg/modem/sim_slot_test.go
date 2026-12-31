package modem

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
)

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
