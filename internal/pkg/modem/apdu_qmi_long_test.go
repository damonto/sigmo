package modem

import (
	"bytes"
	"context"
	"testing"

	"github.com/damonto/euicc-go/lpa"
)

type longResponseReader struct {
	fakeQMILPAReader
	reply []byte
	calls int
	opens int
}

func (r *longResponseReader) OpenLogicalChannel(ctx context.Context, aid []byte) (byte, error) {
	r.opens++
	return r.fakeQMILPAReader.OpenLogicalChannel(ctx, aid)
}

func (r *longResponseReader) SendAPDU(ctx context.Context, channel byte, command []byte) ([]byte, error) {
	r.calls++
	if _, err := r.fakeQMILPAReader.SendAPDU(ctx, channel, command); err != nil {
		return nil, err
	}
	return bytes.Clone(r.reply), nil
}

// A standard channel must never synthesize GET RESPONSE from the BER length.
func TestQMIStandardChannelPreservesUnexpectedStatus(t *testing.T) {
	cmd := []byte{0xcf, 0xe2, 0x91, 0, 3, 0xbf, 0x2d, 0, 0}
	reply := make([]byte, 514)
	copy(reply, []byte{0xbf, 0x2d, 0x82, 0x12, 0x2e}) // 4659 bytes declared, 512 received with SW 0000.
	r := &longResponseReader{reply: reply}
	r.openedChannel = 19
	c := &qmiLPAChannel{reader: r}
	if _, err := c.OpenLogicalChannel(t.Context(), lpa.GSMAISDRApplicationAID); err != nil {
		t.Fatal(err)
	}
	if r.opens != 1 || !bytes.Equal(r.openedAID, lpa.GSMAISDRApplicationAID) {
		t.Fatalf("expected one standard ISD-R SELECT, got %d opens with final AID %x", r.opens, r.openedAID)
	}
	if got, err := c.Transmit(t.Context(), cmd); err != nil || !bytes.Equal(got, reply) || r.calls != 1 || r.transmitChannel != 19 || !bytes.Equal(r.command, cmd) {
		t.Fatalf("unexpected response length %d, calls %d, err %v", len(got), r.calls, err)
	}
}
