package modem

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/damonto/euicc-go/lpa"
	"github.com/damonto/wwan-go/qcom"
)

type vestaTestReader struct {
	fakeQMILPAReader
	opened     []string
	privateErr error
	send       func([]byte) ([]byte, error)
}

func (r *vestaTestReader) OpenLogicalChannel(_ context.Context, aid []byte) (byte, error) {
	r.opened = append(r.opened, string(aid))
	if string(aid) == "\xf0VESTA-ISDR-QMI\x01" && r.privateErr != nil {
		return 0, r.privateErr
	}
	return 19, nil
}

func (r *vestaTestReader) SendAPDU(_ context.Context, ch byte, cmd []byte) ([]byte, error) {
	if ch != 19 || r.send == nil {
		return nil, errors.New("unexpected APDU")
	}
	return r.send(cmd)
}

func TestVestaSelection(t *testing.T) {
	for _, tt := range []struct {
		name       string
		privateErr error
		hello      []byte
		opens      int
		closed     byte
	}{
		{"no private AID", qcom.QMIErrorSIMFileNotFound, nil, 2, 0},
		{"transport error", qcom.QMIErrorInternal, nil, 1, 0},
		{"bad capabilities", nil, []byte("VST2\x03\x20\x00\x90\x00"), 1, 19},
		{"missing page support", nil, []byte("VST1\x02\x20\x00\x90\x00"), 1, 19},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := &vestaTestReader{privateErr: tt.privateErr}
			r.send = func([]byte) ([]byte, error) { return tt.hello, nil }
			c := &qmiLPAChannel{reader: r}
			ch, err := c.OpenLogicalChannel(lpa.GSMAISDRApplicationAID)
			if len(r.opened) != tt.opens || r.opened[0] != "\xf0VESTA-ISDR-QMI\x01" || r.closedChannel != tt.closed {
				t.Fatalf("opened %x, closed %d", r.opened, r.closedChannel)
			}
			if tt.opens == 2 {
				if err != nil || ch != 19 || r.opened[1] != string(lpa.GSMAISDRApplicationAID) || c.vesta != nil {
					t.Fatalf("standard channel = %d, AIDs = %x, err = %v", ch, r.opened, err)
				}
			} else if err == nil || ch != 0 || errors.Is(err, ErrAIDNotSupported) {
				t.Fatalf("expected negotiation error, got channel %d, err = %v", ch, err)
			}
		})
	}
}

// Encode the card-side format independently of the reader. Long frames
// reproduce the observed QMI status loss, even for exact multiples of 256.
func vestaTestReply(cmd []byte, id uint32, total, offset int, part []byte) []byte {
	frame := binary.BigEndian.AppendUint32([]byte("VST1"), id)
	frame = binary.BigEndian.AppendUint32(frame, uint32(total))
	frame = binary.BigEndian.AppendUint32(frame, uint32(offset))
	frame = append(frame, part...)
	hash := sha256.Sum256(append(bytes.Clone(cmd[:len(cmd)-1]), frame...))
	frame = append(frame, hash[:]...)
	if len(frame) <= 256 {
		return append(frame, 0x90, 0)
	}
	for len(frame)%256 != 0 {
		frame = append(frame, 0)
	}
	return append(frame, 0, 0)
}

func TestVestaModes(t *testing.T) {
	for _, tt := range []struct {
		name     string
		probeErr error
		corrupt  bool
		mode     byte
		reject   bool
	}{
		{name: "framed", mode: 2},
		{name: "bad probe", corrupt: true, mode: 1},
		{name: "probe timeout", probeErr: context.DeadlineExceeded, mode: 1},
		{name: "framed rejected", mode: 2, reject: true},
		{name: "paged rejected", probeErr: context.DeadlineExceeded, mode: 1, reject: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var id uint32
			var mode byte
			r := &vestaTestReader{}
			r.send = func(cmd []byte) ([]byte, error) {
				switch {
				case len(cmd) == 14 && bytes.Equal(cmd[:9], []byte("\xcf\xe2\x7e\x00\x08VST1")) && cmd[13] == 0:
					id = binary.BigEndian.Uint32(cmd[9:])
					return []byte("VST1\x03\x20\x00\x90\x00"), nil
				case string(cmd) == "\xcf\xe2\x7e\x01\x04VST1\x00":
					if tt.probeErr != nil {
						return nil, tt.probeErr
					}
					probe := make([]byte, 974)
					for i := range probe {
						probe[i] = byte(i % 251)
					}
					if tt.corrupt {
						probe[4]++
					}
					return vestaTestReply(cmd, 0, 976, 0, append(probe, 0x90, 0)), nil
				case string(cmd) == "\xcf\xe2\x7e\x02\x01\x02\x00", string(cmd) == "\xcf\xe2\x7e\x02\x01\x01\x00":
					mode = cmd[5]
					if tt.reject {
						return []byte{0x6a, 0x80}, nil
					}
					return []byte{0x90, 0}, nil
				}
				t.Fatalf("unexpected negotiation APDU %x", cmd)
				return nil, nil
			}
			c := &qmiLPAChannel{reader: r}
			ch, err := c.OpenLogicalChannel(lpa.GSMAISDRApplicationAID)
			if mode != tt.mode {
				t.Fatalf("SET_MODE = %d, want %d", mode, tt.mode)
			}
			if tt.reject {
				if err == nil || r.closedChannel != 19 || c.vesta != nil {
					t.Fatal("continued after failed SET_MODE")
				}
				return
			}
			if err != nil || ch != 19 || id == 0 {
				t.Fatalf("channel %d, id %d, err %v", ch, id, err)
			}
			framed := mode == 2
			intermediate := append([]byte{0xcf, 0xe2, 0x11, 0, 255}, make([]byte, 256)...)
			final := []byte{0xcf, 0xe2, 0x91, 1, 1, 0x44, 0}
			want := append(bytes.Repeat([]byte{0x41}, 769), 0x6a, 0x80)
			calls := 0
			r.send = func(cmd []byte) ([]byte, error) {
				calls++
				switch calls {
				case 1:
					if !bytes.Equal(cmd, intermediate) {
						t.Fatalf("unexpected first block %x", cmd)
					}
					return vestaTestReply(cmd, id, 2, 0, []byte{0x90, 0}), nil
				case 2:
					if !bytes.Equal(cmd, final) {
						t.Fatalf("unexpected last block %x", cmd)
					}
					if framed {
						return vestaTestReply(cmd, id+1, len(want), 0, want), nil
					}
					return vestaTestReply(cmd, id+1, len(want), 0, want[:208]), nil
				}
				offset := (calls - 2) * 208
				checkVestaRead(t, cmd, id+1, offset)
				return vestaTestReply(final, id+1, len(want), offset, want[offset:min(offset+208, len(want))]), nil
			}
			if got, err := c.Transmit(intermediate); err != nil || !bytes.Equal(got, []byte{0x90, 0}) {
				t.Fatalf("intermediate response %x, err %v", got, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := c.TransmitContext(ctx, final); !errors.Is(err, context.Canceled) || calls != 1 || c.Reusable() {
				t.Fatalf("canceled between blocks: calls %d, reusable %t, err %v", calls, c.Reusable(), err)
			}
			if got, err := c.Transmit(final); err != nil || !bytes.Equal(got, want) || framed && calls != 2 || !framed && calls != 5 {
				t.Fatalf("final response length %d, calls %d, err %v", len(got), calls, err)
			}
			if !c.Reusable() {
				t.Fatal("complete response did not restore session reuse")
			}
			if err := c.CloseLogicalChannel(ch); err != nil || c.vesta != nil || r.closedChannel != ch {
				t.Fatalf("close failed: %v", err)
			}
		})
	}
}

func TestVestaRetiredProbeDiscardsChannel(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	r := &vestaTestReader{}
	r.send = func([]byte) ([]byte, error) {
		cancel(ErrSIMActivationChanged)
		return nil, ctx.Err()
	}
	c := &qmiLPAChannel{reader: r}
	ch, err := c.OpenLogicalChannelContext(ctx, lpa.GSMAISDRApplicationAID)
	if !errors.Is(err, ErrSIMActivationChanged) || ch != 0 || c.Reusable() {
		t.Fatalf("channel %d, reusable %t, err %v", ch, c.Reusable(), err)
	}
	if err := c.Disconnect(); err != nil || r.closedChannel != 0 || r.closes != 1 {
		t.Fatalf("logical close %d, reader closes %d, err %v", r.closedChannel, r.closes, err)
	}
}

func TestVestaCanceledProbeThenSIMChange(t *testing.T) {
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx, retire := WithSIMOperation(request)
	defer retire(nil)
	r := &vestaTestReader{}
	r.send = func([]byte) ([]byte, error) {
		cancel()
		retire(ErrSIMActivationChanged)
		return nil, ctx.Err()
	}
	c := &qmiLPAChannel{reader: r}
	_, err := c.OpenLogicalChannelContext(ctx, lpa.GSMAISDRApplicationAID)
	if !errors.Is(err, ErrSIMActivationChanged) || r.closedChannel != 0 || r.closes != 1 {
		t.Fatalf("logical close %d, reader closes %d, error %v", r.closedChannel, r.closes, err)
	}
}

func TestVestaCanceledProbeClosesChannel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := &vestaTestReader{}
	r.send = func(cmd []byte) ([]byte, error) {
		switch cmd[3] {
		case 0:
			return []byte("VST1\x03\x20\x00\x90\x00"), nil
		case 1:
			cancel()
			return nil, ctx.Err()
		}
		t.Fatalf("unexpected APDU after cancellation %x", cmd)
		return nil, nil
	}
	c := &qmiLPAChannel{reader: r}
	ch, err := c.OpenLogicalChannelContext(ctx, lpa.GSMAISDRApplicationAID)
	if !errors.Is(err, context.Canceled) || ch != 0 || r.closedChannel != 19 || c.vesta != nil {
		t.Fatalf("channel %d, closed %d, err %v", ch, r.closedChannel, err)
	}
}

func checkVestaRead(t *testing.T, cmd []byte, id uint32, offset int) {
	t.Helper()
	want := binary.BigEndian.AppendUint32([]byte("\xcf\xe2\x7e\x03\x08"), id)
	want = binary.BigEndian.AppendUint32(want, uint32(offset))
	if !bytes.Equal(cmd, append(want, 0)) {
		t.Fatalf("expected READ %d at %d, got %x", id, offset, cmd)
	}
}

func TestVestaRecoveryNeverReplaysStoreData(t *testing.T) {
	for _, scenario := range []string{"checksum", "timeout", "expired", "canceled", "changed total"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd := []byte{0xcf, 0xe2, 0x91, 0, 3, 0xbf, 0x2d, 0, 0}
			raw := append(make([]byte, 207), 0x90, 0)
			calls := 0
			r := &vestaTestReader{}
			r.send = func(sent []byte) ([]byte, error) {
				calls++
				switch calls {
				case 1:
					if !bytes.Equal(sent, cmd) {
						t.Fatalf("unexpected command %x", sent)
					}
					if scenario == "canceled" {
						cancel()
						return nil, ctx.Err()
					}
					if scenario == "timeout" {
						return nil, context.DeadlineExceeded
					}
					bad := vestaTestReply(cmd, 1, 209, 0, raw)
					bad[16]++
					return bad, nil
				case 2:
					checkVestaRead(t, sent, 1, 0)
					if scenario == "expired" {
						return []byte{0x6a, 0x88}, nil
					}
					return vestaTestReply(cmd, 1, 209, 0, raw[:208]), nil
				case 3:
					checkVestaRead(t, sent, 1, 208)
					if scenario == "changed total" {
						return vestaTestReply(cmd, 1, 210, 208, []byte{0, 0}), nil
					}
					return vestaTestReply(cmd, 1, 209, 208, raw[208:]), nil
				}
				t.Fatalf("unexpected retry %x", sent)
				return nil, nil
			}
			s := &vestaSession{reader: r, channel: 19, nextID: 1, framed: true}
			c := &qmiLPAChannel{reader: r, channel: 19, vesta: s}
			got, err := c.TransmitContext(ctx, cmd)
			if c.Reusable() != (err == nil) {
				t.Fatalf("reusable = %t after recovery error %v", c.Reusable(), err)
			}
			if scenario == "timeout" || scenario == "checksum" {
				if !bytes.Equal(got, raw) || err != nil || calls != 3 {
					t.Fatalf("recovery returned %x after %d calls, err %v", got, calls, err)
				}
				return
			}
			if err == nil || got != nil || scenario == "canceled" && (!errors.Is(err, context.Canceled) || calls != 1) {
				t.Fatalf("expected failure, got %x after %d calls, err %v", got, calls, err)
			}
			before := calls
			if _, err := c.Transmit(cmd); err == nil || calls != before {
				t.Fatal("sent another command on an uncertain session")
			}
		})
	}
}

func TestVestaProactiveStatus(t *testing.T) {
	for _, tt := range []struct {
		name      string
		framed    bool
		corrupt   bool
		initialSW uint16
		readSW    uint16
		wantErr   bool
	}{
		{name: "whole", framed: true, initialSW: 0x9123},
		{name: "paged", initialSW: 0x9123, readSW: 0x9000},
		{name: "recovered", corrupt: true, initialSW: 0x9123, readSW: 0x9000},
		{name: "whole mismatch", framed: true, initialSW: 0x9124, wantErr: true},
		{name: "paged mismatch", initialSW: 0x9124, readSW: 0x9000, wantErr: true},
		{name: "recovered mismatch", corrupt: true, initialSW: 0x9124, readSW: 0x9000, wantErr: true},
		{name: "notice on READ", initialSW: 0x9123, readSW: 0x9123, wantErr: true},
		{name: "notice on READ at zero", corrupt: true, initialSW: 0x9123, readSW: 0x9123, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := []byte{0xcf, 0xe2, 0x91, 0, 1, 0, 0}
			// The status itself straddles the page boundary.
			raw := append(make([]byte, 207), 0x91, 0x23)
			frame := func(start, end int, sw uint16) []byte {
				reply := vestaTestReply(cmd, 1, len(raw), start, raw[start:end])
				binary.BigEndian.PutUint16(reply[len(reply)-2:], sw)
				return reply
			}
			r := &vestaTestReader{}
			offset := 0
			r.send = func(sent []byte) ([]byte, error) {
				if bytes.Equal(sent, cmd) {
					if tt.framed {
						return frame(0, len(raw), tt.initialSW), nil
					}
					first := frame(0, 208, tt.initialSW)
					if tt.corrupt {
						first[16]++
					} else {
						offset = 208
					}
					return first, nil
				}
				checkVestaRead(t, sent, 1, offset)
				end := min(offset+208, len(raw))
				page := frame(offset, end, tt.readSW)
				offset = end
				return page, nil
			}
			s := &vestaSession{reader: r, channel: 19, nextID: 1, framed: tt.framed}
			got, err := s.transmit(t.Context(), cmd)
			if tt.wantErr {
				if err == nil || got != nil || s.reusable() {
					t.Fatal("accepted invalid proactive notice")
				}
				return
			}
			if err != nil || !s.reusable() || !bytes.Equal(got, raw) {
				t.Fatalf("got %x, reusable %t, err %v", got, s.reusable(), err)
			}
		})
	}
}

func TestVestaFrameLimits(t *testing.T) {
	cmd := []byte{0x81, 0xe2, 0x91, 0, 1, 0, 0}
	for _, total := range []int{2, 207, 208, 209, 257, 512, 656, 769, 1364, 4659, 8144, 8145, 65538} {
		size := total
		if total > 8144 {
			size = 208 // first page even when the probe succeeded
		}
		want := bytes.Repeat([]byte{0xab}, size)
		frame := vestaTestReply(cmd, 42, total, 0, want)
		got, n, err := decodeVesta(cmd, frame, vestaFrameSpec{id: 42, framed: true})
		if err != nil || n != total || !bytes.Equal(got, want) {
			t.Fatalf("total %d: got %d of %d bytes, error %v", total, len(got), n, err)
		}
	}
	raw := make([]byte, 209)
	long := vestaTestReply(cmd, 42, 209, 0, raw)
	badPad := bytes.Clone(long)
	badPad[len(badPad)-3] = 1
	short := vestaTestReply(cmd, 42, 2, 0, []byte{0x90, 0})
	short[len(short)-2] = 0
	notice := bytes.Clone(long)
	notice[len(notice)-2] = 0x91
	for name, frame := range map[string][]byte{
		"short 0000":      short,
		"control notice":  notice,
		"nonzero padding": badPad,
		"truncated":       long[:258],
		"wrong ID":        vestaTestReply(cmd, 43, 209, 0, raw),
		"wrong offset":    vestaTestReply(cmd, 42, 209, 1, raw[1:]),
		"other command":   vestaTestReply([]byte{0x82, 0xe2, 0x91, 0, 1, 0, 0}, 42, 209, 0, raw),
		"missing SW":      vestaTestReply(cmd, 42, 1, 0, raw[:1]),
		"too large":       vestaTestReply(cmd, 42, 65539, 0, raw[:208]),
	} {
		if _, _, err := decodeVesta(cmd, frame, vestaFrameSpec{id: 42, framed: true}); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
