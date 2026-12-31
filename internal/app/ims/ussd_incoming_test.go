package ims

import (
	"errors"
	"testing"
	"time"

	imsgo "github.com/damonto/ims-go"
	"github.com/damonto/ims-go/ims/ussd"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	pussd "github.com/damonto/sigmo/internal/pkg/ussd"
)

func TestIncomingUSSDPromptOwnership(t *testing.T) {
	c := newCoordinator(coordinatorConfig{})
	client := &imsgo.Client{}
	dialog := &imsgo.USSDSession{}
	ref := clientRef{sessionID: 1, client: client}
	target := mmodem.SIMIdentity{ICCID: "line"}
	other := mmodem.SIMIdentity{ICCID: "other"}
	c.sessions["modem"] = &sessionState{id: 1, client: client, profileID: target.ICCID, numberTarget: target}
	update := func(owner clientRef, text string, request bool) {
		c.recordIncomingUSSD("modem", owner, dialog, imsgo.USSDResult{HasMessage: true, Message: ussd.Message{Text: text, Request: request}, ReceivedAt: time.Now()})
	}
	update(ref, "balance", false)
	update(ref, "select", true)
	notices := c.ussdNotices("modem", target)
	if len(notices) != 2 || notices[0].ReplyAllowed || !notices[1].ReplyAllowed {
		t.Fatalf("notices: %+v", notices)
	}
	id := notices[1].ID
	if c.takeUSSDPrompt("modem", other, id) != nil || c.takeUSSDPrompt("modem", target, notices[0].ID) != nil {
		t.Fatal("wrong prompt accepted")
	}
	if c.takeUSSDPrompt("modem", target, id) != dialog || c.takeUSSDPrompt("modem", target, id) != nil {
		t.Fatal("prompt must be claimed exactly once")
	}
	c.restoreBusyUSSDPrompt("modem", target, id, dialog)
	if c.takeUSSDPrompt("modem", target, id) != dialog {
		t.Fatal("busy reply must leave the current prompt available for retry")
	}
	update(ref, "new input", true)
	newID := c.ussdNotices("modem", target)[2].ID
	if c.takeUSSDPrompt("modem", target, newID) != dialog {
		t.Fatal("new prompt was not available")
	}
	c.restoreBusyUSSDPrompt("modem", target, id, dialog)
	if c.takeUSSDPrompt("modem", target, newID) != nil {
		t.Fatal("old reply restored a different prompt")
	}
	c.recordIncomingUSSD("modem", ref, dialog, imsgo.USSDResult{Closed: true})
	c.restoreBusyUSSDPrompt("modem", target, newID, dialog)
	update(clientRef{sessionID: 2, client: client}, "stale", true)
	notices = c.ussdNotices("modem", target)
	if len(notices) != 3 || notices[2].Text != "new input" || notices[2].ReplyAllowed {
		t.Fatalf("closed prompt: %+v", notices)
	}
	if len(c.ussdNotices("modem", other)) != 0 {
		t.Fatal("notice crossed SIMs")
	}
	c.markDisconnected("modem", 1, client)
	if len(c.ussdNotices("modem", target)) != 0 {
		t.Fatal("notice survived disconnect")
	}
}

func TestNextUSSDDialogWaitsForFinalText(t *testing.T) {
	incoming := make(chan imsgo.IncomingUSSD, 1)
	incoming <- imsgo.IncomingUSSD{Message: ussd.Message{Text: "next prompt", Request: true}}
	results := make(chan imsgo.USSDResult, 1)
	results <- imsgo.USSDResult{Message: ussd.Message{Text: "previous balance", Final: true}, HasMessage: true, Closed: true}
	close(results)

	select {
	case <-nextUSSDDialog(incoming, results):
		t.Fatal("new dialog overtook the buffered final text")
	default:
	}
	if result := <-results; !result.Closed || result.Message.Text != "previous balance" {
		t.Fatalf("final result = %+v", result)
	}
	select {
	case next := <-nextUSSDDialog(incoming, nil):
		if next.Message.Text != "next prompt" {
			t.Fatalf("next message = %+v", next.Message)
		}
	default:
		t.Fatal("new prompt unavailable after the previous dialog ended")
	}
}

func TestUSSDNoticeExpiresWhenSameSIMReactivates(t *testing.T) {
	modem := &mmodem.Modem{EquipmentIdentifier: "modem", SIM: &mmodem.SIM{Identifier: "line"}}
	target := modem.SIMIdentity()
	access := newCoordinator(coordinatorConfig{})
	other := newCoordinator(coordinatorConfig{})
	connectivity := &Connectivity{wifiCalling: access, volte: other}
	client := &imsgo.Client{}
	dialog := &imsgo.USSDSession{}
	access.sessions["modem"] = &sessionState{id: 1, client: client, numberTarget: target, profileID: target.ICCID}
	access.recordIncomingUSSD("modem", clientRef{sessionID: 1, client: client}, dialog, imsgo.USSDResult{
		HasMessage: true, Message: ussd.Message{Request: true, Text: "choose"},
	})
	notices := connectivity.incomingUSSD(modem)
	if len(notices) != 1 || !notices[0].ReplyAllowed {
		t.Fatalf("initial notices = %+v", notices)
	}
	release, err := modem.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	modem.InvalidateSIMActivation()
	release()
	if got := connectivity.incomingUSSD(modem); len(got) != 0 {
		t.Fatalf("new activation inherited %+v", got)
	}
	if err := connectivity.respondUSSD(t.Context(), modem, notices[0].ID, "1"); !errors.Is(err, pussd.ErrSessionNotReady) {
		t.Fatalf("reply after reactivation = %v", err)
	}
}

func TestOutgoingUSSDReplyStaysWithSelectedClient(t *testing.T) {
	c := newCoordinator(coordinatorConfig{})
	old, current := &imsgo.Client{}, &imsgo.Client{}
	dialog := &imsgo.USSDSession{}
	c.sessions["modem"] = &sessionState{client: current, ussd: dialog}
	if got, err := c.ussdSession("modem", old); got != nil || !errors.Is(err, imsgo.ErrUSSDNotStarted) {
		t.Fatalf("replaced client resolved to %p, %v", got, err)
	}
	if got, err := c.ussdSession("modem", current); got != dialog || err != nil {
		t.Fatalf("current client resolved to %p, %v", got, err)
	}
}
