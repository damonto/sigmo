package modem

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/damonto/wwan-go/qcom"
)

const (
	vestaAID      = "\xf0VESTA-ISDR-QMI\x01"
	vestaMagic    = "VST1"
	vestaHeader   = 16
	vestaOverhead = vestaHeader + sha256.Size
	vestaPage     = 256 - vestaOverhead
	vestaMaxFrame = 8192

	vestaHello   = 0
	vestaProbe   = 1
	vestaSetMode = 2
	vestaRead    = 3

	vestaPaged  = 1
	vestaFramed = 2
)

type vestaState uint8

const (
	vestaReady vestaState = iota
	vestaChaining
	vestaFailed
)

// A session belongs to the selected private AID and is serialized by qmiLPAChannel.mu.
type vestaSession struct {
	reader  qmiLPAReader
	channel byte
	nextID  uint32
	framed  bool
	state   vestaState
}

// A lease can end between STORE DATA blocks, for example on cancellation.
// Only the current lease may continue a partially assembled command.
func (s *vestaSession) reusable() bool {
	return s == nil || s.state == vestaReady
}

// Only a missing private application permits another SELECT for the standard ISD-R.
func (c *qmiLPAChannel) openVesta(ctx context.Context) (byte, error) {
	channel, err := c.reader.OpenLogicalChannel(ctx, []byte(vestaAID))
	if errors.Is(err, qcom.QMIErrorSIMFileNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("open Vesta application: %w", err)
	}
	if channel == 0 {
		return 0, errors.New("Vesta selected on basic channel")
	}
	s := &vestaSession{reader: c.reader, channel: channel}
	if err := s.negotiate(ctx); err != nil {
		// The new SIM may already use this channel number. Release only our
		// reader if the previous activation ended during negotiation.
		cleanup := SIMCleanupContext(ctx)
		if cause := context.Cause(cleanup); cause != nil {
			c.closed = true
			return 0, errors.Join(fmt.Errorf("negotiate Vesta APDU: %w", err), cause, c.reader.Close())
		}
		cleanup, cancel := context.WithTimeout(cleanup, channelOpenTimeout)
		defer cancel()
		return 0, errors.Join(fmt.Errorf("negotiate Vesta APDU: %w", err), c.closeLogicalChannel(cleanup, channel))
	}
	c.channel = channel
	c.vesta = s
	return channel, nil
}

func (s *vestaSession) cla() byte {
	if s.channel < 4 {
		return 0x80 | s.channel
	}
	return 0xc0 | (s.channel - 4)
}

func (s *vestaSession) control(op byte, data []byte) []byte {
	cmd := []byte{s.cla(), 0xe2, 0x7e, op, byte(len(data))}
	return append(append(cmd, data...), 0)
}

func (s *vestaSession) negotiate(ctx context.Context) error {
	if s.channel > 19 {
		return fmt.Errorf("invalid channel %d", s.channel)
	}
	var seed [4]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return err
	}
	s.nextID = max(1, binary.BigEndian.Uint32(seed[:]))
	hello := s.control(vestaHello, binary.BigEndian.AppendUint32([]byte(vestaMagic), s.nextID))
	reply, err := s.reader.SendAPDU(ctx, s.channel, hello)
	if err != nil {
		return err
	}
	if len(reply) != 9 || string(reply[:4]) != vestaMagic || binary.BigEndian.Uint16(reply[7:]) != 0x9000 ||
		reply[4]&vestaPaged == 0 || binary.BigEndian.Uint16(reply[5:]) != vestaMaxFrame {
		return errors.New("invalid Vesta capabilities")
	}
	// HELLO defaults to pages. After any probe, confirm the mode with a short
	// exchange so a lost channel cannot be mistaken for a page-only transport.
	if reply[4]&vestaFramed == 0 {
		return ctx.Err()
	}
	mode := byte(vestaPaged)
	if s.probe(ctx) {
		mode = vestaFramed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	reply, err = s.reader.SendAPDU(ctx, s.channel, s.control(vestaSetMode, []byte{mode}))
	if err != nil {
		return err
	}
	if !bytes.Equal(reply, []byte{0x90, 0}) {
		return fmt.Errorf("Vesta rejected mode %d", mode)
	}
	s.framed = mode == vestaFramed
	return ctx.Err()
}

func (s *vestaSession) probe(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := s.control(vestaProbe, []byte(vestaMagic))
	reply, err := s.reader.SendAPDU(ctx, s.channel, cmd)
	if err != nil {
		return false
	}
	raw, _, err := decodeVesta(cmd, reply, vestaFrameSpec{framed: true})
	if err != nil || len(raw) != 976 || binary.BigEndian.Uint16(raw[974:]) != 0x9000 {
		return false
	}
	for i, b := range raw[:974] {
		if b != byte(i%251) {
			return false
		}
	}
	return true
}

func (s *vestaSession) transmit(ctx context.Context, cmd []byte) ([]byte, error) {
	if s.state == vestaFailed {
		return nil, errors.New("Vesta session lost synchronization")
	}
	if len(cmd) < 7 || cmd[0] != s.cla() || cmd[1] != 0xe2 || (cmd[2] != 0x11 && cmd[2] != 0x91) ||
		int(cmd[4])+6 != len(cmd) || cmd[len(cmd)-1] != 0 {
		return nil, errors.New("expected short Vesta STORE DATA with Le=0")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// One ID per original STORE DATA block, including intermediate blocks.
	// After an ambiguous exchange only a successful cache read can resynchronize us.
	s.state = vestaFailed
	id := s.nextID
	s.nextID++
	reply, err := s.reader.SendAPDU(ctx, s.channel, cmd)
	var raw []byte
	var total int
	if err == nil {
		raw, total, err = decodeVesta(cmd, reply, vestaFrameSpec{id: id, framed: s.framed, store: true})
	}
	if err != nil {
		// Never retry a potentially state-changing STORE DATA.
		var readErr error
		raw, total, readErr = s.read(ctx, cmd, id, 0)
		if readErr != nil {
			return nil, errors.Join(err, fmt.Errorf("recover Vesta response: %w", readErr))
		}
	}
	for len(raw) < total {
		part, size, err := s.read(ctx, cmd, id, len(raw))
		if err != nil {
			return nil, fmt.Errorf("read Vesta response at offset %d: %w", len(raw), err)
		}
		if size != total {
			return nil, errors.New("Vesta response length changed between pages")
		}
		raw = append(raw, part...)
	}
	// A proactive notice on STORE DATA must match the protected status,
	// which may arrive on the last page or in a recovered response.
	if len(reply) >= 2 && reply[len(reply)-2] == 0x91 && !bytes.HasSuffix(raw, reply[len(reply)-2:]) {
		return nil, errors.New("Vesta proactive status mismatch")
	}
	s.state = vestaReady
	if cmd[2] == 0x11 {
		s.state = vestaChaining
	}
	return raw, nil
}

func (s *vestaSession) read(ctx context.Context, cmd []byte, id uint32, offset int) ([]byte, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	data := binary.BigEndian.AppendUint32(nil, id)
	data = binary.BigEndian.AppendUint32(data, uint32(offset))
	reply, err := s.reader.SendAPDU(ctx, s.channel, s.control(vestaRead, data))
	if err != nil {
		return nil, 0, err
	}
	return decodeVesta(cmd, reply, vestaFrameSpec{id: id, offset: offset})
}

type vestaFrameSpec struct {
	id     uint32
	offset int
	framed bool
	store  bool // Only the original STORE DATA can signal FETCH, even at offset zero.
}

// decodeVesta validates a whole frame or one exact page of the raw R-APDU (including SW).
// Each page is bound to the original STORE DATA, even when retrieved with READ.
func decodeVesta(cmd, reply []byte, spec vestaFrameSpec) ([]byte, int, error) {
	offset := spec.offset
	if len(reply) < vestaOverhead+2 || string(reply[:4]) != vestaMagic ||
		binary.BigEndian.Uint32(reply[4:]) != spec.id || binary.BigEndian.Uint32(reply[12:]) != uint32(offset) {
		return nil, 0, errors.New("invalid Vesta response header")
	}
	total := int(binary.BigEndian.Uint32(reply[8:]))
	if total < 2 || total > 65538 || offset >= total {
		return nil, 0, errors.New("invalid Vesta response length")
	}
	n := min(vestaPage, total-offset)
	if spec.framed && total+vestaOverhead <= vestaMaxFrame {
		n = total
	}
	size := n + vestaOverhead
	if size > 256 {
		size = (size + 255) / 256 * 256
	}
	if len(reply) != size+2 {
		return nil, 0, errors.New("invalid Vesta frame size")
	}
	// Some Qualcomm modems lose the outer SW on long frames. Only the
	// integrity-checked inner SW is exposed to the caller.
	sw := binary.BigEndian.Uint16(reply[size:])
	validSW := sw == 0x9000 || size > 256 && sw == 0 || spec.store && sw>>8 == 0x91
	if !validSW {
		return nil, 0, fmt.Errorf("unexpected Vesta outer status %04x", sw)
	}
	for _, b := range reply[n+vestaOverhead : size] {
		if b != 0 {
			return nil, 0, errors.New("invalid Vesta frame padding")
		}
	}
	end := vestaHeader + n
	h := sha256.New()
	h.Write(cmd[:len(cmd)-1]) // T=0 omits Le on the card side.
	h.Write(reply[:end])
	if !bytes.Equal(h.Sum(nil), reply[end:end+sha256.Size]) {
		return nil, 0, errors.New("Vesta checksum mismatch")
	}
	return reply[vestaHeader:end:end], total, nil
}
