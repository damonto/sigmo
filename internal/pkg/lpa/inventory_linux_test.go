package lpa

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/damonto/sigmo/internal/pkg/modem"
	wwan "github.com/damonto/wwan-go/modem"
)

type inventoryFinder struct{ current *modem.Modem }

func (f inventoryFinder) Find(context.Context, string) (*modem.Modem, error) { return f.current, nil }

func TestVestaInventoryDuringActivation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VESTA_SOCKET_DIR", dir)
	device := func(id string, slot uint32) *modem.Modem {
		return &modem.Modem{
			EquipmentIdentifier: id,
			PrimarySIMSlot:      slot,
			PrimaryPort:         "/dev/null",
			Ports:               []modem.ModemPort{{Device: "/dev/null", PortType: wwan.PortQMI}},
		}
	}
	m := device("one", 1)
	staleVestaSocket(t, dir, m.PrimaryPort)
	if _, err := m.CardReader(t.Context(), 1); !errors.Is(err, modem.ErrReaderNotReady) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name              string
		original, current *modem.Modem
		first, want       error
		calls             int
	}{
		{"reader busy", m, device("one", 1), modem.ErrReaderNotReady, nil, 2},
		{"changed during info read", m, device("one", 1), fmt.Errorf("read secure element default: %w", errSIMSlotChanged), nil, 2},
		{"retired generation", m, device("one", 1), ErrModemRetired, nil, 2},
		{"stale session", m, device("one", 1), modem.ErrSIMActivationChanged, nil, 2},
		{"ordinary modem", device("two", 1), m, errSIMSlotChanged, errSIMSlotChanged, 1},
		{"wrong slot", m, device("one", 2), errSIMSlotChanged, modem.ErrSIMActivationChanged, 1},
		{"wrong device", m, device("two", 1), modem.ErrReaderNotReady, modem.ErrSIMActivationChanged, 1},
		{"ambiguous", m, m, modem.ErrOperationUncertain, modem.ErrOperationUncertain, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				result, err := ReadInventory(t.Context(), tc.original, inventoryFinder{tc.current}, func(_ context.Context, current *modem.Modem) (*SecureElementInfo, error) {
					calls++
					if calls == 1 {
						return nil, tc.first
					}
					if current != tc.current {
						t.Fatal("stale modem")
					}
					return &SecureElementInfo{}, nil
				})
				if calls != tc.calls || !errors.Is(err, tc.want) || (result == nil) != (err != nil) {
					t.Fatalf("calls=%d result=%v err=%v", calls, result, err)
				}
			})
		})
	}
}

func TestVestaInventoryWaitIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &modem.Modem{EquipmentIdentifier: "one"}
		f := inventoryFinder{m}
		for _, block := range []bool{false, true} {
			start := time.Now()
			calls := 0
			_, err := ReadInventory(t.Context(), m, f, func(ctx context.Context, _ *modem.Modem) (*ProfileInventory, error) {
				calls++
				if block && calls > 1 {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return nil, modem.ErrReaderNotReady
			})
			if !errors.Is(err, modem.ErrReaderNotReady) || calls < 2 || calls > 7 || time.Since(start) != 6*time.Second {
				t.Fatalf("calls=%d err=%v duration=%v", calls, err, time.Since(start))
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		_, err := ReadInventory(ctx, m, f, func(context.Context, *modem.Modem) (*ProfileInventory, error) {
			cancel()
			return nil, modem.ErrReaderNotReady
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
