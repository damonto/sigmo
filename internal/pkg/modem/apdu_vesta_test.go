//go:build linux

package modem

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/damonto/euicc-go/driver"
	"github.com/damonto/euicc-go/lpa"
	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"golang.org/x/sys/unix"
)

func vestaFixture(t *testing.T) (*Modem, string, []byte) {
	t.Helper()
	return vestaFixtureFor(t, t.TempDir(), "/dev/null")
}

func vestaFixtureFor(t *testing.T, dir, device string) (*Modem, string, []byte) {
	t.Helper()
	m := &Modem{
		Ports:       []ModemPort{NewTestQMIPort(device, dir)},
		PrimaryPort: device, PrimarySIMSlot: 2,
		SIM: &SIM{Identifier: "8901234567890123456"},
	}
	var stat unix.Stat_t
	if err := unix.Stat(device, &stat); err != nil {
		t.Fatal(err)
	}
	desc := make([]byte, 52)
	desc[0], desc[1], desc[2], desc[26] = 1, 1, 7, 0x89
	binary.BigEndian.PutUint64(desc[18:], uint64(stat.Rdev))
	copy(desc[42:], []byte{0x98, 0x10, 0x32, 0x54, 0x76, 0x98, 0x10, 0x32, 0x54, 0xf6})
	path := filepath.Join(dir, fmt.Sprintf("%016x-1-a.sock", stat.Rdev))
	return m, path, append(desc, device...)
}

type vestaStep struct {
	request, reply []byte
}

func serveVesta(t *testing.T, path string, desc []byte, steps ...vestaStep) {
	t.Helper()
	server, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = server.Close()
		t.Fatal(err)
	}
	steps = append([]vestaStep{{[]byte{1, 1}, append([]byte{1, 0}, desc...)}}, steps...)
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = server.Close()
		<-done
	})
	go func() {
		defer close(done)
		conn, err := server.Accept()
		_ = server.Close()
		if err != nil {
			t.Errorf("accept Vesta: %v", err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		for _, step := range steps {
			want := binary.BigEndian.AppendUint32(nil, uint32(len(step.request)))
			want = append(want, step.request...)
			got := make([]byte, len(want))
			if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, want) {
				t.Errorf("got %x, want %x, err %v", got, want, err)
				return
			}
			frame := binary.BigEndian.AppendUint32(nil, uint32(len(step.reply)))
			if _, err := conn.Write(append(frame, step.reply...)); err != nil {
				t.Errorf("reply: %v", err)
				return
			}
		}
	}()
}

func TestVestaTransmitter(t *testing.T) {
	m, path, desc := vestaFixture(t)
	serveVesta(t, path, desc,
		vestaStep{append([]byte{1, 2}, desc[2:18]...), []byte{1, 0}},
		vestaStep{[]byte{1, 3, 0x81, 0xe2, 0x91, 0, 3, 0xbf, 0x2d, 0, 0}, []byte{1, 0, 0xbf, 0x61, 2}},
		vestaStep{[]byte{1, 3, 0x81, 0xc0, 0, 0, 2}, []byte{1, 0, 0x2d, 0, 0x90, 0}},
		vestaStep{[]byte{1, 4}, []byte{1, 0}},
	)
	channel, err := m.OpenAPDUChannel(t.Context(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := channel.OpenLogicalChannel(t.Context(), []byte{1}); !errors.Is(err, ErrAIDNotSupported) {
		t.Fatalf("unsupported AID: %v", err)
	}
	tx, err := driver.NewTransmitter(t.Context(), slog.Default(), channel, lpa.GSMAISDRApplicationAID, 255)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte{0xbf, 0x2d, 0}
	if got, err := tx.TransmitRaw(t.Context(), raw); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("got %x, err %v", got, err)
	}
	if err := tx.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVestaOwnership(t *testing.T) {
	m, path, desc := vestaFixture(t)
	ctx := t.Context()
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "unrelated.sock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if reader, err := m.CardReader(ctx, 2); reader != (CardReader{Slot: 2}) || m.ReaderAssigned() || err != nil {
		t.Fatalf("unmanaged modem: %v, %v", reader, err)
	}
	serveVesta(t, path, desc)
	if reader, err := m.ActiveCardReader(ctx); reader != (CardReader{Slot: 2, Managed: true}) || !m.ReaderAssigned() || err != nil {
		t.Fatalf("managed modem: %v, %v", reader, err)
	}
	replacement := &Modem{PrimaryPort: m.PrimaryPort, Ports: m.Ports, PrimarySIMSlot: 2}
	if _, err := replacement.OpenAPDUChannel(ctx, 2); !errors.Is(err, ErrReaderNotReady) {
		t.Fatalf("lost socket after re-enumeration: %v", err)
	}
	desc[2]++
	serveVesta(t, path, desc)
	if reader, err := replacement.CardReader(ctx, 2); !reader.Managed || err != nil {
		t.Fatalf("reader restarted with new token: %v, %v", reader, err)
	}
	desc[26]++
	serveVesta(t, path, desc)
	if reader, err := replacement.CardReader(ctx, 2); !reader.Managed || err == nil {
		t.Fatalf("accepted changed EID: %v, %v", reader, err)
	}
}

func TestVestaRejectsConflicts(t *testing.T) {
	m, path, desc := vestaFixture(t)
	serveVesta(t, path, desc)
	desc[26]++
	serveVesta(t, path+"2.sock", desc)
	if reader, err := m.CardReader(t.Context(), 2); !reader.Managed || err == nil {
		t.Fatalf("multiple owners: %v, %v", reader, err)
	}
	serveVesta(t, path, desc)
	if reader, err := m.CardReader(t.Context(), 2); !reader.Managed || err != nil {
		t.Fatalf("unique owner after conflict: %v, %v", reader, err)
	}
}

func TestVestaDescription(t *testing.T) {
	for _, tt := range []struct {
		name   string
		offset int
	}{
		{"logical slot", 0}, {"starting", 1}, {"port device number", 25},
		{"EID", 26}, {"ICCID", 42}, {"path", 52},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, path, desc := vestaFixture(t)
			desc[tt.offset] = 0
			if tt.offset == 25 {
				desc[tt.offset] = 0xff
			}
			serveVesta(t, path, desc)
			if reader, err := m.CardReader(t.Context(), 2); !reader.Managed || err == nil {
				t.Fatalf("invalid description: %v, %v", reader, err)
			}
		})
	}
}

func TestVestaRejectsSymlink(t *testing.T) {
	m, path, _ := vestaFixture(t)
	if err := os.Symlink("/dev/null", path); err != nil {
		t.Fatal(err)
	}
	if reader, err := m.CardReader(t.Context(), 2); !reader.Managed || err == nil {
		t.Fatalf("accepted symlink: %v, %v", reader, err)
	}
}

func TestVestaStaleActivation(t *testing.T) {
	m, path, desc := vestaFixture(t)
	serveVesta(t, path, desc, vestaStep{append([]byte{1, 2}, desc[2:18]...), []byte{1, 2}})
	channel, err := m.OpenAPDUChannel(t.Context(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer channel.Disconnect()
	if _, err := channel.OpenLogicalChannel(t.Context(), lpa.GSMAISDRApplicationAID); !errors.Is(err, ErrSIMActivationChanged) {
		t.Fatalf("stale token: %v", err)
	}
}

func TestVestaExchangeFailureClosesChannel(t *testing.T) {
	firstBlock := []byte{0x81, 0xe2, 0x91, 0, 3, 0xbf, 0x29, 0, 0}
	laterBlock := []byte{0x81, 0xe2, 0x91, 1, 1, 0, 0}
	getResponse := []byte{0x81, 0xc0, 0, 0, 0}
	for _, tt := range []struct {
		name    string
		command []byte
		reply   []byte
		want    error
		notSent bool
	}{
		{"reader failure", firstBlock, []byte{1, 5}, lpa.ErrStateUncertain, false},
		{"short frame", firstBlock, nil, lpa.ErrStateUncertain, false},
		{"wrong version", firstBlock, []byte{2, 0, 0x90, 0}, lpa.ErrStateUncertain, false},
		{"unknown status", firstBlock, []byte{1, 6}, lpa.ErrStateUncertain, false},
		{"invalid rejection", firstBlock, []byte{1, 3, 0x90, 0}, lpa.ErrStateUncertain, false},
		{"missing SW", firstBlock, []byte{1, 0, 0x90}, lpa.ErrStateUncertain, false},
		{"busy", firstBlock, []byte{1, 3}, ErrReaderNotReady, true},
		{"stale", firstBlock, []byte{1, 2}, ErrSIMActivationChanged, true},
		{"busy after first block", laterBlock, []byte{1, 3}, ErrReaderNotReady, false},
		{"stale during GET RESPONSE", getResponse, []byte{1, 2}, ErrSIMActivationChanged, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, path, desc := vestaFixture(t)
			serveVesta(t, path, desc,
				vestaStep{append([]byte{1, 2}, desc[2:18]...), []byte{1, 0}},
				vestaStep{append([]byte{1, 3}, tt.command...), tt.reply},
			)
			channel, err := m.OpenAPDUChannel(t.Context(), 2)
			if err != nil {
				t.Fatal(err)
			}
			defer channel.Disconnect()
			if _, err := channel.OpenLogicalChannel(t.Context(), lpa.GSMAISDRApplicationAID); err != nil {
				t.Fatal(err)
			}
			_, err = channel.Transmit(t.Context(), tt.command)
			if !errors.Is(err, tt.want) || errors.Is(err, lpa.ErrStateUncertain) != (tt.want == lpa.ErrStateUncertain) {
				t.Fatalf("outcome: %v, want %v", err, tt.want)
			}
			if errors.Is(err, driver.ErrCommandNotSent) != tt.notSent {
				t.Fatalf("command not sent = %v, want %v (error %v)", errors.Is(err, driver.ErrCommandNotSent), tt.notSent, err)
			}
			if _, err := channel.Transmit(t.Context(), tt.command); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("reused failed session: %v", err)
			}
		})
	}
}

func TestVestaCanceledExchange(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	m := &Modem{}
	channel := &vestaChannel{conn: client, open: true, identity: m.SIMIdentity()}
	defer channel.Disconnect()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := []byte{0x81, 0xe2, 0x91, 0, 3, 0xbf, 0x2d, 0, 0}
	done := make(chan error, 1)
	go func() {
		_, err := channel.Transmit(ctx, cmd)
		done <- err
	}()
	if _, err := io.CopyN(io.Discard, server, int64(6+len(cmd))); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || !errors.Is(err, lpa.ErrStateUncertain) {
		t.Fatalf("canceled exchange: %v", err)
	}
	if _, err := channel.Transmit(t.Context(), cmd); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("reused interrupted session: %v", err)
	}
}

func TestVestaRequiresActivePhysicalSlot(t *testing.T) {
	m, path, desc := vestaFixture(t)
	serveVesta(t, path, desc)
	if reader, err := m.CardReader(t.Context(), 1); !reader.Managed || !errors.Is(err, ErrSIMActivationChanged) {
		t.Fatalf("wrong physical slot: %v, %v", reader, err)
	}
}

func TestVestaRejectsLateEIDMismatch(t *testing.T) {
	m, path, desc := vestaFixture(t)
	serveVesta(t, path, desc)
	channel, err := m.OpenAPDUChannel(t.Context(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer channel.Disconnect()
	m.SIM.EID = "89000000000000000000000000000001"
	if _, err := channel.OpenLogicalChannel(t.Context(), lpa.GSMAISDRApplicationAID); !errors.Is(err, ErrSIMActivationChanged) {
		t.Fatalf("changed EID on the same ICCID: %v", err)
	}
}

func TestVestaResetRetiresChannel(t *testing.T) {
	m, path, desc := vestaFixture(t)
	serveVesta(t, path, desc)
	channel, err := m.OpenAPDUChannel(t.Context(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer channel.Disconnect()

	// A reset retires the generation even when the ICCID stays unchanged
	// and the registry has not yet called Close.
	m.publishSIMRefresh(wwan.SIMRefreshEvent{Stage: wwan.SIMRefreshStart, Mode: wwan.SIMRefreshReset})
	if _, err := channel.OpenLogicalChannel(t.Context(), lpa.GSMAISDRApplicationAID); !errors.Is(err, ErrSIMActivationChanged) {
		t.Fatalf("opened on retired generation: %v", err)
	}
	m.publishSIMRefresh(wwan.SIMRefreshEvent{Stage: wwan.SIMRefreshEndWithSuccess, Mode: wwan.SIMRefreshReset})
	serveVesta(t, path, desc)
	if reader, err := m.CardReader(t.Context(), 2); !reader.Managed || !errors.Is(err, ErrSIMActivationChanged) {
		t.Fatalf("discovered on retired generation: %v, %v", reader, err)
	}
}

func TestVestaReenumeration(t *testing.T) {
	for _, imei := range []string{"test-imei", ""} {
		t.Run("imei="+imei, func(t *testing.T) {
			m, path, desc := vestaFixture(t)
			m.EquipmentIdentifier, m.deviceKey = imei, "usb-1"
			serveVesta(t, path, desc)
			if reader, err := m.CardReader(t.Context(), 2); !reader.Managed || err != nil {
				t.Fatalf("initial discovery: %v, %v", reader, err)
			}
			replacement, _, _ := vestaFixtureFor(t, filepath.Dir(path), "/dev/zero")
			replacement.EquipmentIdentifier, replacement.deviceKey = imei, m.deviceKey
			if imei != "" {
				replacement.deviceKey = "usb-2"
			}
			if reader, err := replacement.CardReader(t.Context(), 2); !reader.Managed || !errors.Is(err, ErrReaderNotReady) {
				t.Fatalf("same modem, new node: %v, %v", reader, err)
			}
			replacement.Ports[0].PortType = wwanmodem.PortMBIM
			if reader, err := replacement.CardReader(t.Context(), 2); !reader.Managed || !errors.Is(err, ErrReaderNotReady) {
				t.Fatalf("same modem, MBIM discovery: %v, %v", reader, err)
			}
			if reader, err := replacement.ProvisioningReader(t.Context()); !reader.Managed || !errors.Is(err, ErrReaderNotReady) {
				t.Fatalf("same modem, MBIM preflight: %v, %v", reader, err)
			}
			if _, err := replacement.OpenAPDUChannel(t.Context(), 2); !errors.Is(err, ErrReaderNotReady) {
				t.Fatalf("same modem, MBIM open: %v", err)
			}
			other, _, _ := vestaFixtureFor(t, filepath.Dir(path), m.PrimaryPort)
			other.deviceKey = "usb-3"
			if imei != "" {
				other.EquipmentIdentifier = "other-imei"
			}
			if reader, err := other.CardReader(t.Context(), 2); reader.Managed || err != nil {
				t.Fatalf("different modem, reused node: %v, %v", reader, err)
			}
			other.Ports[0].PortType = wwanmodem.PortMBIM
			if reader, err := other.CardReader(t.Context(), 2); reader.Managed || err != nil {
				t.Fatalf("different modem, MBIM: %v, %v", reader, err)
			}
		})
	}
}

func TestVestaConcurrentFirstProbe(t *testing.T) {
	first, path, desc := vestaFixture(t)
	second, path2, desc2 := vestaFixtureFor(t, filepath.Dir(path), "/dev/zero")
	first.EquipmentIdentifier, second.EquipmentIdentifier = "test-imei", "test-imei"
	desc2[41]++
	serveVesta(t, path, desc)
	serveVesta(t, path2, desc2)
	// Two generations may overlap. Only one EID can win the first binding.
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, m := range []*Modem{first, second} {
		go func() {
			<-start
			reader, err := m.CardReader(t.Context(), 2)
			if !reader.Managed {
				t.Error("concurrent probe fell back to modem")
			}
			results <- err
		}()
	}
	close(start)
	one, two := <-results, <-results
	if (one == nil) == (two == nil) {
		t.Fatalf("want exactly one accepted EID, got %v and %v", one, two)
	}
}

func TestVestaProvisioningCapabilities(t *testing.T) {
	for _, test := range []struct {
		name      string
		reply     []byte
		supported bool
	}{
		{"online RSP", []byte{1, 0, 1}, true},
		{"additional capabilities", []byte{1, 0, 0xff}, true},
		{"unknown opcode", []byte{1, 1}, false},
		{"inactive bit", []byte{1, 0, 2}, false},
		{"missing flags", []byte{1, 0}, false},
		{"trailing flags", []byte{1, 0, 1, 1}, false},
		{"stale", []byte{1, 2}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, path, desc := vestaFixture(t)
			steps := []vestaStep{
				{append([]byte{1, 2}, desc[2:18]...), []byte{1, 0}},
				{[]byte{1, 5}, test.reply},
			}
			if test.supported {
				// One continuous channel carries the initial block, final
				// block and GET RESPONSE even for partial BER-TLV segments.
				steps = append(steps,
					vestaStep{[]byte{1, 3, 0x81, 0xe2, 0x11, 0, 3, 0xbf, 0x36, 0x82, 0}, []byte{1, 0, 0x90, 0}},
					vestaStep{[]byte{1, 3, 0x81, 0xe2, 0x91, 1, 2, 1, 0, 0}, []byte{1, 0, 0xbf, 0x61, 2}},
					vestaStep{[]byte{1, 3, 0x81, 0xc0, 0, 0, 2}, []byte{1, 0, 0x36, 0, 0x90, 0}},
					vestaStep{[]byte{1, 4}, []byte{1, 0}},
				)
			}
			serveVesta(t, path, desc, steps...)
			ctx := t.Context()
			channel, err := m.OpenAPDUChannel(ctx, 2)
			if err != nil {
				t.Fatal(err)
			}
			defer channel.Disconnect()
			if !IsManagedChannel(channel) {
				t.Fatal("channel does not match the managed reader")
			}
			if err := CheckProvisioning(ctx, channel); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("probe before open: %v", err)
			}
			tx, err := driver.NewTransmitter(t.Context(), slog.Default(), channel, lpa.GSMAISDRApplicationAID, 3)
			if err != nil {
				t.Fatal(err)
			}
			if err := CheckProvisioning(ctx, channel); (err == nil) != test.supported {
				t.Fatalf("capabilities: %v", err)
			}
			if !test.supported {
				return
			}
			got, err := tx.TransmitRaw(t.Context(), []byte{0xbf, 0x36, 0x82, 1, 0})
			if err != nil || !bytes.Equal(got, []byte{0xbf, 0x36, 0}) {
				t.Fatalf("segment response %x, error %v", got, err)
			}
			if err := tx.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestVestaProvisioningPreflight(t *testing.T) {
	m, path, desc := vestaFixture(t)
	ctx := t.Context()
	if reader, err := m.ProvisioningReader(ctx); reader != (CardReader{Slot: 2}) || err != nil {
		t.Fatalf("ordinary modem: %v %v", reader, err)
	}
	for _, tc := range []struct {
		flags byte
		want  error
	}{{0, ErrProvisioningUnsupported}, {1, nil}} {
		serveVesta(t, path, desc,
			vestaStep{append([]byte{1, 2}, desc[2:18]...), []byte{1, 0}},
			vestaStep{[]byte{1, 5}, []byte{1, 0, tc.flags}},
		)
		reader, err := m.ProvisioningReader(ctx)
		if reader != (CardReader{Slot: 2, Managed: true}) || !errors.Is(err, tc.want) {
			t.Fatalf("capabilities %d: %v %v", tc.flags, reader, err)
		}
	}
}
