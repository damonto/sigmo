package lpa

import (
	"context"
	"errors"
	"testing"

	euicclpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/pkg/euicc"
	"github.com/damonto/sigmo/internal/pkg/modem"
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

func TestTransferCapacityReadsFreshCardCapabilities(t *testing.T) {
	card := &inventoryCard{freeSpace: 255, rspCapabilities: 0x80}
	lease := &Lease{reader: modem.CardReader{Slot: 1, Managed: true}, clientView: clientView{ctx: t.Context(), client: &euicclpa.Client{APDU: card}}}
	if err := lease.CheckProfileCapacity(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A card may have free bytes but no remaining ISD-P or receipt slots.
	card.rspCapabilities = 0x40
	if err := lease.CheckProfileCapacity(t.Context()); err == nil {
		t.Fatal("accepted a full target")
	}
	card.readErr = errInventoryCard
	if err := lease.CheckProfileCapacity(t.Context()); !errors.Is(err, errInventoryCard) {
		t.Fatalf("capacity probe lost error: %v", err)
	}
	lease.reader.Managed = false
	if err := lease.CheckProfileCapacity(t.Context()); err != nil || card.reads.info != 3 {
		t.Fatalf("ordinary reader received a managed capacity probe: %v, reads %d", err, card.reads.info)
	}
}

func TestDeletionRequiresProfileSpecificApproval(t *testing.T) {
	id, err := sgp22.NewICCID("8944476500001224158")
	if err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{t.Context(), WithDeletionApproval(t.Context(), "another profile")} {
		if err := confirmDeletion(ctx, id); err == nil {
			t.Fatal("accepted deletion without approval for the selected profile")
		}
	}
}
