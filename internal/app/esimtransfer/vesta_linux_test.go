package esimtransfer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/wwan-go/modem"
	"golang.org/x/sys/unix"

	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

// The reader may appear after discovery and disappear before the next
// transfer step. A stale socket must never redirect that step to the modem.
func TestTransferRechecksVestaOwnership(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VESTA_SOCKET_DIR", dir)
	const device = "/dev/null"
	m := &mmodem.Modem{PrimaryPort: device, Ports: []mmodem.ModemPort{{Device: device, PortType: modem.PortQMI}}}
	ctx := t.Context()
	card := ilpa.CardIdentity{Reader: mmodem.CardReader{Slot: 1}, EID: "89898989898989898989898989898989"}
	if err := checkTransferReader(ctx, m, card.Reader); err != nil {
		t.Fatal(err)
	}

	var st unix.Stat_t
	if err := unix.Stat(device, &st); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%016x-1-a.sock", st.Rdev))
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	unexpected := func(context.Context, *mmodem.Modem, string, sgp22.ICCID) error {
		t.Fatal("unexpected transfer mutation")
		return nil
	}
	runner := &transferRunner{enableProfile: unexpected, deleteProfile: unexpected}
	if err := runner.enableModemProfile(ctx, m, "default", nil, card); !errors.Is(err, mmodem.ErrReaderNotReady) {
		t.Fatalf("enable: %v", err)
	}
	if err := runner.deleteModemProfile(ctx, m, "default", nil, card); !errors.Is(err, mmodem.ErrReaderNotReady) {
		t.Fatalf("delete: %v", err)
	}
	if _, _, err := openModemSource(ctx, m, card.Reader); !errors.Is(err, mmodem.ErrReaderNotReady) {
		t.Fatalf("open: %v", err)
	}
}
