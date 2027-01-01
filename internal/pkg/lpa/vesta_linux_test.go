package lpa

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/damonto/sigmo/internal/pkg/modem"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"golang.org/x/sys/unix"
)

func TestVestaTakesOverPooledCard(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VESTA_SOCKET_DIR", dir)
	const port = "/dev/null"
	m := &modem.Modem{
		PrimaryPort: port, PrimarySIMSlot: 1,
		Ports: []modem.ModemPort{{Device: port, PortType: wwanmodem.PortQMI}},
		SIM:   &modem.SIM{Identifier: "8901234567890123456"},
	}
	p := newInventoryPool()
	card := &inventoryCard{eid: 0x89}
	p.addInventoryCard(m, 1, SEIDDefault, card)
	readInventory(t, p, m)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	targets, err := p.targets(ctx, m)
	if err != nil || len(targets) != 1 || targets[0].entry == nil {
		t.Fatalf("physical discovery: %v, %v", targets, err)
	}
	target := targets[0]
	target.entry.lockKey = t.Name()
	identity := m.SIMIdentity()

	// Simulate a reader starting between discovery and acquisition. Even
	// before it accepts connections, the physical lease must be unusable.
	staleVestaSocket(t, dir, port)
	if l, err := p.acquireTarget(ctx, m, target); l != nil || !errors.Is(err, modem.ErrReaderNotReady) {
		t.Fatalf("leased previous card: %v, %v", l, err)
	}
	got, err := readTarget(ctx, p, m, target, identity, func(_ SE, cache *cardReadCache) (string, bool) {
		return *cache.eid, true
	}, func(*clientView, *cardReadCache) error {
		t.Fatal("read previous card")
		return nil
	})
	if got != "" || !errors.Is(err, modem.ErrReaderNotReady) {
		t.Fatalf("returned stale cache: %q, %v", got, err)
	}
	assertCardReads(t, card, cardReads{eid: 1, profiles: 1})
	release, err := m.ReserveSIMSlot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := operationLocks.LockContext(ctx, target.entry.lockKey); err != nil {
		t.Fatal(err)
	}
	operationLocks.Unlock(target.entry.lockKey)
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func staleVestaSocket(t *testing.T, dir, port string) {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Stat(port, &stat); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%016x-1-test.sock", stat.Rdev))
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
}
