package wwan

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/dms"
	"github.com/damonto/wwan-go/qcom/idl/imsa"
	"github.com/damonto/wwan-go/qcom/idl/nas"
	"github.com/damonto/wwan-go/qcom/idl/uim"
	"github.com/damonto/wwan-go/qcom/idl/wds"
	qmitransport "github.com/damonto/wwan-go/qcom/qmi"
)

func TestDeviceMSISDNQMI(t *testing.T) {
	readErr := errors.New("DMS unavailable")
	tests := []struct {
		name    string
		client  *fakeQMIClient
		want    string
		wantErr error
	}{
		{name: "voice number", client: &fakeQMIClient{msisdn: dms.GetMsisdnResponse{VoiceNumber: " +15551234567 "}}, want: "+15551234567"},
		{name: "empty number", client: &fakeQMIClient{}},
		{name: "query error", client: &fakeQMIClient{msisdnErr: readErr}, wantErr: readErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			device := qmiSession{slot: 1, openClient: qmiClientOpener(t, 1, tt.client, nil)}
			got, err := device.MSISDN(t.Context())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("MSISDN() error = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("MSISDN() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("MSISDN() = %q, want %q", got, tt.want)
			}
			if slices.Contains(tt.client.calls, "close") {
				t.Fatal("client closed before QMI session Close")
			}
		})
	}
}

func TestEqualCATProfile(t *testing.T) {
	tests := []struct {
		name    string
		current []byte
		wanted  []byte
		want    bool
	}{
		{name: "exact", current: []byte{0x09, 0x00, 0x07}, wanted: []byte{0x09, 0x00, 0x07}, want: true},
		{name: "modem padding", current: []byte{0x09, 0x00, 0x07, 0x00, 0x00}, wanted: []byte{0x09, 0x00, 0x07}, want: true},
		{name: "caller padding", current: []byte{0x09, 0x00, 0x07}, wanted: []byte{0x09, 0x00, 0x07, 0x00}, want: true},
		{name: "capability differs", current: []byte{0x09, 0x00, 0x07}, wanted: []byte{0x09, 0x00, 0x05}},
		{name: "leading byte differs", current: []byte{0x00, 0x09}, wanted: []byte{0x09}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := equalCATProfile(tt.current, tt.wanted); got != tt.want {
				t.Fatalf("equalCATProfile() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestDeviceUpdateMSISDNQMI(t *testing.T) {
	client := &fakeQMIClient{fileAttributes: qcom.FileAttributes{RecordSize: 32}}
	device := qmiSession{slot: 1, openClient: qmiClientOpener(t, 1, client, nil)}
	if err := device.UpdateMSISDN(t.Context(), "+12345"); err != nil {
		t.Fatalf("UpdateMSISDN() error = %v", err)
	}
	if client.writeRecord.Record != 1 || client.writeRecord.File.Session != uim.SessionTypePrimaryGW || !bytes.Equal(client.writeRecord.File.Path, qmiMSISDNFile.Path) {
		t.Fatalf("WriteRecord request = %+v", client.writeRecord)
	}
	if len(client.writeRecord.Data) != 32 || client.writeRecord.Data[19] != 0x91 {
		t.Fatalf("MSISDN record = % X", client.writeRecord.Data)
	}
}

func TestDeviceVoLTEStatusQMI(t *testing.T) {
	errIMSA := errors.New("imsa rejected")
	tests := []struct {
		name    string
		status  imsa.GetRegistrationStatusResponse
		err     error
		want    VoLTEStatus
		wantErr error
	}{
		{
			name: "registration status takes precedence over legacy flag",
			status: imsa.GetRegistrationStatusResponse{
				IMSRegistered: new(uint8(1)),
				IMSRegStatus:  new(imsa.StatusNotRegistered),
			},
			want: VoLTEStatus{Known: true},
		},
		{
			name: "ims registered without volte",
			status: imsa.GetRegistrationStatusResponse{
				IMSRegStatus: new(imsa.StatusRegistered),
			},
			want: VoLTEStatus{Known: true, Occupied: true},
		},
		{
			name: "legacy registration flag",
			status: imsa.GetRegistrationStatusResponse{
				IMSRegistered: new(uint8(1)),
			},
			want: VoLTEStatus{Known: true, Occupied: true},
		},
		{
			name: "registration unknown",
			want: VoLTEStatus{},
		},
		{
			name:    "network unsupported",
			err:     qcom.QMIErrorNetworkUnsupported,
			wantErr: ErrUnsupported,
		},
		{
			name:    "device unsupported",
			err:     qcom.QMIErrorDeviceUnsupported,
			wantErr: ErrUnsupported,
		},
		{
			name:    "invalid service type",
			err:     qcom.QMIErrorInvalidServiceType,
			wantErr: ErrUnsupported,
		},
		{
			name:    "invalid command",
			err:     qcom.QMIErrorInvalidQMICommand,
			wantErr: ErrUnsupported,
		},
		{
			name:    "not supported",
			err:     qcom.QMIErrorNotSupported,
			wantErr: ErrUnsupported,
		},
		{
			name:    "wrapped not supported",
			err:     errors.Join(errors.New("read IMSA service"), qcom.QMIErrorNotSupported),
			wantErr: ErrUnsupported,
		},
		{
			name:    "query rejected",
			err:     errIMSA,
			wantErr: errIMSA,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeQMIClient{imsaStatus: tt.status, imsaStatusErr: tt.err}
			device := qmiSession{
				slot:       1,
				openClient: qmiClientOpener(t, 1, client, nil),
			}

			got, err := device.VoLTEStatus(t.Context())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("VoLTEStatus() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("VoLTEStatus() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("VoLTEStatus() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDevicePacketServiceStatusQMI(t *testing.T) {
	errNAS := errors.New("NAS rejected")
	tests := []struct {
		name    string
		serving nas.ServingSystemType
		err     error
		want    PacketServiceStatus
		wantErr error
	}{
		{
			name: "registered attached LTE",
			serving: nas.ServingSystemType{
				RegistrationState: nas.Registered,
				PsAttachState:     nas.PsAttached,
				RadioIf:           []nas.RadioIf{nas.RadioIfUMTS, nas.RadioIfLTE},
			},
			want: PacketServiceStatus{Registered: true, PSAttached: true, LTE: true},
		},
		{
			name: "registered detached LTE",
			serving: nas.ServingSystemType{
				RegistrationState: nas.Registered,
				PsAttachState:     nas.PsDetached,
				RadioIf:           []nas.RadioIf{nas.RadioIfLTE},
			},
			want: PacketServiceStatus{Registered: true, LTE: true},
		},
		{name: "NAS rejected", err: errNAS, wantErr: errNAS},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeQMIClient{nasServingSystem: tt.serving, nasServingSystemErr: tt.err}
			device := qmiSession{slot: 1, openClient: qmiClientOpener(t, 1, client, nil)}

			got, err := device.PacketServiceStatus(t.Context())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("PacketServiceStatus() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("PacketServiceStatus() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("PacketServiceStatus() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDeviceNetworkSelectionQMI(t *testing.T) {
	errNAS := errors.New("NAS rejected")
	tests := []struct {
		name      string
		selection nas.GetSystemSelectionPreferenceResponse
		err       error
		want      NetworkSelection
		wantErr   error
	}{
		{
			name: "automatic",
			selection: nas.GetSystemSelectionPreferenceResponse{
				NetSelPref: new(nas.NetSelPrefAutomatic),
			},
			want: NetworkSelection{Mode: NetworkSelectionAutomatic},
		},
		{
			name: "manual with PLMN",
			selection: nas.GetSystemSelectionPreferenceResponse{
				NetSelPref:       new(nas.NetSelPrefManual),
				ManualNetSelPLMN: &nas.MNCPCSDigitIncludeStatusType{MCC: 460, MNC: 1},
			},
			want: NetworkSelection{Mode: NetworkSelectionManual, OperatorID: "46001"},
		},
		{
			name: "manual with three digit MNC",
			selection: nas.GetSystemSelectionPreferenceResponse{
				NetSelPref:       new(nas.NetSelPrefManual),
				ManualNetSelPLMN: &nas.MNCPCSDigitIncludeStatusType{MCC: 460, MNC: 1, MNCIncludesPCSDigit: 1},
			},
			want: NetworkSelection{Mode: NetworkSelectionManual, OperatorID: "460001"},
		},
		{
			name: "manual without PLMN",
			selection: nas.GetSystemSelectionPreferenceResponse{
				NetSelPref: new(nas.NetSelPrefManual),
			},
			want: NetworkSelection{Mode: NetworkSelectionManual},
		},
		{name: "selection TLV missing", wantErr: ErrUnsupported},
		{name: "command unsupported", err: qcom.QMIErrorNotSupported, wantErr: ErrUnsupported},
		{name: "NAS rejected", err: errNAS, wantErr: errNAS},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeQMIClient{selection: tt.selection, selectionErr: tt.err}
			device := qmiSession{slot: 1, openClient: qmiClientOpener(t, 1, client, nil)}

			got, err := device.NetworkSelection(t.Context())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("NetworkSelection() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NetworkSelection() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("NetworkSelection() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestQMISessionUSIMUsesConfiguredQCOMOpener(t *testing.T) {
	openErr := errors.New("open rejected")
	tests := []struct {
		name string
		run  func(*qmiSession) error
	}{
		{
			name: "USIM",
			run: func(device *qmiSession) error {
				_, err := device.USIM(t.Context())
				return err
			},
		},
		{
			name: "USIM with CAT",
			run: func(device *qmiSession) error {
				_, err := device.USIMWithCAT(t.Context(), CATProfile{})
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			openCalls := 0
			var gotSlot uint8
			device := newQMISessionWithQCOMOpener(Config{
				PortType: PortTypeQMI,
				Device:   "/dev/cdc-wdm0",
				Slot:     2,
				IMEI:     "123456789012345",
			}, func(_ context.Context, slot uint8) (*qcom.Client, error) {
				openCalls++
				gotSlot = slot
				return nil, openErr
			})

			if err := tt.run(device); !errors.Is(err, openErr) {
				t.Fatalf("USIM operation error = %v, want %v", err, openErr)
			}
			if openCalls != 1 {
				t.Fatalf("open calls = %d, want 1", openCalls)
			}
			if gotSlot != 2 {
				t.Fatalf("open slot = %d, want 2", gotSlot)
			}
		})
	}
}

func TestQMISessionRejectsUSIMAfterClose(t *testing.T) {
	tests := []struct {
		name string
		run  func(*qmiSession) error
	}{
		{
			name: "USIM",
			run: func(session *qmiSession) error {
				_, err := session.USIM(t.Context())
				return err
			},
		},
		{
			name: "USIM with CAT",
			run: func(session *qmiSession) error {
				_, err := session.USIMWithCAT(t.Context(), CATProfile{})
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			openCalls := 0
			session := newQMISessionWithQCOMOpener(testQMIConfig(1), func(context.Context, uint8) (*qcom.Client, error) {
				openCalls++
				return nil, errors.New("unexpected QMI client open")
			})
			if err := session.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}
			if err := tt.run(session); !errors.Is(err, wwanmodem.ErrClosed) {
				t.Fatalf("USIM operation error = %v, want %v", err, wwanmodem.ErrClosed)
			}
			if openCalls != 0 {
				t.Fatalf("QMI client open calls = %d, want 0", openCalls)
			}
		})
	}
}

func TestOpenSessionReusesQMIClientUntilClose(t *testing.T) {
	client := &fakeQMIClient{nasServingSystem: nas.ServingSystemType{
		RegistrationState: nas.Registered,
		PsAttachState:     nas.PsAttached,
		RadioIf:           []nas.RadioIf{nas.RadioIfLTE},
	}}
	session, err := OpenSession(Config{PortType: PortTypeQMI, Device: "/dev/cdc-wdm0", Slot: 1})
	if err != nil {
		t.Fatalf("OpenSession() error = %v", err)
	}
	backend := session.backend.(*qmiSession)
	openCalls := 0
	backend.openClient = func(context.Context, uint8) (qmiClient, error) {
		openCalls++
		return client, nil
	}

	for range 2 {
		if _, err := session.PacketServiceStatus(t.Context()); err != nil {
			t.Fatalf("PacketServiceStatus() error = %v", err)
		}
	}
	if openCalls != 1 {
		t.Fatalf("open calls = %d, want 1", openCalls)
	}
	if slices.Contains(client.calls, "close") {
		t.Fatal("client closed before session Close")
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	if closeCalls := countCalls(client.calls, "close"); closeCalls != 1 {
		t.Fatalf("client close calls = %d, want 1", closeCalls)
	}
	if _, err := session.PacketServiceStatus(t.Context()); err == nil {
		t.Fatal("PacketServiceStatus() after Close error = nil, want error")
	}
}

func TestOpenSessionReopensQMIClientAfterTerminalError(t *testing.T) {
	transportErr := &qmitransport.TransportError{Err: errors.New("transport disconnected")}
	first := &fakeQMIClient{nasServingSystemErr: transportErr}
	second := &fakeQMIClient{nasServingSystem: nas.ServingSystemType{
		RegistrationState: nas.Registered,
		PsAttachState:     nas.PsAttached,
		RadioIf:           []nas.RadioIf{nas.RadioIfLTE},
	}}
	session, err := OpenSession(Config{PortType: PortTypeQMI, Device: "/dev/cdc-wdm0", Slot: 1})
	if err != nil {
		t.Fatalf("OpenSession() error = %v", err)
	}
	backend := session.backend.(*qmiSession)
	clients := []qmiClient{first, second}
	openCalls := 0
	backend.openClient = func(context.Context, uint8) (qmiClient, error) {
		client := clients[min(openCalls, len(clients)-1)]
		openCalls++
		return client, nil
	}

	if _, err := session.PacketServiceStatus(t.Context()); !errors.Is(err, transportErr) {
		t.Fatalf("PacketServiceStatus(first) error = %v, want %v", err, transportErr)
	}
	if closeCalls := countCalls(first.calls, "close"); closeCalls != 1 {
		t.Fatalf("first client close calls = %d, want 1", closeCalls)
	}
	status, err := session.PacketServiceStatus(t.Context())
	if err != nil {
		t.Fatalf("PacketServiceStatus(second) error = %v", err)
	}
	if !status.Registered || !status.PSAttached || !status.LTE {
		t.Fatalf("PacketServiceStatus(second) = %+v, want registered attached LTE", status)
	}
	if openCalls != 2 {
		t.Fatalf("open calls = %d, want 2", openCalls)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if closeCalls := countCalls(second.calls, "close"); closeCalls != 1 {
		t.Fatalf("second client close calls = %d, want 1", closeCalls)
	}
}

func countCalls(calls []string, want string) int {
	count := 0
	for _, call := range calls {
		if call == want {
			count++
		}
	}
	return count
}

func TestDeviceIMSProfileQMI(t *testing.T) {
	errSettings := errors.New("profile settings rejected")
	tests := []struct {
		name            string
		profiles        []wds.ProfileInfoType
		profileSettings map[uint8]wds.GetProfileSettingsResponse
		settingsErr     error
		want            IMSProfile
		wantErr         bool
	}{
		{
			name: "selects IMS profile",
			profiles: []wds.ProfileInfoType{
				{ProfileType: wds.ProfileType3GPP, ProfileIndex: 1},
				{ProfileType: wds.ProfileType3GPP, ProfileIndex: 2},
			},
			profileSettings: map[uint8]wds.GetProfileSettingsResponse{
				1: {APNName: new("internet"), ImCnFlag: new(uint8(1))},
				2: {APNName: new("ims"), PDPType: new(wds.PDPTypePDPIPv6), ImCnFlag: new(uint8(1))},
			},
			want: IMSProfile{Index: 2, PDNType: "ipv6"},
		},
		{
			name:     "selects IPv4 IMS profile",
			profiles: []wds.ProfileInfoType{{ProfileType: wds.ProfileType3GPP, ProfileIndex: 3}},
			profileSettings: map[uint8]wds.GetProfileSettingsResponse{
				3: {APNName: new(" IMS "), PDPType: new(wds.PDPTypePDPIPv4), ImCnFlag: new(uint8(1))},
			},
			want: IMSProfile{Index: 3, PDNType: "ipv4"},
		},
		{
			name:     "selects dual-stack IMS profile",
			profiles: []wds.ProfileInfoType{{ProfileType: wds.ProfileType3GPP, ProfileIndex: 4}},
			profileSettings: map[uint8]wds.GetProfileSettingsResponse{
				4: {APNName: new("ims"), PDPType: new(wds.PDPTypePDPIpv4v6)},
			},
			want: IMSProfile{Index: 4, PDNType: "ipv4v6"},
		},
		{
			name:     "selects IMS profile without optional metadata",
			profiles: []wds.ProfileInfoType{{ProfileType: wds.ProfileType3GPP, ProfileIndex: 2}},
			profileSettings: map[uint8]wds.GetProfileSettingsResponse{
				2: {APNName: new("ims")},
			},
			want: IMSProfile{Index: 2},
		},
		{
			name:        "profile settings rejected",
			profiles:    []wds.ProfileInfoType{{ProfileType: wds.ProfileType3GPP, ProfileIndex: 2}},
			settingsErr: errSettings,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeQMIClient{
				wdsProfiles:        tt.profiles,
				wdsProfileSettings: tt.profileSettings,
				wdsSettingsErr:     tt.settingsErr,
			}
			device := qmiSession{slot: 1, openClient: qmiClientOpener(t, 1, client, nil)}

			got, err := device.IMSProfile(t.Context())
			if tt.wantErr {
				if err == nil {
					t.Fatal("IMSProfile() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("IMSProfile() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("IMSProfile() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDeviceIMSSTestModeQMI(t *testing.T) {
	errTestMode := errors.New("test mode rejected")
	tests := []struct {
		name    string
		enabled bool
		err     error
		wantErr error
	}{
		{name: "disabled"},
		{name: "enabled", enabled: true},
		{name: "service unavailable", err: qcom.QMIErrorInvalidServiceType, wantErr: ErrUnsupported},
		{name: "command unsupported", err: qcom.QMIErrorNotSupported, wantErr: ErrUnsupported},
		{name: "query rejected", err: errTestMode, wantErr: errTestMode},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeQMIClient{imssTestMode: tt.enabled, imssTestModeErr: tt.err}
			device := qmiSession{slot: 1, openClient: qmiClientOpener(t, 1, client, nil)}

			got, err := device.IMSSTestMode(t.Context())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("IMSSTestMode() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("IMSSTestMode() error = %v", err)
			}
			if got != tt.enabled {
				t.Fatalf("IMSSTestMode() = %v, want %v", got, tt.enabled)
			}
			if !slices.Equal(client.calls, []string{"imss-test-mode"}) {
				t.Fatalf("calls = %v, want query", client.calls)
			}
		})
	}
}

func TestDeviceSetIMSSTestModeQMI(t *testing.T) {
	errTestMode := errors.New("set test mode rejected")
	tests := []struct {
		name    string
		enabled bool
		err     error
		wantErr error
	}{
		{name: "disable"},
		{name: "enable", enabled: true},
		{name: "service unavailable", err: qcom.QMIErrorInvalidServiceType, wantErr: ErrUnsupported},
		{name: "command unsupported", err: qcom.QMIErrorNotSupported, wantErr: ErrUnsupported},
		{name: "set rejected", enabled: true, err: errTestMode, wantErr: errTestMode},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeQMIClient{setIMSSTestModeErr: tt.err}
			device := qmiSession{slot: 1, openClient: qmiClientOpener(t, 1, client, nil)}

			err := device.SetIMSSTestMode(t.Context(), tt.enabled)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("SetIMSSTestMode() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("SetIMSSTestMode() error = %v", err)
			}
			if client.setIMSSTestMode != tt.enabled {
				t.Fatalf("SetIMSSTestMode() enabled = %v, want %v", client.setIMSSTestMode, tt.enabled)
			}
			if !slices.Equal(client.calls, []string{"set-imss-test-mode"}) {
				t.Fatalf("calls = %v, want set", client.calls)
			}
		})
	}
}

func TestOpenSessionRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr error
	}{
		{name: "missing device", cfg: Config{PortType: PortTypeQMI, Slot: 1}, wantErr: errDeviceRequired},
		{name: "missing slot", cfg: Config{PortType: PortTypeQMI, Device: "/dev/cdc-wdm0"}},
		{name: "slot out of range", cfg: Config{PortType: PortTypeQMI, Device: "/dev/cdc-wdm0", Slot: 6}},
		{name: "unsupported port", cfg: Config{Device: "/dev/cdc-wdm0", Slot: 1}, wantErr: ErrUnsupported},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			device, err := OpenSession(tt.cfg)
			if err == nil {
				t.Fatal("OpenSession() error = nil, want error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("OpenSession() error = %v, want %v", err, tt.wantErr)
			}
			if device != nil {
				t.Fatalf("OpenSession() device = %v, want nil", device)
			}
		})
	}
}

func TestDeviceSlot(t *testing.T) {
	tests := []struct {
		name    string
		slot    uint8
		wantErr bool
	}{
		{name: "reject missing slot", wantErr: true},
		{name: "accept configured slot", slot: 2},
		{name: "reject unsupported slot", slot: 6, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateSIMSlot(tt.slot)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateSIMSlot() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestQMIDeviceSIMState(t *testing.T) {
	const iccid = "8986000000000000000"
	errICCID := errors.New("ICCID unavailable")
	errCardStatus := errors.New("card status rejected")
	rawICCID := []byte{0x98, 0x68, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xF0}
	rawOtherICCID := []byte{0x98, 0x68, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xF1}
	tests := []struct {
		name      string
		target    Target
		openSlot  uint8
		client    *fakeQMIClient
		want      SIMState
		wantFile  qcom.File
		wantCalls []string
		wantErr   error
	}{
		{
			name:     "matching ready sim",
			target:   Target{Slot: 1, ICCID: " " + iccid + " "},
			openSlot: 1,
			client: &fakeQMIClient{
				transparentData: rawICCID,
				cardStatus:      qmiTestCardStatus(uim.AppStateReady, uim.PersoStateReady, []byte{0x01}),
			},
			want: SIMState{
				Supported:   true,
				Matches:     true,
				Recoverable: true,
				Ready:       true,
				ICCID:       iccid,
				Slot:        1,
			},
			wantFile:  qcom.File{Session: uim.SessionTypeCardOnSlot1, Path: qmiICCIDFilePath},
			wantCalls: []string{"card-status", "read-transparent"},
		},
		{
			name:     "matching ready sim with trailing target padding",
			target:   Target{Slot: 1, ICCID: iccid + "f"},
			openSlot: 1,
			client: &fakeQMIClient{
				transparentData: rawICCID,
				cardStatus:      qmiTestCardStatus(uim.AppStateReady, uim.PersoStateReady, []byte{0x01}),
			},
			want: SIMState{
				Supported:   true,
				Matches:     true,
				Recoverable: true,
				Ready:       true,
				ICCID:       iccid,
				Slot:        1,
			},
			wantFile:  qcom.File{Session: uim.SessionTypeCardOnSlot1, Path: qmiICCIDFilePath},
			wantCalls: []string{"card-status", "read-transparent"},
		},
		{
			name:     "matching ready second slot",
			target:   Target{Slot: 2, ICCID: iccid},
			openSlot: 2,
			client: &fakeQMIClient{
				transparentData: rawICCID,
				cardStatus:      qmiTestCardStatusForSlot(2, uim.AppStateReady, uim.PersoStateReady, []byte{0x01}),
			},
			want: SIMState{
				Supported:   true,
				Matches:     true,
				Recoverable: true,
				Ready:       true,
				ICCID:       iccid,
				Slot:        2,
			},
			wantFile:  qcom.File{Session: uim.SessionTypeCardOnSlot2, Path: qmiICCIDFilePath},
			wantCalls: []string{"card-status", "read-transparent"},
		},
		{
			name:     "reports ICCID mismatch",
			target:   Target{Slot: 1, ICCID: iccid},
			openSlot: 1,
			client: &fakeQMIClient{
				transparentData: rawOtherICCID,
				cardStatus:      qmiTestCardStatus(uim.AppStateReady, uim.PersoStateReady, []byte{0x01}),
			},
			want: SIMState{
				Supported:     true,
				Recoverable:   true,
				Ready:         true,
				ICCIDMismatch: true,
				ICCID:         "8986000000000000001",
				Slot:          1,
			},
			wantFile:  qcom.File{Session: uim.SessionTypeCardOnSlot1, Path: qmiICCIDFilePath},
			wantCalls: []string{"card-status", "read-transparent"},
		},
		{
			name:      "returns card status error",
			target:    Target{Slot: 1},
			openSlot:  1,
			client:    &fakeQMIClient{cardStatusErr: errCardStatus},
			want:      SIMState{Supported: true, Slot: 1},
			wantCalls: []string{"card-status"},
			wantErr:   errCardStatus,
		},
		{
			name:     "returns ICCID error",
			target:   Target{Slot: 1, ICCID: iccid},
			openSlot: 1,
			client: &fakeQMIClient{
				transparentErr: errICCID,
				cardStatus:     qmiTestCardStatus(uim.AppStateReady, uim.PersoStateReady, []byte{0x01}),
			},
			want:      SIMState{Supported: true, Recoverable: true, Ready: true, Slot: 1},
			wantFile:  qcom.File{Session: uim.SessionTypeCardOnSlot1, Path: qmiICCIDFilePath},
			wantCalls: []string{"card-status", "read-transparent"},
			wantErr:   errICCID,
		},
		{
			name:      "waits for USIM application",
			target:    Target{Slot: 1, ICCID: iccid},
			openSlot:  1,
			client:    &fakeQMIClient{transparentData: rawICCID, cardStatus: qmiTestCardStatus(uim.AppStateDetected, uim.PersoStateReady, nil)},
			want:      SIMState{Supported: true, Recoverable: true, Slot: 1},
			wantCalls: []string{"card-status"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			device := qmiSession{
				slot:       1,
				openClient: qmiClientOpener(t, tt.openSlot, tt.client, nil),
			}

			got, err := device.SIMState(t.Context(), tt.target)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("SIMState() error = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("SIMState() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("SIMState() = %+v, want %+v", got, tt.want)
			}
			if !slices.Equal(tt.client.calls, tt.wantCalls) {
				t.Fatalf("client calls = %v, want %v", tt.client.calls, tt.wantCalls)
			}
			if slices.Contains(tt.wantCalls, "read-transparent") {
				if tt.client.transparentRead.File.Session != tt.wantFile.Session ||
					!bytes.Equal(tt.client.transparentRead.File.Path, tt.wantFile.Path) ||
					tt.client.transparentRead.Length != qmiICCIDFileSize {
					t.Fatalf("transparent read = %+v, want EF_ICCID", tt.client.transparentRead)
				}
			}
		})
	}
}

func TestQMIDeviceActivateProvisioningIfSIMMissing(t *testing.T) {
	aid := []byte{0xA0, 0x00, 0x00, 0x00, 0x87, 0x10, 0x02}
	errCardStatus := errors.New("card status rejected")
	errProvisioning := errors.New("session rejected")
	tests := []struct {
		name      string
		cfg       Config
		client    *fakeQMIClient
		wantCalls []string
		wantReq   uim.ChangeProvisioningSessionRequest
		wantErr   error
		wantText  string
	}{
		{
			name: "skips ready usim application",
			cfg:  testQMIConfig(1),
			client: &fakeQMIClient{
				cardStatus: qmiTestCardStatus(uim.AppStateReady, uim.PersoStateReady, aid),
			},
			wantCalls: []string{"card-status"},
		},
		{
			name: "activates primary provisioning session",
			cfg:  testQMIConfig(2),
			client: &fakeQMIClient{
				cardStatus: qmiTestCardStatusForSlot(2, uim.AppStateReady, uim.PersoStateInProgress, aid),
			},
			wantCalls: []string{"card-status", "change-provisioning:2"},
			wantReq: uim.ChangeProvisioningSessionRequest{
				SessionChange:          uim.SessionChangeType{SessionType: uim.SessionTypePrimaryGW, Activate: 1},
				ApplicationInformation: &uim.ApplicationInformationType{Slot: uim.Slot2, AID: aid},
			},
		},
		{
			name:      "returns card status error",
			cfg:       testQMIConfig(1),
			client:    &fakeQMIClient{cardStatusErr: errCardStatus},
			wantCalls: []string{"card-status"},
			wantErr:   errCardStatus,
		},
		{
			name: "returns empty aid error",
			cfg:  testQMIConfig(1),
			client: &fakeQMIClient{
				cardStatus: qmiTestCardStatus(uim.AppStateReady, uim.PersoStateInProgress, nil),
			},
			wantCalls: []string{"card-status"},
			wantText:  "AID is empty",
		},
		{
			name: "returns provisioning error",
			cfg:  testQMIConfig(1),
			client: &fakeQMIClient{
				cardStatus:      qmiTestCardStatus(uim.AppStateReady, uim.PersoStateInProgress, aid),
				provisioningErr: errProvisioning,
			},
			wantCalls: []string{"card-status", "change-provisioning:1"},
			wantErr:   errProvisioning,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			slot := qmiTestSlot(tt.cfg)
			device := qmiSession{
				slot:       slot,
				imei:       tt.cfg.IMEI,
				openClient: qmiClientOpener(t, slot, tt.client, nil),
			}
			err := device.ActivateProvisioningIfSIMMissing(t.Context())
			if tt.wantErr != nil && err == nil {
				t.Fatalf("ActivateProvisioningIfSIMMissing() error = nil, want %v", tt.wantErr)
			}
			if tt.wantText != "" && (err == nil || !strings.Contains(err.Error(), tt.wantText)) {
				t.Fatalf("ActivateProvisioningIfSIMMissing() error = %v, want text %q", err, tt.wantText)
			}
			if tt.wantErr == nil && tt.wantText == "" && err != nil {
				t.Fatalf("ActivateProvisioningIfSIMMissing() error = %v", err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("ActivateProvisioningIfSIMMissing() error = %v, want %v", err, tt.wantErr)
			}
			if !slices.Equal(tt.client.calls, tt.wantCalls) {
				t.Fatalf("client calls = %v, want %v", tt.client.calls, tt.wantCalls)
			}
			if tt.wantReq.ApplicationInformation != nil && !qmiChangeProvisioningRequestEqual(tt.client.changeReq, tt.wantReq) {
				t.Fatalf("ChangeProvisioningSession() request = %+v, want %+v", tt.client.changeReq, tt.wantReq)
			}
		})
	}
}

func TestDecodeQMIICCID(t *testing.T) {
	tests := []struct {
		name    string
		raw     []byte
		want    string
		wantErr bool
	}{
		{
			name: "swapped bcd",
			raw:  []byte{0x98, 0x68, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xF0},
			want: "8986000000000000000",
		},
		{
			name: "preserves non-decimal bcd",
			raw:  []byte{0x9A},
			want: "A9",
		},
		{
			name:    "empty",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodeQMIICCID(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatal("decodeQMIICCID() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeQMIICCID() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("decodeQMIICCID() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWatchQMIRefreshFallbacks(t *testing.T) {
	cardErr := errors.New("card session registration unsupported")
	primaryErr := errors.New("primary GW registration unsupported")
	tests := []struct {
		name             string
		allErrs          []error
		filesErr         error
		wantRegistration string
		wantSessions     []uim.SessionType
		wantFiles        bool
		wantErr          error
	}{
		{
			name:             "card session",
			wantRegistration: "card-session-all",
			wantSessions:     []uim.SessionType{uim.SessionTypeCardOnSlot1},
		},
		{
			name:             "primary GW",
			allErrs:          []error{cardErr},
			wantRegistration: "primary-gw-all",
			wantSessions:     []uim.SessionType{uim.SessionTypeCardOnSlot1, uim.SessionTypePrimaryGW},
		},
		{
			name:             "ICCID and IMSI files",
			allErrs:          []error{cardErr, primaryErr},
			wantRegistration: "primary-gw-files",
			wantSessions:     []uim.SessionType{uim.SessionTypeCardOnSlot1, uim.SessionTypePrimaryGW},
			wantFiles:        true,
		},
		{
			name:         "unsupported",
			allErrs:      []error{qcom.QMIErrorNotSupported, qcom.QMIErrorInvalidQMICommand},
			filesErr:     qcom.QMIErrorDeviceUnsupported,
			wantSessions: []uim.SessionType{uim.SessionTypeCardOnSlot1, uim.SessionTypePrimaryGW},
			wantFiles:    true,
			wantErr:      ErrUnsupported,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream := make(chan qcom.RefreshEvent)
			client := &fakeQMIRefreshClient{stream: stream, allErrs: slices.Clone(tt.allErrs), filesErr: tt.filesErr}
			got, registration, err := watchQMIRefresh(t.Context(), client, 1)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("watchQMIRefresh() error = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("watchQMIRefresh() error = %v", err)
			}
			if tt.wantErr == nil && (got != stream || registration != tt.wantRegistration) {
				t.Fatalf("watchQMIRefresh() = (%p, %q), want (%p, %q)", got, registration, stream, tt.wantRegistration)
			}
			if !slices.Equal(client.allSessions, tt.wantSessions) {
				t.Fatalf("refresh-all sessions = %v, want %v", client.allSessions, tt.wantSessions)
			}
			if tt.wantFiles {
				if client.filesReq.Session != uim.SessionTypePrimaryGW || len(client.filesReq.Files) != 2 {
					t.Fatalf("refresh files request = %+v, want primary GW ICCID and IMSI", client.filesReq)
				}
			} else if len(client.filesReq.Files) != 0 {
				t.Fatalf("refresh files request = %+v, want none", client.filesReq)
			}
		})
	}
}

func TestWatchSIMRefreshStopsWithIdleStream(t *testing.T) {
	stream := make(chan qcom.RefreshEvent)
	defer close(stream)
	client := &fakeQMIClientWithRefresh{
		fakeQMIClient:        &fakeQMIClient{},
		fakeQMIRefreshClient: &fakeQMIRefreshClient{stream: stream},
	}
	device := &qmiSession{slot: 1, clients: map[uint8]qmiClient{1: client}}
	defer device.Close()
	ctx, cancel := context.WithCancel(t.Context())
	events, err := device.WatchSIMRefresh(ctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("idle stream emitted an event")
		}
	case <-time.After(time.Second):
		t.Fatal("refresh stream did not close on cancellation")
	}
}

func TestSessionCloseStopsBlockedRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stream := make(chan qcom.RefreshEvent)
		defer close(stream)
		client := &fakeQMIClientWithRefresh{
			fakeQMIClient:        &fakeQMIClient{},
			fakeQMIRefreshClient: &fakeQMIRefreshClient{stream: stream},
		}
		device := &qmiSession{slot: 1, clients: map[uint8]qmiClient{1: client}}
		events, err := device.WatchSIMRefresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// Leave the consumer idle with one event waiting for buffer space.
		for i := 0; i <= cap(events); i++ {
			stream <- qcom.RefreshEvent{}
		}
		synctest.Wait()
		if err := device.Close(); err != nil {
			t.Fatal(err)
		}
		for range cap(events) {
			<-events
		}
		select {
		case _, ok := <-events:
			if ok {
				t.Fatal("delivered a pending event after session close")
			}
		default:
			t.Fatal("session returned before the refresh watcher stopped")
		}
	})
}

func TestWatchSIMRefreshReopensClientAfterReset(t *testing.T) {
	rawEvents := make(chan qcom.RefreshEvent, 1)
	first := &fakeQMIClientWithRefresh{
		fakeQMIClient: &fakeQMIClient{},
		fakeQMIRefreshClient: &fakeQMIRefreshClient{
			stream: rawEvents,
		},
	}
	second := &fakeQMIClient{
		cardStatus:      qmiTestCardStatus(uim.AppStateReady, uim.PersoStateReady, []byte{0x01}),
		transparentData: []byte{0x98, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xF1},
	}
	clients := []qmiClient{first, second}
	openCalls := 0
	device := &qmiSession{slot: 1}
	device.openClient = func(context.Context, uint8) (qmiClient, error) {
		client := clients[min(openCalls, len(clients)-1)]
		openCalls++
		return client, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, err := device.WatchSIMRefresh(ctx)
	if err != nil {
		t.Fatalf("WatchSIMRefresh() error = %v", err)
	}
	rawEvents <- qcom.RefreshEvent{Stage: uim.RefreshStageEndWithSuccess, Mode: uim.RefreshModeReset}
	event, ok := <-events
	if !ok || event.Stage != SIMRefreshEndWithSuccess || event.Mode != SIMRefreshReset {
		t.Fatalf("refresh event = %+v, open %t", event, ok)
	}
	if _, ok := <-events; ok {
		t.Fatal("refresh stream remained open after reset")
	}
	if closeCalls := countCalls(first.calls, "close"); closeCalls != 1 {
		t.Fatalf("first client close calls = %d, want 1", closeCalls)
	}

	state, err := device.SIMState(t.Context(), Target{Slot: 1})
	if err != nil {
		t.Fatalf("SIMState() after refresh error = %v", err)
	}
	if !state.Ready || state.ICCID == "" {
		t.Fatalf("SIMState() after refresh = %+v, want ready SIM", state)
	}
	if openCalls != 2 {
		t.Fatalf("open calls = %d, want 2", openCalls)
	}
	if err := device.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

type fakeQMIClient struct {
	calls               []string
	msisdn              dms.GetMsisdnResponse
	msisdnErr           error
	fileAttributes      qcom.FileAttributes
	fileAttributesErr   error
	transparentRead     qcom.TransparentRead
	transparentData     []byte
	transparentErr      error
	writeRecord         qcom.RecordWrite
	writeRecordErr      error
	imsaStatus          imsa.GetRegistrationStatusResponse
	imsaStatusErr       error
	nasServingSystem    nas.ServingSystemType
	nasServingSystemErr error
	selection           nas.GetSystemSelectionPreferenceResponse
	selectionErr        error
	wdsProfiles         []wds.ProfileInfoType
	wdsProfilesErr      error
	wdsProfileSettings  map[uint8]wds.GetProfileSettingsResponse
	wdsSettingsErr      error
	imssTestMode        bool
	imssTestModeErr     error
	setIMSSTestMode     bool
	setIMSSTestModeErr  error
	cardStatus          qcom.CardStatus
	cardStatusErr       error
	changeReq           uim.ChangeProvisioningSessionRequest
	provisioningErr     error
}

type fakeQMIRefreshClient struct {
	stream      chan qcom.RefreshEvent
	allErrs     []error
	allSessions []uim.SessionType
	filesReq    qcom.RefreshWatchConfig
	filesErr    error
}

type fakeQMIClientWithRefresh struct {
	*fakeQMIClient
	*fakeQMIRefreshClient
}

func (c *fakeQMIRefreshClient) WatchRefreshAll(_ context.Context, session uim.SessionType, _ []byte) (<-chan qcom.RefreshEvent, error) {
	c.allSessions = append(c.allSessions, session)
	index := len(c.allSessions) - 1
	if index < len(c.allErrs) {
		return nil, c.allErrs[index]
	}
	return c.stream, nil
}

func (c *fakeQMIRefreshClient) WatchRefreshFiles(_ context.Context, req qcom.RefreshWatchConfig) (<-chan qcom.RefreshEvent, error) {
	c.filesReq = req
	return c.stream, c.filesErr
}

func (r *fakeQMIClient) MSISDN(context.Context) (*dms.GetMsisdnResponse, error) {
	r.calls = append(r.calls, "msisdn")
	return &r.msisdn, r.msisdnErr
}

func (r *fakeQMIClient) FileAttributes(context.Context, qcom.File) (qcom.FileAttributes, error) {
	r.calls = append(r.calls, "file-attributes")
	return r.fileAttributes, r.fileAttributesErr
}

func (r *fakeQMIClient) ReadTransparent(_ context.Context, req qcom.TransparentRead) ([]byte, error) {
	r.calls = append(r.calls, "read-transparent")
	r.transparentRead = req
	return slices.Clone(r.transparentData), r.transparentErr
}

func (r *fakeQMIClient) WriteRecord(_ context.Context, req qcom.RecordWrite) error {
	r.calls = append(r.calls, "write-record")
	r.writeRecord = req
	return r.writeRecordErr
}

func (r *fakeQMIClient) IMSAStatus(context.Context) (*imsa.GetRegistrationStatusResponse, error) {
	r.calls = append(r.calls, "imsa-status")
	return &r.imsaStatus, r.imsaStatusErr
}

func (r *fakeQMIClient) NASServingSystem(context.Context) (nas.ServingSystemType, error) {
	r.calls = append(r.calls, "nas-serving-system")
	return r.nasServingSystem, r.nasServingSystemErr
}

func (r *fakeQMIClient) SystemSelectionPreference(context.Context) (*nas.GetSystemSelectionPreferenceResponse, error) {
	r.calls = append(r.calls, "system-selection-preference")
	return &r.selection, r.selectionErr
}

func (r *fakeQMIClient) WDSProfiles(context.Context, wds.ProfileType) ([]wds.ProfileInfoType, error) {
	r.calls = append(r.calls, "wds-profiles")
	return slices.Clone(r.wdsProfiles), r.wdsProfilesErr
}

func (r *fakeQMIClient) WDSProfileSettings(_ context.Context, id wds.ProfileIdentifierType) (*wds.GetProfileSettingsResponse, error) {
	r.calls = append(r.calls, fmtCall("wds-profile", id.ProfileIndex))
	if r.wdsSettingsErr != nil {
		return nil, r.wdsSettingsErr
	}
	settings := r.wdsProfileSettings[id.ProfileIndex]
	return &settings, nil
}

func (r *fakeQMIClient) IMSSTestMode(context.Context) (bool, error) {
	r.calls = append(r.calls, "imss-test-mode")
	return r.imssTestMode, r.imssTestModeErr
}

func (r *fakeQMIClient) SetIMSSTestMode(_ context.Context, enabled bool) error {
	r.calls = append(r.calls, "set-imss-test-mode")
	r.setIMSSTestMode = enabled
	return r.setIMSSTestModeErr
}

func (r *fakeQMIClient) CardStatus(context.Context) (qcom.CardStatus, error) {
	r.calls = append(r.calls, "card-status")
	return r.cardStatus, r.cardStatusErr
}

func (r *fakeQMIClient) ChangeProvisioningSession(_ context.Context, req uim.ChangeProvisioningSessionRequest) error {
	r.calls = append(r.calls, fmtCall("change-provisioning", uint8(req.ApplicationInformation.Slot)))
	r.changeReq = req
	return r.provisioningErr
}

func (r *fakeQMIClient) Close() error {
	r.calls = append(r.calls, "close")
	return nil
}

func qmiClientOpener(t *testing.T, wantSlot uint8, client qmiClient, openErr error) func(context.Context, uint8) (qmiClient, error) {
	t.Helper()

	return func(_ context.Context, slot uint8) (qmiClient, error) {
		if slot != wantSlot {
			t.Fatalf("open QMI UIM slot = %d, want %d", slot, wantSlot)
		}
		if openErr != nil {
			return nil, openErr
		}
		return client, nil
	}
}

func qmiTestSlot(cfg Config) uint8 {
	return cfg.Slot
}

func testQMIConfig(slot uint8) Config {
	return Config{PortType: PortTypeQMI, Device: "/dev/cdc-wdm0", Slot: slot, IMEI: "imei-1"}
}

func qmiTestCardStatus(appState uim.AppState, personalizationState uim.PersoState, aid []byte) qcom.CardStatus {
	return qmiTestCardStatusForSlot(1, appState, personalizationState, aid)
}

func qmiTestCardStatusForSlot(slot uint8, appState uim.AppState, personalizationState uim.PersoState, aid []byte) qcom.CardStatus {
	cards := make([]qcom.Card, slot)
	cards[slot-1] = qcom.Card{
		State: uim.CardStatePresent,
		Applications: []qcom.CardApplication{{
			Type:                 uim.AppTypeUSIM,
			State:                appState,
			PersonalizationState: personalizationState,
			AID:                  slices.Clone(aid),
		}},
	}
	return qcom.CardStatus{Cards: cards}
}

func qmiChangeProvisioningRequestEqual(a, b uim.ChangeProvisioningSessionRequest) bool {
	return a.SessionChange == b.SessionChange &&
		a.ApplicationInformation != nil && b.ApplicationInformation != nil &&
		a.ApplicationInformation.Slot == b.ApplicationInformation.Slot &&
		slices.Equal(a.ApplicationInformation.AID, b.ApplicationInformation.AID)
}

func fmtCall(action string, slot uint8) string {
	return action + ":" + strconv.Itoa(int(slot))
}

type inactiveSlotTransport struct {
	requests int
	closed   bool
}

func (tr *inactiveSlotTransport) Do(context.Context, qcom.Request) (qcom.Response, error) {
	tr.requests++
	return qcom.Response{}, errors.New("unexpected slot activation request")
}

func (tr *inactiveSlotTransport) Close() error {
	tr.closed = true
	return nil
}

func TestActiveUSIMOpensWithoutSlotActivation(t *testing.T) {
	tr := new(inactiveSlotTransport)
	session := newQMISessionWithQCOMOpener(Config{Slot: 2}, func(ctx context.Context, slot uint8) (*qcom.Client, error) {
		return qcom.NewClient(tr, qcom.WithSlot(slot))
	})
	defer session.Close()
	device := deviceOperations{backend: session}
	reader, err := device.ActiveUSIM(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if tr.requests != 0 || !tr.closed {
		t.Fatalf("active reader sent %d requests during open/close, closed=%v", tr.requests, tr.closed)
	}
}
