package modem

import (
	"testing"

	wwanmodem "github.com/damonto/wwan-go/modem"
)

func TestServingLTECellTrackingAreaCode(t *testing.T) {
	for _, tt := range []struct {
		name    string
		tac     uint32
		wantErr bool
	}{
		{name: "maximum width", tac: 0xffff},
		{name: "would truncate to 1", tac: 0x10001, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cell, err := servingLTECell([]wwanmodem.CellInfo{
				{Serving: true, Technology: wwanmodem.TechnologyLTE, ARFCN: 1650, TrackingAreaCode: tt.tac},
			})
			if tt.wantErr {
				if err == nil {
					t.Fatalf("accepted TAC %#x as %#x", tt.tac, cell.TrackingAreaCode)
				}
				return
			}
			if err != nil || uint32(cell.TrackingAreaCode) != tt.tac {
				t.Fatalf("got TAC %#x, err %v, want %#x", cell.TrackingAreaCode, err, tt.tac)
			}
		})
	}
}
