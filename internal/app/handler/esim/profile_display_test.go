package esim

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/damonto/euicc-go/sgp22"
)

func TestDownloadPreviewIncludesEmptyOwnerGIDs(t *testing.T) {
	preview := profilePreviewFrom(&sgp22.ProfileInfo{
		ICCID:        mustTestICCID(t, "8901000000000000001"),
		ProfileOwner: sgp22.OperatorId{PLMN: []byte{0x02, 0xf8, 0x90}},
	})
	data, err := json.Marshal(preview.ProfileOwner)
	if err != nil {
		t.Fatal(err)
	}
	var owner map[string]any
	if err := json.Unmarshal(data, &owner); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"mcc": "208", "mnc": "09", "gid1": "", "gid2": ""}
	if !maps.Equal(owner, want) {
		t.Fatalf("encoded profile owner = %s, want %v", data, want)
	}
}

func mustTestICCID(t *testing.T, value string) sgp22.ICCID {
	t.Helper()

	iccid, err := sgp22.NewICCID(value)
	if err != nil {
		t.Fatalf("NewICCID() error = %v", err)
	}
	return iccid
}
