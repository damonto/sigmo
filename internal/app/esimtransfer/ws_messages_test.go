package esimtransfer

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestTransferMessageContract(t *testing.T) {
	// The same file is bundled for XCTest and imported by the Web protocol tests.
	data, err := os.ReadFile("../../../apps/ios/SigmoTests/Fixtures/esim_transfer.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string
		Valid   bool
		Message json.RawMessage
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			var message wsServerMessage
			if err := json.Unmarshal(test.Message, &message); err != nil {
				t.Fatal(err)
			}
			if message.valid() != test.Valid {
				t.Fatalf("unexpected validity for %s", test.Message)
			}
			if !test.Valid {
				return
			}
			// Check the producer's actual wire keys, required false values and omissions.
			wire, err := json.Marshal(message)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(wire, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(test.Message, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("wire message = %s, want %s", wire, test.Message)
			}
		})
	}
}

func TestRemoteCardServerMessageContract(t *testing.T) {
	// Native readers also exchange messages outside the shared Web transfer flow.
	for _, test := range []struct {
		name  string
		wire  string
		kind  wsMessageType
		valid bool
	}{
		{"ready", `{"type":"source_ready","version":1}`, wsTypeSourceReady, true},
		{"unknown version", `{"type":"source_ready","version":2}`, wsTypeSourceReady, false},
		{"empty profile list", `{"type":"profiles"}`, wsTypeProfiles, true},
		{"card request", `{"type":"card_request","card":{"id":"1","connectionId":"1","operation":"open"}}`, wsTypeCardRequest, true},
		{"missing card request", `{"type":"card_request"}`, wsTypeCardRequest, false},
		{"client reply", `{"type":"card_response","card":{"id":"1","connectionId":"1"}}`, wsTypeCardResponse, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var message wsServerMessage
			if err := json.Unmarshal([]byte(test.wire), &message); err != nil {
				t.Fatal(err)
			}
			if got := message.valid(); message.Type != test.kind || got != test.valid {
				t.Errorf("got type %q (valid %t), want %q (valid %t)", message.Type, got, test.kind, test.valid)
			}
		})
	}
}
