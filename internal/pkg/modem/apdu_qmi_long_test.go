package modem

import (
	"bytes"
	"testing"

	"github.com/damonto/euicc-go/lpa"
	"github.com/damonto/wwan-go/qcom"
)

// A standard channel must never synthesize GET RESPONSE from the BER length.
func TestQMIStandardChannelPreservesUnexpectedStatus(t *testing.T) {
	cmd := []byte{0xcf, 0xe2, 0x91, 0, 3, 0xbf, 0x2d, 0, 0}
	reply := make([]byte, 514)
	copy(reply, []byte{0xbf, 0x2d, 0x82, 0x12, 0x2e}) // 4659 bytes declared, 512 received with SW 0000.
	r := &vestaTestReader{privateErr: qcom.QMIErrorSIMFileNotFound}
	calls := 0
	r.send = func(sent []byte) ([]byte, error) {
		calls++
		if calls != 1 || !bytes.Equal(sent, cmd) {
			t.Fatalf("unexpected APDU %x", sent)
		}
		return bytes.Clone(reply), nil
	}
	c := &qmiLPAChannel{reader: r}
	if _, err := c.OpenLogicalChannel(lpa.GSMAISDRApplicationAID); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Transmit(cmd); err != nil || !bytes.Equal(got, reply) || calls != 1 {
		t.Fatalf("unexpected response length %d, calls %d, err %v", len(got), calls, err)
	}
}
