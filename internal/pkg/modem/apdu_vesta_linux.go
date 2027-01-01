package modem

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"golang.org/x/sys/unix"
)

// Remember ownership across modem re-enumeration and Vesta restarts. A lost
// socket must never silently reroute the next operation to a physical card.
// Restart Sigmo explicitly to release an assignment or accept another EID.
type vestaDevice struct {
	directory string
	device    string
}

var vestaOwners sync.Map // vestaDevice -> [16]byte EID (zero while starting)

func (m *Modem) vestaKey(port ModemPort) vestaDevice {
	dir := os.Getenv("VESTA_SOCKET_DIR")
	if dir == "" {
		dir = "/run/vesta"
	}
	// Match the registry's physical identity. Kernel control nodes can be
	// renumbered or reused by another modem across a reset.
	return vestaDevice{
		directory: filepath.Clean(dir),
		device:    cmp.Or(m.EquipmentIdentifier, m.Path(), port.Device),
	}
}

// ReaderAssigned reports a remembered assignment, even during a modem reset.
// It cannot authorize a channel. Only a live probe verifies ownership.
func (m *Modem) ReaderAssigned() bool {
	_, bound := vestaOwners.Load(m.vestaKey(m.primaryPort()))
	return bound
}

func (m *Modem) vestaChannel(ctx context.Context, port ModemPort, slot uint8) (*vestaChannel, error) {
	key := m.vestaKey(port)
	// A bound modem can return as MBIM after a reset. Only QMI supports
	// discovery, but the existing assignment applies to either transport.
	var channel *vestaChannel
	if port.PortType == wwanmodem.PortQMI {
		if !filepath.IsAbs(key.directory) {
			return nil, errors.New("Vesta socket directory must be absolute")
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var err error
		channel, err = findVesta(ctx, key, port.Device, slot, m.SIMIdentity())
		if err != nil {
			return nil, err
		}
	}
	if channel == nil {
		if _, bound := vestaOwners.Load(key); bound {
			return nil, fmt.Errorf("local eUICC disconnected: %w", ErrReaderNotReady)
		}
		return nil, nil
	}
	if !channel.current() {
		return nil, errors.Join(ErrSIMActivationChanged, channel.Disconnect())
	}
	// Pin the EID only after establishing a unique, current owner.
	vestaOwners.CompareAndSwap(key, [16]byte{}, channel.eid)
	if previous, _ := vestaOwners.Load(key); previous != channel.eid {
		return nil, errors.Join(errors.New("Vesta reader EID changed"), channel.Disconnect())
	}
	return channel, nil
}

func findVesta(ctx context.Context, key vestaDevice, device string, slot uint8, identity SIMIdentity) (*vestaChannel, error) {
	if err := checkVestaPath(key.directory, unix.S_IFDIR); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil
		}
		return nil, fmt.Errorf("check Vesta socket directory: %w", err)
	}
	entries, err := os.ReadDir(key.directory)
	if err != nil {
		return nil, fmt.Errorf("list Vesta sockets: %w", err)
	}
	var local unix.Stat_t
	if err := unix.Stat(device, &local); err != nil {
		return nil, fmt.Errorf("stat control port: %w", err)
	}
	// QMI addresses logical slot 1 after Sigmo selects the physical slot.
	// Use the name only to scope failures. Always recheck Describe below.
	prefix := fmt.Sprintf("%016x-1-", local.Rdev)
	var match *vestaChannel
	defer func() {
		if match != nil {
			_ = match.Disconnect()
		}
	}()
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) || !strings.HasSuffix(entry.Name(), ".sock") {
			continue
		}
		vestaOwners.LoadOrStore(key, [16]byte{})
		path := filepath.Join(key.directory, entry.Name())
		conn, err := dialVesta(ctx, path)
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ECONNREFUSED) {
			continue // An exited reader can leave its socket behind.
		}
		if err != nil {
			return nil, fmt.Errorf("connect to Vesta: %w", err)
		}
		channel, err := describeVesta(ctx, conn, local, slot, identity)
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("describe Vesta reader: %w", err)
		}
		if match != nil {
			_ = conn.Close()
			return nil, errors.New("multiple Vesta owners of the same logical slot")
		}
		match = channel
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := match
	match = nil
	return result, nil
}

func describeVesta(ctx context.Context, conn net.Conn, local unix.Stat_t, slot uint8, identity SIMIdentity) (*vestaChannel, error) {
	data, err := vestaRequest(ctx, conn, vestaDescribe, nil)
	if err != nil {
		return nil, err
	}
	if len(data) <= 52 || data[0] != 1 || data[1] > 1 || !utf8.Valid(data[52:]) || !filepath.IsAbs(string(data[52:])) {
		return nil, errors.New("invalid Vesta reader description")
	}
	var remote unix.Stat_t
	path := string(data[52:])
	rdev := binary.BigEndian.Uint64(data[18:26])
	if err := unix.Stat(path, &remote); err != nil || local.Mode&unix.S_IFMT != unix.S_IFCHR ||
		rdev != uint64(local.Rdev) || !sameDeviceStat(local, remote) {
		return nil, errors.New("Vesta control port identity changed")
	}
	active := identity.Slot
	if active == 0 {
		active = 1
	}
	if uint32(slot) != active {
		return nil, ErrSIMActivationChanged
	}
	if data[1] == 0 {
		return nil, ErrReaderNotReady
	}
	token, eid := [16]byte(data[2:18]), [16]byte(data[26:42])
	if token == [16]byte{} || eid == [16]byte{} {
		return nil, errors.New("missing Vesta activation or EID")
	}
	if !wwan.ICCIDMatches(sgp22.ICCID(data[42:52]).String(), identity.ICCID) {
		return nil, fmt.Errorf("Vesta active profile mismatch: %w", ErrReaderNotReady)
	}
	return &vestaChannel{conn: conn, token: token, eid: eid, identity: identity}, nil
}

func trustedVestaUID(uid uint32) bool {
	return uid == 0 || uid == uint32(os.Geteuid())
}

func checkVestaPath(path string, kind uint32) error {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return err
	}
	if uint32(stat.Mode)&unix.S_IFMT != kind || !trustedVestaUID(stat.Uid) || stat.Mode&0022 != 0 {
		return errors.New("unsafe Vesta socket path or permissions")
	}
	return nil
}

func dialVesta(ctx context.Context, path string) (net.Conn, error) {
	if err := checkVestaPath(path, unix.S_IFSOCK); err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	var cred *unix.Ucred
	var credErr error
	err = raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if err != nil || credErr != nil || cred == nil || !trustedVestaUID(cred.Uid) {
		_ = conn.Close()
		return nil, errors.Join(errors.New("untrusted Vesta socket peer"), err, credErr)
	}
	return conn, nil
}
