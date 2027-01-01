package esimtransfer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/sigmo/internal/app/websheet"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/ts43-go"
)

var testWSUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

func TestTransferRequiresHandshakeBeforeBrowsingProfiles(t *testing.T) {
	runner := transferRunner{peers: newPeerBroker(nil)}
	target := &mmodem.Modem{EquipmentIdentifier: "target"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := testWSUpgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		if err := runner.Serve(r.Context(), conn, target); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	conn := dialTestWebSocket(t, server.URL)
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(wsClientMessage{Type: wsTypeProfiles, SourceType: SourceClientCCID, SourceID: "reader"}); err != nil {
		t.Fatal(err)
	}
	var reply wsServerMessage
	if err := conn.ReadJSON(&reply); err != nil {
		t.Fatal(err)
	}
	if reply.Type != wsTypeError || reply.Message != "expected transfer start or source selection" {
		t.Fatalf("unexpected opening response: %+v", reply)
	}
}

func TestSourceProfileSupport(t *testing.T) {
	t.Parallel()
	carriers := testCarrierConfigs(t)

	tests := []struct {
		name   string
		option ProfileResponse
		wantOK bool
	}{
		{
			name:   "enabled esim with entitlement",
			option: esimOption(testProfile(sgp22.ProfileEnabled), "", carriers),
			wantOK: true,
		},
		{
			name:   "disabled esim with entitlement is transferable",
			option: esimOption(testProfile(sgp22.ProfileDisabled), "", carriers),
			wantOK: true,
		},
		{
			name: "physical sim with entitlement",
			option: physicalOption(ts43.Identity{
				ICCID: "8900000000000000000",
				MCC:   "204",
				MNC:   "08",
			}, carriers),
			wantOK: true,
		},
		{
			name:   "esim without entitlement is unsupported",
			option: esimOption(testUnsupportedProfile(), "", carriers),
		},
		{
			name: "physical sim without entitlement is unsupported",
			option: physicalOption(ts43.Identity{
				ICCID: "8900000000000000000",
				MCC:   "999",
				MNC:   "99",
			}, carriers),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.option.Supported != tt.wantOK {
				t.Fatalf("Supported = %v, want %v", tt.option.Supported, tt.wantOK)
			}
		})
	}
}

func TestValidateStartRequiresCCIDIMEI(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		start   startRequest
		wantErr error
	}{
		{
			name: "ccid requires source imei when transfer starts",
			start: startRequest{
				SEID:       "default",
				SourceType: SourceCCID,
				SourceID:   "reader-1",
				ProfileID:  "profile-1",
			},
			wantErr: ErrSourceIMEIRequired,
		},
		{
			name: "ccid with source imei",
			start: startRequest{
				SEID:       "default",
				SourceType: SourceCCID,
				SourceID:   "reader-1",
				ProfileID:  "profile-1",
				SourceIMEI: "123456789012345",
			},
		},
		{
			name: "modem source does not require extra imei input",
			start: startRequest{
				SEID:       "default",
				SourceType: SourceModem,
				SourceID:   "modem-1",
				ProfileID:  "profile-1",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateStart(tt.start)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("validateStart() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateTargetRejectsSourceTargetModem(t *testing.T) {
	t.Parallel()

	target := &mmodem.Modem{EquipmentIdentifier: "target-imei"}
	tests := []struct {
		name    string
		start   startRequest
		wantErr error
	}{
		{
			name:    "same modem source and target",
			start:   startRequest{SourceType: SourceModem, SourceID: "target-imei"},
			wantErr: ErrSourceIsTarget,
		},
		{
			name:  "different modem source",
			start: startRequest{SourceType: SourceModem, SourceID: "source-imei"},
		},
		{
			name:  "ccid source can target modem",
			start: startRequest{SourceType: SourceCCID, SourceID: "target-imei"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTarget(target, tt.start)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("validateTarget() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestModemName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		currentSettings settings.Settings
		modem           *mmodem.Modem
		want            string
	}{
		{
			name: "configured alias wins",
			currentSettings: settings.Settings{Modems: map[string]settings.Modem{
				"imei-1": {Alias: "Office"},
			}},
			modem: &mmodem.Modem{
				EquipmentIdentifier: "imei-1",
				Model:               "RM520N-GL",
			},
			want: "Office",
		},
		{
			name:            "model fallback matches modem overview",
			currentSettings: settings.Settings{},
			modem: &mmodem.Modem{
				EquipmentIdentifier: "imei-2",
				Manufacturer:        "Quectel",
				Model:               "RM520N-GL",
			},
			want: "RM520N-GL",
		},
		{
			name:            "empty model stays empty",
			currentSettings: settings.Settings{},
			modem: &mmodem.Modem{
				EquipmentIdentifier: "imei-3",
				Manufacturer:        "Quectel",
			},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := modemName(&tt.currentSettings, tt.modem); got != tt.want {
				t.Fatalf("modemName() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSourceConnectionCloseOnce(t *testing.T) {
	t.Parallel()

	calls := 0
	source := &sourceConnection{
		release: func() {
			calls++
		},
	}

	source.Close()
	source.Close()

	if calls != 1 {
		t.Fatalf("release calls = %d, want 1", calls)
	}
}

func TestTransferStateCloseAllowsMissingTargetLPA(t *testing.T) {
	t.Parallel()

	calls := 0
	active := &transferState{
		source: &sourceConnection{
			release: func() {
				calls++
			},
		},
	}

	active.Close()
	active.Close()

	if calls != 1 {
		t.Fatalf("source release calls = %d, want 1", calls)
	}
}

func TestWSSessionCancelCancelsContext(t *testing.T) {
	t.Parallel()

	done := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := testWSUpgrader.Upgrade(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		_ = newWSSession(ctx, conn, cancel)

		select {
		case <-ctx.Done():
			done <- nil
		case <-time.After(time.Second):
			done <- errors.New("transfer session did not cancel")
		}
	}))
	defer server.Close()

	conn := dialTestWebSocket(t, server.URL)
	if err := conn.WriteJSON(wsClientMessage{Type: wsTypeCancel}); err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestWSSessionWaitForStartStopsOnDisconnect(t *testing.T) {
	t.Parallel()

	done := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := testWSUpgrader.Upgrade(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		session := newWSSession(ctx, conn, cancel)
		_, err = session.waitMessage(ctx, session.startCh)
		if !errors.Is(err, context.Canceled) && !errors.Is(err, errSessionDisconnected) {
			done <- errors.New("waitMessage() did not report cancellation or disconnection")
			return
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			done <- errors.New("websocket disconnect did not cancel transfer context")
			return
		}
		done <- nil
	}))
	defer server.Close()

	conn := dialTestWebSocket(t, server.URL)
	if err := conn.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func dialTestWebSocket(t *testing.T, rawURL string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(rawURL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	return conn
}

func TestTS43SourceSIMType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		profileType ProfileType
		want        ts43.SIMType
	}{
		{name: "eSIM source", profileType: ProfileESIM, want: ts43.SIMTypeESIM},
		{name: "pSIM source", profileType: ProfilePhysical, want: ts43.SIMTypePSIM},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ts43SourceSIMType(tt.profileType); got != tt.want {
				t.Fatalf("ts43SourceSIMType() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTS43WebsheetResult(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		callback websheet.Callback
		want     ts43.WebsheetResult
		wantErr  bool
	}{
		{
			name: "activation code",
			callback: websheet.Callback{
				Event:          "profileReadyWithActivationCode",
				ActivationCode: "1$example.com$matching-id",
				ICCID:          "8901",
				IMEI:           "123456789012345",
			},
			want: ts43.WebsheetResult{
				Event: ts43.WebsheetEventProfileReadyWithActivationCode, ActivationCode: "1$example.com$matching-id",
				ICCID: "8901", IMEI: "123456789012345",
			},
		},
		{
			name:     "default SM-DP+ alias",
			callback: websheet.Callback{Event: "defaultSmdp", SMDPFQDN: "carrier.example", ICCID: "8901"},
			want:     ts43.WebsheetResult{Event: ts43.WebsheetEventProfileReadyWithDefaultSMDP, SMDPFQDN: "carrier.example", ICCID: "8901"},
		},
		{
			name: "finish transfer acquire configuration",
			callback: websheet.Callback{
				Event:      "finishFlow",
				NextAction: "AcquireConfiguration",
			},
			want: ts43.WebsheetResult{Event: ts43.WebsheetEventFinishFlow, NextAction: ts43.OperationAcquireConf},
		},
		{
			name:     "delete token",
			callback: websheet.Callback{Event: "deleteToken"},
			want:     ts43.WebsheetResult{Event: ts43.WebsheetEventDeleteToken},
		},
		{
			name:     "status",
			callback: websheet.Callback{Event: "checkProfileServiceStatus"},
			want:     ts43.WebsheetResult{Event: ts43.WebsheetEventCheckProfileServiceStatus},
		},
		{
			name:     "delete profile",
			callback: websheet.Callback{Event: "deleteProfileInUse", ICCID: "8901"},
			want:     ts43.WebsheetResult{Event: ts43.WebsheetEventDeleteProfileInUse, ICCID: "8901"},
		},
		{name: "missing activation code", callback: websheet.Callback{Event: "activation"}, wantErr: true},
		{name: "Wi-Fi calling dismissal", callback: websheet.Callback{Source: "vowifi", Event: "dismissFlow"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ts43WebsheetResult(tt.callback)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ts43WebsheetResult() error = %v", err)
			}
			if err == nil && *got != tt.want {
				t.Fatalf("ts43WebsheetResult() = %+v, want %+v", *got, tt.want)
			}
		})
	}
}

func testProfile(state sgp22.ProfileState) *sgp22.ProfileInfo {
	return &sgp22.ProfileInfo{
		ICCID:               sgp22.ICCID{0x98, 0x10},
		ProfileState:        state,
		ProfileNickname:     "Boost",
		ServiceProviderName: "Boost",
		ProfileOwner: sgp22.OperatorId{
			PLMN: []byte{0x02, 0xf8, 0x90},
			GID1: []byte{0x63, 0x32},
		},
	}
}

func testUnsupportedProfile() *sgp22.ProfileInfo {
	profile := testProfile(sgp22.ProfileEnabled)
	profile.ProfileOwner = sgp22.OperatorId{
		PLMN: []byte{0x99, 0xf9, 0x99},
	}
	return profile
}
