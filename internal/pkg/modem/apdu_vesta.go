package modem

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/damonto/euicc-go/driver"
	"github.com/damonto/euicc-go/lpa"
)

const (
	vestaVersion        = 1
	vestaMaxFrame       = 65536
	vestaDescribe       = 1
	vestaOpen           = 2
	vestaExchange       = 3
	vestaClose          = 4
	vestaCapabilities   = 5
	vestaOnlineRSP      = 1 << 0
	vestaLogicalChannel = 1
)

func (m *Modem) probeReader(ctx context.Context, slot uint8, provisioning bool) (CardReader, error) {
	if err := ctx.Err(); err != nil {
		return CardReader{}, err
	}
	if m == nil {
		return CardReader{}, errModemRequired
	}
	channel, err := m.vestaChannel(ctx, m.primaryPort(), slot)
	reader := CardReader{Slot: slot, Managed: channel != nil || err != nil}
	if err != nil || channel == nil {
		return reader, err
	}
	if provisioning {
		if _, err = channel.OpenLogicalChannel(ctx, lpa.GSMAISDRApplicationAID); err == nil {
			err = channel.CheckProvisioning(ctx)
		}
	}
	// Disconnect also releases a virtual channel on older readers that
	// do not recognize the capability query.
	return reader, errors.Join(err, channel.Disconnect())
}

// One connection binds Describe, Open and all APDUs to one Vesta activation.
// Vesta handles physical channel selection and any SIM refresh.
type vestaChannel struct {
	mu       sync.Mutex
	conn     net.Conn
	token    [16]byte
	eid      [16]byte
	identity SIMIdentity
	open     bool
}

var _ driver.SmartCardChannel = (*vestaChannel)(nil)

// ManagedReader identifies the transport selected for this lease.
func (*vestaChannel) ManagedReader() bool { return true }

// Each new lease must check current ownership and get a fresh token.
func (*vestaChannel) Reusable() bool { return false }

func (c *vestaChannel) Connect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return net.ErrClosed
	}
	return ctx.Err()
}

func (c *vestaChannel) Disconnect() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.disconnect()
}

func (c *vestaChannel) disconnect() error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	c.open = false
	return err
}

func (c *vestaChannel) OpenLogicalChannel(ctx context.Context, aid []byte) (byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !bytes.Equal(aid, lpa.GSMAISDRApplicationAID) {
		return 0, ErrAIDNotSupported
	}
	if c.open {
		return 0, errors.New("Vesta logical channel already open")
	}
	if _, err := c.request(ctx, vestaOpen, c.token[:]); err != nil {
		return 0, err
	}
	c.open = true
	return vestaLogicalChannel, nil
}

// CheckProvisioning queries the open activation before starting a network
// operation. A capability from an earlier connection cannot authorize it.
func (c *vestaChannel) CheckProvisioning(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.open {
		return net.ErrClosed
	}
	data, err := c.request(ctx, vestaCapabilities, nil)
	if err != nil {
		return fmt.Errorf("check Vesta provisioning support: %w", err)
	}
	if data[0]&vestaOnlineRSP == 0 {
		return ErrProvisioningUnsupported
	}
	if !c.current() {
		return errors.Join(ErrSIMActivationChanged, c.disconnect())
	}
	return nil
}

func (c *vestaChannel) Transmit(ctx context.Context, command []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(command) < 5 || command[0] != 0x81 || (command[1] != 0xe2 && command[1] != 0xc0) {
		return nil, errors.New("unsupported Vesta APDU")
	}
	reply, err := c.request(ctx, vestaExchange, command)
	// A definite rejection of the first STORE DATA block means none of the
	// command reached the card. Later blocks and GET RESPONSE cannot say that.
	if err != nil && command[1] == 0xe2 && command[3] == 0 && !errors.Is(err, lpa.ErrStateUncertain) {
		return nil, errors.Join(driver.ErrCommandNotSent, err)
	}
	return reply, err
}

func (c *vestaChannel) CloseLogicalChannel(channel byte) error {
	return c.CloseLogicalChannelContext(context.Background(), channel)
}

func (c *vestaChannel) CloseLogicalChannelContext(ctx context.Context, channel byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil // An aborted exchange already released the session.
	}
	if !c.open || channel != vestaLogicalChannel {
		return errors.New("invalid Vesta logical channel")
	}
	_, err := c.request(ctx, vestaClose, nil)
	c.open = false
	return err
}

// A modem can learn the EID after the first ICCID observation. Check both
// while holding the same lock so a change cannot slip between snapshots.
func (c *vestaChannel) current() bool {
	m := c.identity.modem
	if m.SIMReloadPending() {
		return false
	}
	select {
	case <-m.Done():
		return false
	default:
	}
	m.runtimeMu.RLock()
	defer m.runtimeMu.RUnlock()
	if m.simIdentityLocked() != c.identity {
		return false
	}
	return m.SIM == nil || m.SIM.EID == "" || strings.EqualFold(m.SIM.EID, hex.EncodeToString(c.eid[:]))
}

func (c *vestaChannel) request(ctx context.Context, op byte, body []byte) ([]byte, error) {
	if c.conn == nil || (op == vestaExchange && !c.open) {
		return nil, net.ErrClosed
	}
	if op != vestaClose && !c.current() {
		return nil, errors.Join(ErrSIMActivationChanged, c.disconnect())
	}
	ctx, cancel := context.WithTimeout(ctx, channelOpenTimeout)
	defer cancel()
	data, err := vestaRequest(ctx, c.conn, op, body)
	if err != nil {
		// A lost response can mean a committed mutation. Never reconnect
		// or replay an APDU, even when the peer is available again.
		return nil, errors.Join(err, c.disconnect())
	}
	return data, nil
}

func vestaRequest(ctx context.Context, conn net.Conn, op byte, body []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(body) > vestaMaxFrame-2 {
		return nil, errors.New("Vesta request too large")
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
		close(interrupted)
	})
	defer func() {
		if !stop() {
			<-interrupted
		}
	}()
	frame := make([]byte, 6+len(body))
	binary.BigEndian.PutUint32(frame, uint32(2+len(body)))
	frame[4], frame[5] = vestaVersion, op
	copy(frame[6:], body)
	n, err := conn.Write(frame)
	if err != nil {
		err = errors.Join(ctx.Err(), fmt.Errorf("send Vesta request: %w", err))
		if op == vestaExchange && n == len(frame) {
			err = errors.Join(lpa.ErrStateUncertain, err)
		}
		return nil, err
	}
	reply, err := readVestaReply(conn, op)
	if err != nil {
		// Once the full frame was sent, only a valid response can rule
		// out a committed mutation. Preserve cancellation and I/O causes.
		if op == vestaExchange {
			err = errors.Join(lpa.ErrStateUncertain, err)
		}
		return nil, errors.Join(ctx.Err(), err)
	}
	// Older readers return "invalid opcode" for a capability query.
	if op == vestaCapabilities && (reply[1] == 1 || reply[1] == 4) {
		return nil, ErrProvisioningUnsupported
	}
	switch reply[1] {
	case 0:
		return reply[2:], nil
	case 2:
		return nil, fmt.Errorf("stale Vesta session: %w", ErrSIMActivationChanged)
	case 3:
		return nil, ErrReaderNotReady
	case 4:
		return nil, errors.New("operation unsupported by Vesta")
	case 5:
		return nil, lpa.ErrStateUncertain
	default:
		return nil, fmt.Errorf("Vesta rejected operation %d (status %d)", op, reply[1])
	}
}

func readVestaReply(conn io.Reader, op byte) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, fmt.Errorf("read Vesta header: %w", err)
	}
	size := binary.BigEndian.Uint32(header[:])
	if size < 2 || size > vestaMaxFrame {
		return nil, errors.New("invalid Vesta frame length")
	}
	reply := make([]byte, size)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return nil, fmt.Errorf("read Vesta response: %w", err)
	}
	if reply[0] != vestaVersion {
		return nil, errors.New("unsupported Vesta protocol version")
	}
	if reply[1] != 0 {
		if reply[1] > 5 || len(reply) != 2 {
			return nil, errors.New("invalid Vesta error response")
		}
		return reply, nil
	}
	switch op {
	case vestaExchange:
		if len(reply) < 4 {
			return nil, errors.New("missing Vesta APDU status word")
		}
	case vestaCapabilities:
		if len(reply) != 3 {
			return nil, errors.New("invalid Vesta capabilities")
		}
	case vestaOpen, vestaClose:
		if len(reply) != 2 {
			return nil, errors.New("unexpected Vesta response data")
		}
	}
	return reply, nil
}
