package modem

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	wwanmodem "github.com/damonto/wwan-go/modem"
)

func TestInventoryRetainsStableSIMDuringReplacement(t *testing.T) {
	current := simRefreshTestModem("/sys/first", 1, true)
	current.SIM.ATR = []byte{1, 2}
	current.Model = "original model"
	other := simRefreshTestModem("/sys/other", 1, true)
	other.EquipmentIdentifier = "other-imei"
	replacement := simRefreshTestModem(current.Path(), 2, true)
	replacement.SIM.Identifier = "replacement"
	replacement.Model = "replacement model"
	r := &Registry{started: true, modems: map[string]*Modem{current.Path(): current, other.Path(): other}}
	defer r.Close()

	check := func(want *Modem, iccid string, switching bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		one, err := r.InventoryByID(ctx, " "+want.EquipmentIdentifier+" ")
		if err != nil || one.Switching != switching || one.Modem != want || one.Snapshot.SIMIdentity.ICCID != iccid {
			t.Fatalf("InventoryByID() = %+v, %v", one, err)
		}
		models, err := r.Models(ctx)
		if err != nil || len(models) != 2 || models[want.EquipmentIdentifier] != want.Model {
			t.Fatalf("Models() = %v, %v", models, err)
		}
		entries, err := r.Inventory(ctx)
		if err != nil || len(entries) != 2 {
			t.Fatalf("Inventory() = %+v, %v", entries, err)
		}
		var found, unrelated bool
		for _, entry := range entries {
			if entry.Modem == other {
				unrelated = !entry.Switching && entry.Snapshot.SIMIdentity == other.SIMIdentity()
				continue
			}
			s := entry.Snapshot
			found = entry.Modem == want && entry.Switching == switching &&
				s.SIMIdentity.ICCID == iccid && s.SIM.Identifier == iccid
			if switching {
				if s.SIM.ATR[0] != 1 || s.SIMSlots[0] != 1 || s.Slots[0].Identifier != iccid {
					t.Fatal("a caller modified the stable snapshot")
				}
				s.SIM.ATR[0] = 2
				s.SIMSlots[0] = 2
				s.Slots[0].Identifier = "mutated"
			}
		}
		if !found || !unrelated {
			t.Fatalf("unexpected inventory during switching=%v: %+v", switching, entries)
		}
	}

	original := current.SIMIdentity().ICCID
	check(current, original, false)
	err := r.WithSIMChange(t.Context(), current, func(ctx context.Context, m *Modem) error {
		m.applyActiveSIMIdentity(2, "intermediate")
		check(current, original, true)
		r.removeModem(m.Path(), m)
		check(current, original, true)
		r.installReplacement(ctx, replacement.Path(), replacement, replacement.Generation(), "", nil)
		check(current, original, true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check(replacement, "replacement", false)
	if _, err := r.InventoryByID(t.Context(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing device lookup = %v", err)
	}
}

func TestSIMChangeWaitsForReplacementWithoutBlockingLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := qmiRegistryDevice("/dev/fake-control", "/sys/fake-modem")
		current := simRefreshTestModem(physicalDeviceKey(device), 1, true)
		current.deviceInfo = device
		replacement := simRefreshTestModem(current.Path(), 2, true)
		replacement.deviceInfo = device
		other := simRefreshTestModem("/sys/other-modem", 1, true)
		other.EquipmentIdentifier = "other-imei"
		r := &Registry{
			started: true, done: make(chan struct{}),
			modems: map[string]*Modem{current.Path(): current, other.Path(): other},
			open:   func(context.Context, wwanmodem.Device, uint64) (*Modem, error) { return replacement, nil },
		}
		defer r.Close()
		var removed, added bool
		r.subs = []subscription{{fn: func(event ModemEvent) error {
			// Internal subscribers must be able to inspect membership and retire
			// clients while public lookups are waiting for the SIM operation.
			present, err := r.Modems(t.Context())
			if err != nil {
				return err
			}
			switch event.Type {
			case ModemEventRemoved:
				removed = true
				if present[current.Path()] != nil {
					t.Error("retired modem remains in lifecycle inventory")
				}
			case ModemEventAdded:
				added = true
			}
			return nil
		}}}
		started, resume := make(chan struct{}), make(chan struct{})
		operation := make(chan error, 1)
		go func() {
			operation <- r.WithSIMChange(t.Context(), current, func(context.Context, *Modem) error {
				r.removeModem(current.Path(), current)
				close(started)
				<-resume
				r.applyDeviceEvent(t.Context(), wwanmodem.DeviceEvent{Type: wwanmodem.DevicePresent, Device: device})
				return nil
			})
		}()
		<-started
		found, listed, nextChange := make(chan *Modem, 1), make(chan map[string]*Modem, 1), make(chan *Modem, 1)
		go func() {
			modem, err := r.Find(t.Context(), current.EquipmentIdentifier)
			if err != nil {
				t.Error(err)
			}
			found <- modem
		}()
		go func() {
			modems, err := r.ReadyModems(t.Context())
			if err != nil {
				t.Error(err)
			}
			listed <- modems
		}()
		go func() {
			if err := r.WithSIMChange(t.Context(), current, func(_ context.Context, active *Modem) error {
				nextChange <- active
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		if len(found) != 0 || len(listed) != 0 || len(nextChange) != 0 {
			t.Fatal("request escaped the pending SIM change")
		}
		if modem, err := r.Find(t.Context(), other.EquipmentIdentifier); err != nil || modem != other {
			t.Fatalf("unrelated modem lookup = %v, %v", modem, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := r.Find(ctx, current.EquipmentIdentifier); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled lookup = %v", err)
		}
		if _, err := r.ReadyModems(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled inventory = %v", err)
		}
		if _, err := r.Inventory(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled display inventory = %v", err)
		}
		if _, err := r.InventoryByID(ctx, current.EquipmentIdentifier); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled detail lookup = %v", err)
		}
		if _, err := r.Models(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled identity lookup = %v", err)
		}
		close(resume)
		if err := <-operation; err != nil {
			t.Fatal(err)
		}
		if modem := <-found; modem != replacement {
			t.Fatalf("lookup returned generation %v", modem)
		}
		if modems := <-listed; len(modems) != 2 || modems[current.Path()] != replacement {
			t.Fatalf("inventory = %v, want both devices and the replacement", modems)
		}
		if modem := <-nextChange; modem != replacement {
			t.Fatal("queued SIM change received the retired modem")
		}
		synctest.Wait()
		if !removed || !added {
			t.Fatal("internal lifecycle events were suppressed")
		}
	})
}

func TestSIMChangeStopsOnRemovalShutdownAndTimeout(t *testing.T) {
	for _, reason := range []string{"removed", "shutdown", "timeout"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				device := qmiRegistryDevice("/dev/fake-control", "/sys/fake-modem")
				current := simRefreshTestModem(physicalDeviceKey(device), 1, true)
				current.deviceInfo = device
				r := &Registry{started: true, done: make(chan struct{}), modems: map[string]*Modem{current.Path(): current}}
				defer r.Close()
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				started := make(chan struct{})
				operation, lookup := make(chan error, 1), make(chan error, 1)
				go func() {
					operation <- r.WithSIMChange(ctx, current, func(ctx context.Context, _ *Modem) error {
						close(started)
						<-ctx.Done()
						return ctx.Err()
					})
				}()
				<-started
				go func() {
					_, err := r.Find(t.Context(), current.EquipmentIdentifier)
					lookup <- err
				}()
				synctest.Wait()
				var wantOperation, wantLookup error
				switch reason {
				case "removed":
					r.applyDeviceEvent(t.Context(), wwanmodem.DeviceEvent{Type: wwanmodem.DeviceRemoved, Device: device})
					wantOperation, wantLookup = ErrNotFound, ErrNotFound
				case "shutdown":
					if err := r.Close(); err != nil {
						t.Fatal(err)
					}
					wantOperation, wantLookup = errRegistryClosed, errRegistryClosed
				case "timeout":
					time.Sleep(time.Minute)
					wantOperation = context.DeadlineExceeded
				}
				if err := <-operation; !errors.Is(err, wantOperation) {
					t.Fatalf("operation = %v, want %v", err, wantOperation)
				}
				if err := <-lookup; !errors.Is(err, wantLookup) {
					t.Fatalf("lookup = %v, want %v", err, wantLookup)
				}
				entries, err := r.Inventory(t.Context())
				switch reason {
				case "removed":
					if err != nil || len(entries) != 0 {
						t.Fatalf("removed modem still visible: %+v, %v", entries, err)
					}
				case "shutdown":
					if !errors.Is(err, errRegistryClosed) {
						t.Fatalf("shutdown inventory error = %v", err)
					}
				case "timeout":
					if err != nil || len(entries) != 1 || entries[0].Switching {
						t.Fatalf("timed-out change still pending: %+v, %v", entries, err)
					}
				}
			})
		})
	}
}

func TestSIMRefreshRecoveryWaitsForNewGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		device := qmiRegistryDevice("/dev/fake-control", "/sys/fake-modem")
		current := simRefreshTestModem(physicalDeviceKey(device), 1, true)
		current.deviceInfo = device
		replacement := simRefreshTestModem(current.Path(), 2, true)
		replacement.deviceInfo = device
		opening, resume := make(chan struct{}), make(chan struct{})
		r := &Registry{
			started: true, done: make(chan struct{}), modems: map[string]*Modem{current.Path(): current},
			discover: func(context.Context) ([]wwanmodem.Device, error) { return []wwanmodem.Device{device}, nil },
			open: func(context.Context, wwanmodem.Device, uint64) (*Modem, error) {
				close(opening)
				<-resume
				return replacement, nil
			},
		}
		defer r.Close()
		recovered := make(chan struct{})
		go func() {
			r.handleModemFailure(t.Context(), modemFailure{modem: current, err: errSIMRefreshReload})
			close(recovered)
		}()
		<-opening
		found := make(chan *Modem, 1)
		go func() {
			modem, err := r.Find(t.Context(), current.EquipmentIdentifier)
			if err != nil {
				t.Error(err)
			}
			found <- modem
		}()
		synctest.Wait()
		if len(found) != 0 {
			t.Fatal("lookup returned during modem recovery")
		}
		close(resume)
		<-recovered
		if modem := <-found; modem != replacement {
			t.Fatal("lookup did not return the recovered modem")
		}
	})
}

func TestSIMChangePreservesOperationErrorOnCancellation(t *testing.T) {
	current := simRefreshTestModem("/sys/fake-modem", 1, true)
	r := &Registry{started: true, modems: map[string]*Modem{current.Path(): current}}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	operationErr := errors.New("enable command lost its response")
	err := r.WithSIMChange(ctx, current, func(context.Context, *Modem) error {
		cancel()
		return operationErr
	})
	if !errors.Is(err, operationErr) || !errors.Is(err, context.Canceled) {
		t.Fatalf("SIM change error = %v, want operation error and cancellation", err)
	}
}
