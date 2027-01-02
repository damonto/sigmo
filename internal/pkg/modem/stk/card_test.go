package stk

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	wwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
	usimcard "github.com/damonto/wwan-go/sim/card"
)

func TestOpenCardRejectsATOnlyModem(t *testing.T) {
	port := filepath.Join(t.TempDir(), "missing-at-port")
	modem := &mmodem.Modem{
		PrimaryPort: port,
		Ports: []mmodem.ModemPort{
			{PortType: wwanmodem.PortAT, Device: port},
		},
	}

	_, err := OpenCard(t.Context(), modem)
	if !errors.Is(err, wwan.ErrUnsupported) {
		t.Fatalf("OpenCard() error = %v, want %v", err, wwan.ErrUnsupported)
	}
}

type blockingReader struct {
	usimcard.Reader
	reads, closes int
	closeErr      error
}

func (r *blockingReader) ListApplications(ctx context.Context) ([]usimcard.Application, error) {
	r.reads++
	<-ctx.Done()
	return nil, ctx.Err()
}

func (r *blockingReader) Close() error {
	r.closes++
	return r.closeErr
}

func TestMenuDiscoveryYieldsToSIMReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := new(mmodem.Modem)
		reader := &blockingReader{closeErr: errors.New("release client")}
		done := make(chan error, 1)
		go func() {
			_, err := openCard(t.Context(), m, func() (usimcard.Reader, error) { return reader, nil })
			done <- err
		}()
		synctest.Wait()
		if reader.reads != 1 {
			t.Fatal("menu discovery did not start")
		}
		release, err := m.ReserveSIMSlot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if err := <-done; !errors.Is(err, context.Canceled) || !errors.Is(err, reader.closeErr) || reader.closes != 1 {
			t.Fatalf("interrupted discovery: err=%v, closes=%d", err, reader.closes)
		}

		// A retry while the slot is held must not even open the device.
		if _, err := OpenCard(t.Context(), m); !errors.Is(err, context.Canceled) {
			t.Fatalf("reserved slot: %v", err)
		}
	})
}
