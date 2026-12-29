package lpa

import (
	"context"
	"testing"

	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/pkg/euicc"
)

func TestCardInfo(t *testing.T) {
	const eid = "89049032"
	card := &sgp22.EUICCInfo2{CardInfo2Fields: sgp22.CardInfo2Fields{SASAccreditationNumber: "2.4.0"}}
	card.Resources.FreeNonVolatileBytes = 1 << 32
	card.SigningKeyIDs = [][]byte{{1, 2, 3, 4}}
	info := cardInfo(eid, card)
	if info.EID != eid || info.FreeSpace != 1<<32 || info.SASUP != euicc.LookupSASUP(eid, "2.4.0") || len(info.Certificates) != 1 || info.Certificates[0] != euicc.LookupCertificateIssuer("01020304") {
		t.Fatalf("unexpected card info: %+v", info)
	}
}

func TestDeletionRequiresProfileSpecificApproval(t *testing.T) {
	id, err := sgp22.NewICCID("8944476500001224158")
	if err != nil {
		t.Fatal(err)
	}
	profile := &sgp22.ProfileInfo{ICCID: id}
	for _, ctx := range []context.Context{t.Context(), WithDeletionApproval(t.Context(), "another profile")} {
		if err := confirmDeletion(ctx, profile); err == nil {
			t.Fatal("accepted deletion without approval for the selected profile")
		}
	}
}
