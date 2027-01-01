package esimtransfer

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/damonto/ts43-go"

	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

type localTransferLease struct {
	transferDownloadClient
	reader   mmodem.CardReader
	eid      []byte
	checkErr error
	reads    int
}

func (l *localTransferLease) CheckProvisioning(context.Context) error { return l.checkErr }
func (l *localTransferLease) EID() ([]byte, error)                    { l.reads++; return l.eid, nil }
func (l *localTransferLease) Reader() mmodem.CardReader               { return l.reader }

func TestTransferCardPinsTransportAndIdentity(t *testing.T) {
	ctx := t.Context()
	l := &localTransferLease{reader: mmodem.CardReader{Slot: 2, Managed: true}, eid: make([]byte, 16), checkErr: mmodem.ErrProvisioningUnsupported}
	l.eid[0] = 0x89
	if _, err := ilpa.ReadCardIdentity(ctx, l); !errors.Is(err, mmodem.ErrProvisioningUnsupported) || l.reads != 0 {
		t.Fatalf("unsupported reader reached card, reads %d, error %v", l.reads, err)
	}
	l.checkErr = nil
	card, err := ilpa.ReadCardIdentity(ctx, l)
	if err != nil || card.Reader != l.reader || card.EID != "89"+strings.Repeat("0", 30) {
		t.Fatalf("got card %+v, error %v", card, err)
	}
	l.eid = l.eid[:15]
	if _, err := ilpa.ReadCardIdentity(ctx, l); err == nil {
		t.Fatal("short EID accepted")
	}
}

func TestTransferRejectsReplacedReaderOrCard(t *testing.T) {
	slot1 := mmodem.CardReader{Slot: 1}
	slot2 := mmodem.CardReader{Slot: 2}
	managed := mmodem.CardReader{Slot: 2, Managed: true}
	for _, tc := range []struct {
		name              string
		approved, current mmodem.CardReader
		eid               byte
	}{
		{"lease disagrees with modem", managed, managed, 0x89},
		{"same EID on another transport", managed, slot2, 0x89},
		{"same EID on another slot", slot1, slot2, 0x89},
		{"another EID on same slot", slot2, slot2, 0x88},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease := &localTransferLease{reader: tc.current, eid: bytes.Repeat([]byte{tc.eid}, 16)}
			active := &transferState{
				target:     &mmodem.Modem{PrimarySIMSlot: 2},
				targetCard: ilpa.CardIdentity{Reader: tc.approved, EID: strings.Repeat("89", 16)},
				openTarget: targetOpener(lease),
			}
			if _, err := active.acquireTarget(t.Context()); err == nil || !lease.closed {
				t.Fatalf("target validation: err=%v, closed=%v", err, lease.closed)
			}
			if tc.approved != slot2 {
				if _, err := mutationContext(t.Context(), active.target, active.targetCard); !errors.Is(err, mmodem.ErrSIMActivationChanged) {
					t.Fatalf("mutation on replacement reader: %v", err)
				}
			}
		})
	}
}

func TestTransferReopensTargetAfterCarrierWait(t *testing.T) {
	full := errors.New("target is full")
	const eid = "89898989898989898989898989898989"
	first := &localTransferLease{reader: mmodem.CardReader{Slot: 1}, eid: bytes.Repeat([]byte{0x89}, 16)}
	next := &localTransferLease{reader: first.reader, eid: first.eid}
	next.capacityErr = full
	leases := []*localTransferLease{first, next}
	active := &transferState{
		target: &mmodem.Modem{}, targetCard: ilpa.CardIdentity{Reader: first.reader, EID: eid},
		openTarget: func(context.Context) (targetProfileClient, error) {
			client := leases[0]
			leases = leases[1:]
			return client, nil
		},
	}
	client, err := active.acquireTarget(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	// A new lease must observe capacity changes before the source is touched.
	if _, err := active.acquireTarget(t.Context()); !errors.Is(err, full) || !first.closed || !next.closed {
		t.Fatalf("target validation: %v, closed=%v/%v", err, first.closed, next.closed)
	}
}

func TestSourceDeletionRequiresOriginalLiveTarget(t *testing.T) {
	const iccid = "8901000000000000001"
	sourceClosed := false
	l := &localTransferLease{reader: mmodem.CardReader{Slot: 1, Managed: true}, checkErr: mmodem.ErrReaderNotReady}
	active := &transferState{
		source:     &sourceConnection{simType: ts43.SIMTypeESIM, device: ts43.Device{ICCID: iccid}, release: func() { sourceClosed = true }},
		openTarget: targetOpener(l),
	}
	runner := &transferRunner{}
	start := startRequest{SourceType: SourceModem}
	event := ts43.SourceProfileDeletionEvent{ICCID: iccid}
	conn, done := transferSessionPeer(t, func(ctx context.Context, session *wsSession) error {
		_, err := runner.handleSourceProfileDeletion(ctx, session, active, start, &ts43.Result{}, event)
		return err
	})
	var prompt wsServerMessage
	if err := conn.ReadJSON(&prompt); err != nil {
		t.Fatal(err)
	}
	if prompt.Type != wsTypeSourceDeletion || prompt.ICCID != iccid {
		t.Fatalf("unexpected prompt: %+v", prompt)
	}
	accept := true
	if err := conn.WriteJSON(wsClientMessage{Type: wsTypeSourceDeletion, Accept: &accept}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, mmodem.ErrReaderNotReady) || sourceClosed || active.deletionStarted {
		t.Fatalf("stale target: error %v, source closed %v, deletion attempted %v", err, sourceClosed, active.deletionStarted)
	}
	// Invalid requests must fail before prompting or touching the source.
	for _, id := range []string{"", "8901000000000000002", iccid} {
		active.deletionStarted = id == iccid
		event.ICCID = id
		if _, err := runner.handleSourceProfileDeletion(t.Context(), nil, active, start, &ts43.Result{}, event); err == nil {
			t.Fatal("unapproved source deletion allowed")
		}
	}
}

func TestBoundAKARejectsReplacedActivation(t *testing.T) {
	m := &mmodem.Modem{SIM: &mmodem.SIM{Identifier: "8901000000000000001"}}
	other := &mmodem.Modem{SIM: &mmodem.SIM{Identifier: m.SIM.Identifier}}
	channel := &transferTestChannel{}
	usim := &boundUSIM{modem: m, activation: other.SIMIdentity(), reader: mmodem.CardReader{Slot: 1, Managed: true}, channel: channel}
	if _, err := usim.AuthenticateAKA(t.Context(), &ts43.AKARequest{}); !errors.Is(err, mmodem.ErrSIMActivationChanged) || channel.akaCalls != 0 {
		t.Fatalf("stale SIM authenticated, calls %d, error %v", channel.akaCalls, err)
	}
}

func TestPeerApprovalKeepsLocalTransferCard(t *testing.T) {
	selection := peerSelection{SourceType: SourceModem, SourceID: "modem", ProfileID: "se:8901"}
	profile, card, _, ok := catalogSelection(fakePeerCatalog(), selection)
	approval := peerApproval{selection: selection, profile: profile, card: card}
	if !ok || approval.start().sourceCard != (ilpa.CardIdentity{EID: strings.Repeat("1", 32), Reader: mmodem.CardReader{Slot: 1, Managed: true}}) {
		t.Fatal("approved source lost its transport or EID")
	}
	target := peerTarget{IMEI: "imei", EID: card.EID, reader: card.Reader}
	if !target.matches("imei", card) || target.matches("imei", ilpa.CardIdentity{EID: card.EID}) {
		t.Fatal("remote approval did not bind the local target reader")
	}
}

func TestOppositeTransferDoesNotWaitForTargetLease(t *testing.T) {
	broker := newPeerBroker(nil)
	release, err := broker.reserve(sourceLockKey(SourceModem, "busy-target"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	runner := newTransferRunner(Config{}, broker)
	start := startRequest{SEID: "default", SourceID: "busy-target", SourceType: SourceModem, ProfileID: "default:8901"}
	if err := runner.run(t.Context(), nil, &mmodem.Modem{EquipmentIdentifier: "other"}, start); err == nil {
		t.Fatal("second transfer allowed to claim an active target as source")
	}
}
