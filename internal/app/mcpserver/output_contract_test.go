package mcpserver

import (
	"bytes"
	"encoding/json"
	"testing"

	appesim "github.com/damonto/sigmo/internal/app/esim"
	appeuicc "github.com/damonto/sigmo/internal/app/euicc"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
	appnetwork "github.com/damonto/sigmo/internal/app/network"
	"github.com/damonto/sigmo/internal/pkg/internet"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

func TestListOutputsEncodeEmptyCollectionsAsArrays(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{name: "authorized modems", value: modemsOutput{Modems: []authorizedModem{}}, want: `"modems":[]`},
		{name: "sim cards", value: simCardsOutput{SIMs: []appmodem.SlotResponse{}}, want: `"sims":[]`},
		{name: "secure elements", value: appeuicc.SEsResponse{SEs: []appeuicc.SEItemResponse{}}, want: `"ses":[]`},
		{name: "eSIM profiles", value: appesim.Inventory{SEs: []appesim.SecureElement{}}, want: `"ses":[]`},
		{name: "discovered profiles", value: discoveriesOutput{Profiles: []appesim.Discovery{}}, want: `"profiles":[]`},
		{name: "SMS", value: smsMessages(nil), want: `"messages":[]`},
		{name: "networks", value: networksOutput{Networks: []appnetwork.NetworkResponse{}}, want: `"networks":[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.value)
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}
			if !bytes.Contains(data, []byte(tt.want)) {
				t.Fatalf("JSON = %s, want collection %s", data, tt.want)
			}
		})
	}
}

func TestConnectionOutputNormalizesEmptyAddressLists(t *testing.T) {
	response := safeConnection(nil)
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	for _, field := range []string{`"ipv4Addresses":[]`, `"ipv6Addresses":[]`, `"dns":[]`, `"customDNS":[]`} {
		if !bytes.Contains(data, []byte(field)) {
			t.Errorf("JSON = %s, missing %s", data, field)
		}
	}
}

func TestConnectionOutputIncludesDualDialByteTotals(t *testing.T) {
	response := safeConnection(&internet.Connection{
		DualDial: &internet.DualDialStatus{Secondary: internet.DialPath{RXBytes: 12, TXBytes: 34}},
	})
	data, err := json.Marshal(response.DualDial)
	if err != nil {
		t.Fatal(err)
	}
	if response.DualDial == nil || response.DualDial.Secondary.RXBytes != 12 || response.DualDial.Secondary.TXBytes != 34 {
		t.Fatalf("missing secondary traffic totals in %s", data)
	}
	for _, key := range []string{`"rxBytesPerSecond"`, `"txBytesPerSecond"`} {
		if bytes.Contains(data, []byte(key)) {
			t.Errorf("unexpected per-path rate %s in %s", key, data)
		}
	}
}

func TestConnectionOutputExcludesPasswords(t *testing.T) {
	value := &internet.Connection{
		APNUsername: "apn-user", APNPassword: "apn-secret",
		SecondaryProfile: &internet.SecondaryAPNProfile{
			IPType: "ipv6", APNUsername: "second-user", APNAuth: "pap", APNPassword: "second-secret",
		},
		Proxy:     internet.ProxyStatus{Username: "proxy-user", Password: "proxy-secret"},
		CustomDNS: []string{"192.0.2.1"},
	}
	got := safeConnection(value)
	wantSecondary := internet.SecondaryAPNProfile{IPType: "ipv6", APNAuth: "pap", APNUsername: "second-user"}
	if got.SecondaryProfile == nil || *got.SecondaryProfile != wantSecondary {
		t.Fatal("secondary profile was not redacted correctly")
	}
	if got.APNPassword != "" || got.Proxy.Password != "" {
		t.Fatal("connection output includes credentials")
	}
	if got.APNUsername != "apn-user" || got.Proxy.Username != "proxy-user" || len(got.CustomDNS) != 1 || got.CustomDNS[0] != "192.0.2.1" {
		t.Fatal("connection output lost non-secret fields")
	}
	if value.APNPassword != "apn-secret" || value.Proxy.Password != "proxy-secret" || value.SecondaryProfile.APNPassword != "second-secret" {
		t.Fatal("conversion modified the original connection")
	}
}

func TestSMSMessagesPreserveHistory(t *testing.T) {
	got := smsMessages([]storage.Message{
		{ID: 2, ProfileID: "line", ConversationID: "thread", Text: "latest", Incoming: true},
		{ID: 1, Text: "earlier"},
	}).Messages
	if len(got) != 2 || got[0].ID != 2 || got[1].ID != 1 || got[0].ProfileID != "line" ||
		got[0].ConversationID != "thread" || !got[0].Incoming || got[0].Text != "latest" {
		t.Fatalf("SMS history = %+v", got)
	}
}
