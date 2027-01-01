package esimtransfer

import (
	"reflect"
	"testing"

	"github.com/damonto/euicc-go/sgp22"
)

func TestUniqueDownloadEvent(t *testing.T) {
	legacy := sgp22.EventEntry{Address: "dp.example", EventID: "order"}
	download := sgp22.EventEntry{Address: "DP.example", EventID: "order", EventType: sgp22.EventDownload}
	rpm := sgp22.EventEntry{Address: "dp.example", EventID: "rpm", EventType: sgp22.EventRPM}
	for _, tc := range []struct {
		name    string
		entries []sgp22.EventEntry
		want    *sgp22.EventEntry
	}{
		{"no download", []sgp22.EventEntry{{}, {Address: "dp.example"}, {EventID: "order"}, rpm}, nil},
		{"v2", []sgp22.EventEntry{legacy}, &legacy},
		{"v3 with management", []sgp22.EventEntry{rpm, download}, &download},
		{"same order on two roots", []sgp22.EventEntry{legacy, download}, &legacy},
		{"different orders", []sgp22.EventEntry{legacy, {Address: "dp.example", EventID: "ORDER"}}, nil},
		{"different endpoints", []sgp22.EventEntry{legacy, {Address: "other.example", EventID: "order"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := uniqueDownloadEvent(tc.entries)
			if !reflect.DeepEqual(got, tc.want) || (err != nil) != (tc.want == nil) {
				t.Fatalf("selected %v, err=%v, want %v", got, err, tc.want)
			}
		})
	}
}
