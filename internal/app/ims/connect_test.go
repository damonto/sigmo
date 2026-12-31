package ims

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	imsgo "github.com/damonto/ims-go"
	imsvoice "github.com/damonto/ims-go/ims/voice"
	"github.com/damonto/ims-go/lte"
	"github.com/damonto/sigmo/internal/app/websheet"
	pinternet "github.com/damonto/sigmo/internal/pkg/internet"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	wwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
	"github.com/damonto/sigmo/internal/pkg/storage"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

func TestRetryDelays(t *testing.T) {
	tests := []struct {
		name string
		want []time.Duration
	}{
		{
			name: "Wi-Fi Calling connect backoff",
			want: []time.Duration{
				30 * time.Second,
				60 * time.Second,
				120 * time.Second,
				240 * time.Second,
				300 * time.Second,
				600 * time.Second,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !slices.Equal(retryDelays, tt.want) {
				t.Fatalf("retryDelays = %v, want %v", retryDelays, tt.want)
			}
		})
	}
}

func TestVoLTEDelays(t *testing.T) {
	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{name: "airplane mode reset", got: voLTEResetDelay, want: time.Second},
		{name: "packet service poll", got: packetServicePollInterval, want: time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("delay = %v, want %v", tt.got, tt.want)
			}
		})
	}
}

func TestTerminalInfo(t *testing.T) {
	tests := []struct {
		name string
		imei string
		want imsgo.TerminalInfo
	}{
		{
			name: "uses real device imei and transfer device shape",
			imei: "123456789012345",
			want: imsgo.TerminalInfo{
				ID:              "123456789012345",
				Vendor:          "Google",
				Model:           "Pixel 8 Pro",
				SoftwareVersion: "15/AP3A.240905.015",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := terminalInfo(tt.imei); got != tt.want {
				t.Fatalf("terminalInfo() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestModemClientConfigForIMEI(t *testing.T) {
	tests := []struct {
		name   string
		imei   string
		access Access
	}{
		{name: "uses IMEI for Wi-Fi Calling", imei: "123456789012345", access: AccessWiFiCalling},
		{name: "uses IMS APN for VoLTE", imei: "123456789012345", access: AccessVoLTE},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(previous)

			cfg := modemClientConfigForIMEI(tt.imei, tt.access)
			if cfg.Logger == nil {
				t.Fatal("Logger = nil, want configured logger")
			}
			if cfg.Terminal.ID != tt.imei {
				t.Fatalf("Terminal.ID = %q, want %q", cfg.Terminal.ID, tt.imei)
			}
			if len(cfg.IMS.Voice.Codecs) != 0 {
				t.Fatalf("IMS voice codecs = %+v, want carrier profile to configure them", cfg.IMS.Voice.Codecs)
			}
			if tt.access == AccessWiFiCalling && cfg.Access.VoWiFi == nil {
				t.Fatal("Access.VoWiFi = nil, want Wi-Fi Calling access")
			}
			if tt.access == AccessVoLTE {
				if cfg.Access.VoLTE == nil {
					t.Fatal("Access.VoLTE = nil, want VoLTE access")
				}
				if cfg.Access.VoLTE.APN != lte.DefaultAPN {
					t.Fatalf("Access.VoLTE.APN = %q, want %q", cfg.Access.VoLTE.APN, lte.DefaultAPN)
				}
			}
			cfg.Logger.Info("config log")
			if !strings.Contains(logs.String(), "imei="+tt.imei) {
				t.Fatalf("logs = %s, want IMEI field", logs.String())
			}
		})
	}
}

func TestConfigureQualcomm410IMSPDNType(t *testing.T) {
	tests := []struct {
		name           string
		dataPath       DataPath
		profilePDNType string
		initialPDN     string
		wantPDN        string
	}{
		{name: "Qualcomm 410 uses IPv4 profile", dataPath: DataPathQualcomm410, profilePDNType: "ipv4", wantPDN: "ipv4"},
		{name: "Qualcomm 410 uses IPv6 profile", dataPath: DataPathQualcomm410, profilePDNType: "ipv6", wantPDN: "ipv6"},
		{name: "Qualcomm 410 uses dual-stack profile", dataPath: DataPathQualcomm410, profilePDNType: "ipv4v6", wantPDN: "ipv4v6"},
		{name: "Qualcomm 410 falls back when profile omits PDP type", dataPath: DataPathQualcomm410, wantPDN: lte.DefaultPDNType},
		{name: "Qualcomm 410 preserves an explicit override without profile PDP type", dataPath: DataPathQualcomm410, initialPDN: "ipv4", wantPDN: "ipv4"},
		{name: "QMAP keeps IMS default", dataPath: DataPathQMAP, profilePDNType: "ipv6", wantPDN: ""},
		{name: "legacy BAM-DMUX keeps IMS default", dataPath: DataPathLegacyBAMDMUX, profilePDNType: "ipv6", wantPDN: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := modemClientConfigForIMEI("123456789012345", AccessVoLTE)
			cfg.Access.VoLTE.PDNType = tt.initialPDN
			configureQualcomm410IMSPDNType(cfg, tt.dataPath, tt.profilePDNType)
			if got := cfg.Access.VoLTE.PDNType; got != tt.wantPDN {
				t.Fatalf("Access.VoLTE.PDNType = %q, want %q", got, tt.wantPDN)
			}
		})
	}
}

type fakeManagedVoLTEDevice struct {
	status           wwan.VoLTEStatus
	statusErr        error
	testMode         bool
	testModeErr      error
	testModeCtxErr   error
	setTestModeErr   error
	enableFlightErr  error
	disableFlightErr error
	cancel           context.CancelFunc
	calls            []string
	restoreCtxErr    error
	packetStatuses   []wwan.PacketServiceStatus
	packetErrors     []error
	profile          wwan.IMSProfile
	profileErr       error
}

func (d *fakeManagedVoLTEDevice) VoLTEStatus(context.Context) (wwan.VoLTEStatus, error) {
	d.calls = append(d.calls, "status")
	return d.status, d.statusErr
}

func (d *fakeManagedVoLTEDevice) PacketServiceStatus(context.Context) (wwan.PacketServiceStatus, error) {
	d.calls = append(d.calls, "packet-service")
	status := wwan.PacketServiceStatus{Registered: true, PSAttached: true, LTE: true}
	if len(d.packetStatuses) > 0 {
		status = d.packetStatuses[0]
		d.packetStatuses = d.packetStatuses[1:]
	}
	var err error
	if len(d.packetErrors) > 0 {
		err = d.packetErrors[0]
		d.packetErrors = d.packetErrors[1:]
	}
	return status, err
}

func (d *fakeManagedVoLTEDevice) IMSProfile(context.Context) (wwan.IMSProfile, error) {
	d.calls = append(d.calls, "ims-profile")
	if d.profile.Index == 0 {
		d.profile = wwan.IMSProfile{Index: 2, PDNType: "ipv6"}
	}
	return d.profile, d.profileErr
}

func (d *fakeManagedVoLTEDevice) IMSSTestMode(ctx context.Context) (bool, error) {
	d.calls = append(d.calls, "test-mode")
	d.testModeCtxErr = ctx.Err()
	return d.testMode, d.testModeErr
}

func (d *fakeManagedVoLTEDevice) SetIMSSTestMode(_ context.Context, enabled bool) error {
	d.calls = append(d.calls, fmt.Sprintf("set-test-mode:%t", enabled))
	return d.setTestModeErr
}

func (d *fakeManagedVoLTEDevice) SetAirplaneMode(ctx context.Context, enabled bool) error {
	d.calls = append(d.calls, fmt.Sprintf("set-airplane-mode:%t", enabled))
	if enabled {
		if d.cancel != nil {
			d.cancel()
		}
		return d.enableFlightErr
	}
	d.restoreCtxErr = ctx.Err()
	return d.disableFlightErr
}

func TestValidateManagedVoLTE(t *testing.T) {
	errOpen := errors.New("open rejected")
	errStatus := errors.New("status rejected")
	errProfile := errors.New("profile rejected")
	errTestMode := errors.New("test mode rejected")
	errPacket := errors.New("packet service rejected")
	tests := []struct {
		name      string
		device    *fakeManagedVoLTEDevice
		openErr   error
		wantCalls []string
		wantErr   error
	}{
		{
			name:    "device unavailable",
			openErr: wwan.ErrUnsupported,
			wantErr: ErrUnavailable,
		},
		{
			name:    "device open rejected",
			openErr: errOpen,
			wantErr: errOpen,
		},
		{
			name:      "IMSA unavailable continues with WDS",
			device:    &fakeManagedVoLTEDevice{statusErr: wwan.ErrUnsupported},
			wantCalls: []string{"status", "ims-profile", "packet-service"},
		},
		{
			name:      "occupied IMS checks test mode",
			device:    &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}},
			wantCalls: []string{"status", "ims-profile", "test-mode", "packet-service"},
		},
		{
			name:      "status rejected",
			device:    &fakeManagedVoLTEDevice{statusErr: errStatus},
			wantCalls: []string{"status"},
			wantErr:   errStatus,
		},
		{
			name:      "IMS profile unavailable",
			device:    &fakeManagedVoLTEDevice{profileErr: errProfile},
			wantCalls: []string{"status", "ims-profile"},
			wantErr:   errProfile,
		},
		{
			name:      "test mode rejected",
			device:    &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}, testModeErr: errTestMode},
			wantCalls: []string{"status", "ims-profile", "test-mode"},
			wantErr:   errTestMode,
		},
		{
			name:      "packet service rejected",
			device:    &fakeManagedVoLTEDevice{packetErrors: []error{errPacket}},
			wantCalls: []string{"status", "ims-profile", "packet-service"},
			wantErr:   errPacket,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ops := managedVoLTEOps{openDevice: func(*mmodem.Modem) (managedVoLTEDevice, error) {
				return tt.device, tt.openErr
			}}

			err := ops.validate(t.Context(), &mmodem.Modem{})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("validateManagedVoLTE() error = %v, want %v", err, tt.wantErr)
			}
			var calls []string
			if tt.device != nil {
				calls = tt.device.calls
			}
			if !slices.Equal(calls, tt.wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, tt.wantCalls)
			}
		})
	}
}

func TestPrepareManagedVoLTE(t *testing.T) {
	errStatus := errors.New("status rejected")
	errTestMode := errors.New("test mode rejected")
	errSetTestMode := errors.New("set test mode rejected")
	errEnableFlight := errors.New("enable flight rejected")
	errDisableFlight := errors.New("disable flight rejected")
	errProfile := errors.New("profile rejected")
	tests := []struct {
		name        string
		device      *fakeManagedVoLTEDevice
		cancel      bool
		wantCalls   []string
		wantProfile wwan.IMSProfile
		wantErr     error
	}{
		{
			name:        "IMSA unavailable continues with WDS",
			device:      &fakeManagedVoLTEDevice{statusErr: wwan.ErrUnsupported},
			wantCalls:   []string{"status", "ims-profile", "packet-service"},
			wantProfile: wwan.IMSProfile{Index: 2, PDNType: "ipv6"},
		},
		{
			name:      "status rejected",
			device:    &fakeManagedVoLTEDevice{statusErr: errStatus},
			wantCalls: []string{"status"},
			wantErr:   errStatus,
		},
		{
			name:        "IMS available",
			device:      &fakeManagedVoLTEDevice{},
			wantCalls:   []string{"status", "ims-profile", "packet-service"},
			wantProfile: wwan.IMSProfile{Index: 2, PDNType: "ipv6"},
		},
		{
			name: "waits for packet service before IMS",
			device: &fakeManagedVoLTEDevice{
				status: wwan.VoLTEStatus{},
				packetStatuses: []wwan.PacketServiceStatus{
					{},
					{Registered: true, PSAttached: true, LTE: true},
				},
			},
			wantCalls:   []string{"status", "ims-profile", "packet-service", "packet-service"},
			wantProfile: wwan.IMSProfile{Index: 2, PDNType: "ipv6"},
		},
		{
			name:        "test mode already enabled",
			device:      &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}, testMode: true},
			wantCalls:   []string{"status", "ims-profile", "test-mode", "packet-service"},
			wantProfile: wwan.IMSProfile{Index: 2, PDNType: "ipv6"},
		},
		{
			name:      "test mode query rejected",
			device:    &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}, testModeErr: errTestMode},
			wantCalls: []string{"status", "ims-profile", "test-mode"},
			wantErr:   errTestMode,
		},
		{
			name:      "test mode update rejected",
			device:    &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}, setTestModeErr: errSetTestMode},
			wantCalls: []string{"status", "ims-profile", "test-mode", "set-test-mode:true"},
			wantErr:   errSetTestMode,
		},
		{
			name:      "airplane mode enable rejected",
			device:    &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}, enableFlightErr: errEnableFlight},
			wantCalls: []string{"status", "ims-profile", "test-mode", "set-test-mode:true", "set-airplane-mode:true"},
			wantErr:   errEnableFlight,
		},
		{
			name:        "takes over occupied IMS",
			device:      &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}},
			wantCalls:   []string{"status", "ims-profile", "test-mode", "set-test-mode:true", "set-airplane-mode:true", "set-airplane-mode:false", "packet-service"},
			wantProfile: wwan.IMSProfile{Index: 2, PDNType: "ipv6"},
		},
		{
			name:      "IMS profile unavailable",
			device:    &fakeManagedVoLTEDevice{profileErr: errProfile},
			wantCalls: []string{"status", "ims-profile"},
			wantErr:   errProfile,
		},
		{
			name:      "airplane mode restore rejected",
			device:    &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}, disableFlightErr: errDisableFlight},
			wantCalls: []string{"status", "ims-profile", "test-mode", "set-test-mode:true", "set-airplane-mode:true", "set-airplane-mode:false"},
			wantErr:   errDisableFlight,
		},
		{
			name:      "cancellation still restores online",
			device:    &fakeManagedVoLTEDevice{status: wwan.VoLTEStatus{Occupied: true}},
			cancel:    true,
			wantCalls: []string{"status", "ims-profile", "test-mode", "set-test-mode:true", "set-airplane-mode:true", "set-airplane-mode:false"},
			wantErr:   context.Canceled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previousResetDelay := voLTEResetDelay
			previousPollInterval := packetServicePollInterval
			previousPacketWaitTimeout := packetServiceWaitTimeout
			ops := managedVoLTEOps{openDevice: func(*mmodem.Modem) (managedVoLTEDevice, error) {
				return tt.device, nil
			}}
			voLTEResetDelay = time.Nanosecond
			packetServicePollInterval = time.Nanosecond
			packetServiceWaitTimeout = time.Hour
			t.Cleanup(func() {
				voLTEResetDelay = previousResetDelay
				packetServicePollInterval = previousPollInterval
				packetServiceWaitTimeout = previousPacketWaitTimeout
			})

			ctx := t.Context()
			if tt.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				tt.device.cancel = cancel
				voLTEResetDelay = time.Hour
			}
			profile, err := ops.prepare(ctx, &mmodem.Modem{}, nil)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("prepareManagedVoLTE() error = %v, want %v", err, tt.wantErr)
			}
			if profile != tt.wantProfile {
				t.Fatalf("prepareManagedVoLTE() profile = %+v, want %+v", profile, tt.wantProfile)
			}
			if !slices.Equal(tt.device.calls, tt.wantCalls) {
				t.Fatalf("calls = %v, want %v", tt.device.calls, tt.wantCalls)
			}
			if tt.cancel && tt.device.restoreCtxErr != nil {
				t.Fatalf("restore context error = %v, want nil", tt.device.restoreCtxErr)
			}
		})
	}
}

func TestReleaseManagedVoLTE(t *testing.T) {
	errTestMode := errors.New("test mode rejected")
	errSetTestMode := errors.New("set test mode rejected")
	errEnableFlight := errors.New("enable flight rejected")
	errDisableFlight := errors.New("disable flight rejected")
	tests := []struct {
		name      string
		device    *fakeManagedVoLTEDevice
		openErr   error
		cancel    bool
		wantCalls []string
		wantErr   error
	}{
		{
			name:    "unsupported device requires no restore",
			openErr: wwan.ErrUnsupported,
		},
		{
			name:      "test mode already disabled",
			device:    &fakeManagedVoLTEDevice{},
			wantCalls: []string{"test-mode"},
		},
		{
			name:      "MBIM does not require test mode restore",
			device:    &fakeManagedVoLTEDevice{testModeErr: wwan.ErrUnsupported},
			wantCalls: []string{"test-mode"},
		},
		{
			name:      "test mode query rejected",
			device:    &fakeManagedVoLTEDevice{testModeErr: errTestMode},
			wantCalls: []string{"test-mode"},
			wantErr:   errTestMode,
		},
		{
			name:      "test mode restore rejected",
			device:    &fakeManagedVoLTEDevice{testMode: true, setTestModeErr: errSetTestMode},
			wantCalls: []string{"test-mode", "set-test-mode:false"},
			wantErr:   errSetTestMode,
		},
		{
			name:      "airplane mode enable rejected",
			device:    &fakeManagedVoLTEDevice{testMode: true, enableFlightErr: errEnableFlight},
			wantCalls: []string{"test-mode", "set-test-mode:false", "set-airplane-mode:true"},
			wantErr:   errEnableFlight,
		},
		{
			name:      "restores modem IMS",
			device:    &fakeManagedVoLTEDevice{testMode: true},
			wantCalls: []string{"test-mode", "set-test-mode:false", "set-airplane-mode:true", "set-airplane-mode:false", "packet-service"},
		},
		{
			name:      "airplane mode restore rejected",
			device:    &fakeManagedVoLTEDevice{testMode: true, disableFlightErr: errDisableFlight},
			wantCalls: []string{"test-mode", "set-test-mode:false", "set-airplane-mode:true", "set-airplane-mode:false"},
			wantErr:   errDisableFlight,
		},
		{
			name:      "cancellation still restores online",
			device:    &fakeManagedVoLTEDevice{testMode: true},
			cancel:    true,
			wantCalls: []string{"test-mode", "set-test-mode:false", "set-airplane-mode:true", "set-airplane-mode:false"},
			wantErr:   context.Canceled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previousResetDelay := voLTEResetDelay
			previousPollInterval := packetServicePollInterval
			ops := managedVoLTEOps{openDevice: func(*mmodem.Modem) (managedVoLTEDevice, error) {
				return tt.device, tt.openErr
			}}
			voLTEResetDelay = time.Nanosecond
			packetServicePollInterval = time.Nanosecond
			t.Cleanup(func() {
				voLTEResetDelay = previousResetDelay
				packetServicePollInterval = previousPollInterval
			})

			ctx := t.Context()
			if tt.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				tt.device.cancel = cancel
				voLTEResetDelay = time.Hour
			}
			err := ops.release(ctx, &mmodem.Modem{}, nil)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("releaseManagedVoLTE() error = %v, want %v", err, tt.wantErr)
			}
			if tt.device != nil {
				if !slices.Equal(tt.device.calls, tt.wantCalls) {
					t.Fatalf("calls = %v, want %v", tt.device.calls, tt.wantCalls)
				}
				if tt.cancel && tt.device.restoreCtxErr != nil {
					t.Fatalf("restore context error = %v, want nil", tt.device.restoreCtxErr)
				}
			}
		})
	}
}

func TestWaitForPacketService(t *testing.T) {
	errNAS := errors.New("NAS unavailable")
	tests := []struct {
		name      string
		statuses  []wwan.PacketServiceStatus
		errors    []error
		cancel    bool
		wantCalls int
		wantErr   error
	}{
		{
			name:      "ready immediately",
			statuses:  []wwan.PacketServiceStatus{{Registered: true, PSAttached: true, LTE: true}},
			wantCalls: 1,
		},
		{
			name: "waits through errors and incomplete states",
			statuses: []wwan.PacketServiceStatus{
				{},
				{Registered: true, LTE: true},
				{Registered: true, PSAttached: true, LTE: true},
			},
			errors:    []error{errNAS, nil, nil},
			wantCalls: 3,
		},
		{
			name:      "context cancelled",
			statuses:  []wwan.PacketServiceStatus{{}},
			cancel:    true,
			wantCalls: 1,
			wantErr:   context.Canceled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previousInterval := packetServicePollInterval
			packetServicePollInterval = time.Nanosecond
			if tt.cancel {
				packetServicePollInterval = time.Hour
			}
			t.Cleanup(func() {
				packetServicePollInterval = previousInterval
			})

			device := &fakeManagedVoLTEDevice{
				packetStatuses: slices.Clone(tt.statuses),
				packetErrors:   slices.Clone(tt.errors),
			}
			ctx := t.Context()
			if tt.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			err := waitForPacketService(ctx, device)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("waitForPacketService() error = %v, want %v", err, tt.wantErr)
			}
			if got := len(device.calls); got != tt.wantCalls {
				t.Fatalf("packet service calls = %d, want %d", got, tt.wantCalls)
			}
		})
	}
}

type fakeInternetRestorer struct {
	connection        *pinternet.Connection
	currentErr        error
	connectErr        error
	connectErrors     []error
	cancel            context.CancelFunc
	calls             []string
	prefs             pinternet.Preferences
	qmapErr           error
	qmapErrors        []error
	qualcomm410Err    error
	qualcomm410Errors []error
	restoreErr        error
}

func (r *fakeInternetRestorer) SetQMAPEnabled(_ context.Context, _ *mmodem.Modem, enabled bool) error {
	r.calls = append(r.calls, fmt.Sprintf("qmap:%t", enabled))
	if len(r.qmapErrors) > 0 {
		err := r.qmapErrors[0]
		r.qmapErrors = r.qmapErrors[1:]
		return err
	}
	return r.qmapErr
}

func (r *fakeInternetRestorer) SetQualcomm410Enabled(_ context.Context, _ *mmodem.Modem, enabled bool) error {
	r.calls = append(r.calls, fmt.Sprintf("qualcomm410:%t", enabled))
	if len(r.qualcomm410Errors) > 0 {
		err := r.qualcomm410Errors[0]
		r.qualcomm410Errors = r.qualcomm410Errors[1:]
		return err
	}
	return r.qualcomm410Err
}

func (r *fakeInternetRestorer) Current(context.Context, *mmodem.Modem) (*pinternet.Connection, error) {
	r.calls = append(r.calls, "current")
	return r.connection, r.currentErr
}

func (r *fakeInternetRestorer) ConnectForSIM(_ context.Context, _ *mmodem.Modem, _ mmodem.SIMIdentity, prefs pinternet.Preferences) (*pinternet.Connection, error) {
	r.calls = append(r.calls, "connect")
	r.prefs = prefs
	if r.cancel != nil {
		r.cancel()
	}
	if len(r.connectErrors) > 0 {
		err := r.connectErrors[0]
		r.connectErrors = r.connectErrors[1:]
		return r.connection, err
	}
	return r.connection, r.connectErr
}

func (r *fakeInternetRestorer) Restore(context.Context, *mmodem.Modem) error {
	r.calls = append(r.calls, "restore")
	return r.restoreErr
}

func TestSuspendLegacyInternet(t *testing.T) {
	errRestore := errors.New("restore")
	connected := &pinternet.Connection{
		Status:       pinternet.StatusConnected,
		APN:          "internet",
		IPType:       "ipv4",
		DefaultRoute: true,
		AlwaysOn:     true,
	}
	tests := []struct {
		name      string
		internet  *fakeInternetRestorer
		wantCalls []string
		wantSaved bool
		wantErr   error
	}{
		{
			name:      "disconnects and remembers connected Internet",
			internet:  &fakeInternetRestorer{connection: connected},
			wantCalls: []string{"current", "restore"},
			wantSaved: true,
		},
		{
			name:      "disconnects without remembering an idle connection",
			internet:  &fakeInternetRestorer{connection: &pinternet.Connection{Status: pinternet.StatusDisconnected}},
			wantCalls: []string{"current", "restore"},
		},
		{
			name:      "returns disconnect error",
			internet:  &fakeInternetRestorer{connection: connected, restoreErr: errRestore},
			wantCalls: []string{"current", "restore"},
			wantSaved: true,
			wantErr:   errRestore,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "sigmo.db"))
			if err != nil {
				t.Fatalf("Open() error = %v", err)
			}
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Errorf("Close() error = %v", err)
				}
			})
			coordinator := &coordinator{
				internet:      tt.internet,
				volteSettings: newVoLTESettingsStore(store),
			}
			modem := qmiTestModem("modem-1")

			suspended, err := coordinator.suspendLegacyInternet(ctx, modem, modem.SIMIdentity())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("suspendLegacyInternet() error = %v, want %v", err, tt.wantErr)
			}
			if !slices.Equal(tt.internet.calls, tt.wantCalls) {
				t.Fatalf("Internet calls = %v, want %v", tt.internet.calls, tt.wantCalls)
			}
			_, saved, err := coordinator.volteSettings.SuspendedInternet(ctx, modem.SIMIdentity().ICCID)
			if err != nil {
				t.Fatalf("SuspendedInternet() error = %v", err)
			}
			if saved != tt.wantSaved || suspended != tt.wantSaved {
				t.Fatalf("saved Internet = %v, suspended = %v, want both %v", saved, suspended, tt.wantSaved)
			}
		})
	}
}

func TestConnectOnceEnablesQMAPBeforeVoLTE(t *testing.T) {
	errQMAP := errors.New("qmap rejected")
	tests := []struct {
		name      string
		internet  *fakeInternetRestorer
		wantCalls []string
		wantErr   error
	}{
		{
			name:      "returns QMAP migration error before opening IMS",
			internet:  &fakeInternetRestorer{qmapErr: errQMAP},
			wantCalls: []string{"qmap:true"},
			wantErr:   errQMAP,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			coordinator := &coordinator{access: AccessVoLTE, internet: tt.internet}
			modem := &mmodem.Modem{
				EquipmentIdentifier: "modem-1",
				PrimaryPort:         "cdc-wdm3",
				Ports: []mmodem.ModemPort{{
					Device:   "cdc-wdm3",
					PortType: wwanmodem.PortQMI,
				}},
			}
			_, err := coordinator.connectOnce(t.Context(), modem, connectAttempt{sessionID: 1})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("connectOnce() error = %v, want %v", err, tt.wantErr)
			}
			if !slices.Equal(tt.internet.calls, tt.wantCalls) {
				t.Fatalf("Internet calls = %v, want %v", tt.internet.calls, tt.wantCalls)
			}
		})
	}
}

func TestConnectOnceRestoresLegacyInternetAfterFailedPreparation(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "sigmo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})

	modem := qmiTestModem("modem-1")
	target := modem.SIMIdentity()
	settings := newVoLTESettingsStore(store)
	if err := settings.Put(ctx, target.ICCID, VoLTESettings{Enabled: true, DataPath: DataPathLegacyBAMDMUX}); err != nil {
		t.Fatal(err)
	}
	disconnectErr := errors.New("disconnect partially failed")
	internet := &fakeInternetRestorer{
		connection: &pinternet.Connection{Status: pinternet.StatusConnected, APN: "internet"},
		restoreErr: disconnectErr,
	}
	c := &coordinator{access: AccessVoLTE, internet: internet, volteSettings: settings}

	if _, err := c.connectOnce(ctx, modem, connectAttempt{target: target}); !errors.Is(err, disconnectErr) {
		t.Fatalf("connectOnce() error = %v, want %v", err, disconnectErr)
	}
	if want := []string{"qmap:false", "current", "restore", "connect"}; !slices.Equal(internet.calls, want) {
		t.Fatalf("Internet calls = %v, want %v", internet.calls, want)
	}
	if _, saved, err := settings.SuspendedInternet(ctx, target.ICCID); saved || err != nil {
		t.Fatalf("SuspendedInternet() saved = %v, error = %v", saved, err)
	}
}

func TestRestoreInternetReportsCancellationOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	internet := &fakeInternetRestorer{
		cancel: cancel, connectErr: fmt.Errorf("connect bearer: %w", context.Canceled),
	}
	err := restoreInternet(ctx, nil, mmodem.SIMIdentity{}, internet, pinternet.Preferences{})
	if !errors.Is(err, context.Canceled) || err.Error() != "restore Internet: connect bearer: context canceled" {
		t.Fatalf("restoreInternet() error = %v", err)
	}
}

func TestResetManagedVoLTERestoresInternet(t *testing.T) {
	errCurrent := errors.New("current rejected")
	errConnect := errors.New("connect rejected")
	connected := &pinternet.Connection{
		Status:       pinternet.StatusConnected,
		APN:          "ereseller",
		IPType:       "ipv4v6",
		APNUsername:  "user",
		APNPassword:  "pass",
		APNAuth:      "pap",
		DefaultRoute: true,
		ProxyEnabled: true,
		AlwaysOn:     true,
	}
	wantPrefs := pinternet.Preferences{
		APN:          "ereseller",
		IPType:       "ipv4v6",
		APNUsername:  "user",
		APNPassword:  "pass",
		APNAuth:      "pap",
		DefaultRoute: true,
		ProxyEnabled: true,
		AlwaysOn:     true,
	}
	tests := []struct {
		name          string
		internet      *fakeInternetRestorer
		wantCalls     []string
		wantDevice    []string
		wantPrefs     pinternet.Preferences
		wantErr       error
		cancelRestore bool
	}{
		{
			name:       "reconnects internet after packet service returns",
			internet:   &fakeInternetRestorer{connection: connected, connectErrors: []error{errConnect, nil}},
			wantCalls:  []string{"current", "connect", "connect"},
			wantDevice: []string{"set-airplane-mode:true", "set-airplane-mode:false", "packet-service"},
			wantPrefs:  wantPrefs,
		},
		{
			name:       "leaves disconnected internet alone",
			internet:   &fakeInternetRestorer{connection: &pinternet.Connection{Status: pinternet.StatusDisconnected}},
			wantCalls:  []string{"current"},
			wantDevice: []string{"set-airplane-mode:true", "set-airplane-mode:false", "packet-service"},
		},
		{
			name:      "returns current connection error before airplane mode",
			internet:  &fakeInternetRestorer{currentErr: errCurrent},
			wantCalls: []string{"current"},
			wantErr:   errCurrent,
		},
		{
			name:          "returns reconnect error after modem recovery",
			internet:      &fakeInternetRestorer{connection: connected, connectErr: errConnect},
			wantCalls:     []string{"current", "connect"},
			wantDevice:    []string{"set-airplane-mode:true", "set-airplane-mode:false", "packet-service"},
			wantPrefs:     wantPrefs,
			wantErr:       errConnect,
			cancelRestore: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previousResetDelay := voLTEResetDelay
			previousPollInterval := packetServicePollInterval
			previousRestoreInterval := internetRestoreInterval
			previousRestoreTimeout := internetRestoreTimeout
			voLTEResetDelay = time.Nanosecond
			packetServicePollInterval = time.Nanosecond
			internetRestoreInterval = time.Nanosecond
			internetRestoreTimeout = time.Hour
			if tt.cancelRestore {
				internetRestoreInterval = time.Hour
				internetRestoreTimeout = time.Millisecond
			}
			t.Cleanup(func() {
				voLTEResetDelay = previousResetDelay
				packetServicePollInterval = previousPollInterval
				internetRestoreInterval = previousRestoreInterval
				internetRestoreTimeout = previousRestoreTimeout
			})

			device := &fakeManagedVoLTEDevice{}
			ctx := t.Context()
			if tt.cancelRestore {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				tt.internet.cancel = cancel
			}
			err := resetManagedVoLTE(ctx, &mmodem.Modem{}, device, tt.internet, nil)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("resetManagedVoLTE() error = %v, want %v", err, tt.wantErr)
			}
			if !slices.Equal(tt.internet.calls, tt.wantCalls) {
				t.Fatalf("internet calls = %v, want %v", tt.internet.calls, tt.wantCalls)
			}
			if !slices.Equal(device.calls, tt.wantDevice) {
				t.Fatalf("device calls = %v, want %v", device.calls, tt.wantDevice)
			}
			if !reflect.DeepEqual(tt.internet.prefs, tt.wantPrefs) {
				t.Fatalf("internet preferences = %+v, want %+v", tt.internet.prefs, tt.wantPrefs)
			}
		})
	}
}

func TestConnectedClientRequiresSameProfile(t *testing.T) {
	tests := []struct {
		name      string
		session   *sessionState
		profileID string
		wantErr   error
	}{
		{
			name:      "same profile with expired binding",
			wantErr:   ErrNotConnected,
			session:   &sessionState{client: &imsgo.Client{}, profileID: "profile-a", phase: sessionPhaseConnected},
			profileID: "profile-a",
		},
		{
			name:      "different profile",
			session:   &sessionState{client: &imsgo.Client{}, profileID: "profile-a", phase: sessionPhaseConnected},
			profileID: "profile-b",
			wantErr:   ErrNotConnected,
		},
		{
			name:      "disconnected",
			session:   &sessionState{client: &imsgo.Client{}, profileID: "profile-a"},
			profileID: "profile-a",
			wantErr:   ErrNotConnected,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &coordinator{sessions: map[string]*sessionState{"modem-1": tt.session}}
			_, err := c.connectedClient("modem-1", tt.profileID)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("connectedClient() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestConnectingSessionLifecycle(t *testing.T) {
	now := time.Date(2026, 5, 29, 10, 0, 0, 0, time.UTC)
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				client:      &imsgo.Client{},
				connectedAt: now,
				phase:       sessionPhaseDisconnected,
				profileID:   "profile-1",
			},
		},
	}

	c.markConnecting("modem-1", 0)

	session := c.sessions["modem-1"]
	if session.client != nil {
		t.Fatal("client is set, want nil")
	}
	if !session.connectedAt.IsZero() {
		t.Fatalf("connectedAt = %v, want zero", session.connectedAt)
	}
	if session.phase != sessionPhaseConnecting {
		t.Fatalf("phase = %q, want %q", session.phase, sessionPhaseConnecting)
	}
	got := statusFromSession(true, session, "profile-1", now)
	if got.State != StateConnecting {
		t.Fatalf("State = %q, want %q", got.State, StateConnecting)
	}

	c.markDisconnected("modem-1", 0, nil)

	if session.phase != sessionPhaseDisconnected {
		t.Fatalf("phase after failed connect = %q, want %q", session.phase, sessionPhaseDisconnected)
	}
	got = statusFromSession(true, session, "profile-1", now)
	if got.State != StateDisconnected {
		t.Fatalf("State after failed connect = %q, want %q", got.State, StateDisconnected)
	}
}

func TestClientReconnectingSessionLifecycle(t *testing.T) {
	client := &imsgo.Client{}
	connectedAt := time.Date(2026, 7, 27, 10, 0, 0, 0, time.UTC)
	session := &sessionState{
		id:          1,
		client:      client,
		connectedAt: connectedAt,
		phase:       sessionPhaseConnected,
		profileID:   "profile-1",
	}
	c := &coordinator{sessions: map[string]*sessionState{"modem-1": session}}

	c.markClientReconnecting("modem-1", 1, client)

	if session.client != client {
		t.Fatal("client changed while reconnecting")
	}
	if !session.connectedAt.IsZero() {
		t.Fatalf("connectedAt = %v, want zero", session.connectedAt)
	}
	if session.phase != sessionPhaseConnecting {
		t.Fatalf("phase = %q, want %q", session.phase, sessionPhaseConnecting)
	}
	if _, err := c.connectedClient("modem-1", "profile-1"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("connectedClient() error = %v, want %v", err, ErrNotConnected)
	}

	c.syncRegistration("modem-1", 1, client)
	if session.phase != sessionPhaseConnecting {
		t.Fatal("late registered event revived an expired binding")
	}
	c.applyRegistrationLocked(session, imsgo.RegistrationInfo{Registered: true})

	if session.connectedAt.IsZero() {
		t.Fatal("connectedAt is zero after registration recovered")
	}
	if session.phase != sessionPhaseConnected {
		t.Fatalf("phase = %q, want %q", session.phase, sessionPhaseConnected)
	}
}

func TestSessionStateIgnoresStaleSessionID(t *testing.T) {
	tests := []struct {
		name      string
		apply     func(*coordinator, *imsgo.Client, *imsgo.Client)
		wantPhase sessionPhase
	}{
		{
			name: "mark connected",
			apply: func(c *coordinator, oldClient *imsgo.Client, currentClient *imsgo.Client) {
				c.syncRegistration("modem-1", 1, oldClient)
			},
			wantPhase: sessionPhaseConnected,
		},
		{
			name: "mark client reconnecting",
			apply: func(c *coordinator, oldClient *imsgo.Client, currentClient *imsgo.Client) {
				c.markClientReconnecting("modem-1", 1, oldClient)
			},
			wantPhase: sessionPhaseConnected,
		},
		{
			name: "mark connecting",
			apply: func(c *coordinator, oldClient *imsgo.Client, currentClient *imsgo.Client) {
				c.markConnecting("modem-1", 1)
			},
			wantPhase: sessionPhaseConnected,
		},
		{
			name: "mark disconnected",
			apply: func(c *coordinator, oldClient *imsgo.Client, currentClient *imsgo.Client) {
				c.markDisconnected("modem-1", 1, currentClient)
			},
			wantPhase: sessionPhaseConnected,
		},
		{
			name: "stop async",
			apply: func(c *coordinator, oldClient *imsgo.Client, currentClient *imsgo.Client) {
				c.stopAsyncSession(t.Context(), "modem-1", 1)
			},
			wantPhase: sessionPhaseConnected,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldClient := &imsgo.Client{}
			currentClient := &imsgo.Client{}
			c := &coordinator{
				sessions: map[string]*sessionState{
					"modem-1": {
						id:     2,
						client: currentClient,
						phase:  sessionPhaseConnected,
					},
				},
				voiceSubscribers: make(map[uint64]VoiceEventFunc),
			}

			tt.apply(c, oldClient, currentClient)

			session := c.sessions["modem-1"]
			if session.client != currentClient {
				t.Fatal("stale session changed current client")
			}
			if session.phase != tt.wantPhase {
				t.Fatalf("phase = %q, want %q", session.phase, tt.wantPhase)
			}
		})
	}
}

func TestStopDeletesPendingWebsheet(t *testing.T) {
	tests := []struct {
		name string
		stop func(*coordinator)
	}{
		{
			name: "stop",
			stop: func(c *coordinator) {
				c.stop(t.Context(), "modem-1")
			},
		},
		{
			name: "stop async",
			stop: func(c *coordinator) {
				c.stopAsync(t.Context(), "modem-1")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			broker := websheet.New(websheet.Config{AllowPrivateHosts: true})
			sheet, err := broker.Create(t.Context(), websheet.Request{URL: "http://127.0.0.1/setup"})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			info := sheet.Info()
			c := &coordinator{
				websheets: broker,
				sessions: map[string]*sessionState{
					"modem-1": {
						websheet: sheet,
					},
				},
				voiceSubscribers: make(map[uint64]VoiceEventFunc),
			}

			tt.stop(c)

			if _, err := broker.Get(info.ID); !errors.Is(err, websheet.ErrNotFound) {
				t.Fatalf("Get() error = %v, want %v", err, websheet.ErrNotFound)
			}
		})
	}
}

func TestAttachWebsheetDeletesStaleSession(t *testing.T) {
	tests := []struct {
		name       string
		sessions   map[string]*sessionState
		sessionID  uint64
		wantStored bool
	}{
		{
			name: "current session",
			sessions: map[string]*sessionState{
				"modem-1": {id: 2},
			},
			sessionID:  2,
			wantStored: true,
		},
		{
			name: "stale session",
			sessions: map[string]*sessionState{
				"modem-1": {id: 2},
			},
			sessionID: 1,
		},
		{
			name:      "detached session",
			sessions:  make(map[string]*sessionState),
			sessionID: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			broker := websheet.New(websheet.Config{AllowPrivateHosts: true})
			sheet, err := broker.Create(t.Context(), websheet.Request{URL: "http://127.0.0.1/setup"})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			info := sheet.Info()
			c := &coordinator{
				websheets: broker,
				sessions:  tt.sessions,
			}

			c.attachWebsheet("modem-1", tt.sessionID, sheet)

			_, err = broker.Get(info.ID)
			if tt.wantStored {
				if err != nil {
					t.Fatalf("Get() error = %v, want stored websheet", err)
				}
				if c.sessions["modem-1"].websheet != sheet {
					t.Fatal("current session websheet was not stored")
				}
				return
			}
			if !errors.Is(err, websheet.ErrNotFound) {
				t.Fatalf("Get() error = %v, want %v", err, websheet.ErrNotFound)
			}
			if session := c.sessions["modem-1"]; session != nil && session.websheet != nil {
				t.Fatal("stale websheet was stored on current session")
			}
		})
	}
}

func TestMarkDisconnectedFailsOpenCalls(t *testing.T) {
	client := &imsgo.Client{}
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				client: client,
				phase:  sessionPhaseConnected,
				calls: map[string]*voiceCallState{
					"ringing": {
						info: VoiceCall{ID: "ringing", State: string(imsvoice.CallStateRinging)},
					},
					"answering": {
						info: VoiceCall{ID: "answering", State: string(imsvoice.CallStateAnswering)},
					},
					"active": {
						info: VoiceCall{ID: "active", State: string(imsvoice.CallStateActive)},
					},
					"ended": {
						info: VoiceCall{ID: "ended", State: string(imsvoice.CallStateEnded)},
					},
				},
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}
	var events []VoiceEvent
	unsubscribe := c.SubscribeVoiceEvents(func(event VoiceEvent) {
		events = append(events, event)
	})
	defer unsubscribe()

	c.markDisconnected("modem-1", 0, client)

	session := c.sessions["modem-1"]
	if session.client != nil {
		t.Fatal("disconnected session retained its client")
	}
	if session.phase != sessionPhaseDisconnected {
		t.Fatalf("session phase = %q, want %q", session.phase, sessionPhaseDisconnected)
	}
	for _, id := range []string{"ringing", "answering", "active"} {
		call := session.calls[id].info
		if call.State != string(imsvoice.CallStateFailed) {
			t.Fatalf("call %s state = %q, want failed", id, call.State)
		}
		if call.Reason != "wifi calling disconnected" {
			t.Fatalf("call %s reason = %q, want wifi calling disconnected", id, call.Reason)
		}
		if call.EndedAt.IsZero() || call.UpdatedAt.IsZero() {
			t.Fatalf("call %s times = ended %v updated %v, want set", id, call.EndedAt, call.UpdatedAt)
		}
	}
	if got := session.calls["ended"].info.State; got != string(imsvoice.CallStateEnded) {
		t.Fatalf("ended call state = %q, want ended", got)
	}

	gotIDs := make([]string, 0, len(events))
	for _, event := range events {
		gotIDs = append(gotIDs, event.Call.ID)
	}
	sort.Strings(gotIDs)
	if want := []string{"active", "answering", "ringing"}; !slices.Equal(gotIDs, want) {
		t.Fatalf("event ids = %v, want %v", gotIDs, want)
	}
}

func TestMarkDisconnectedIgnoresStaleClient(t *testing.T) {
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				client: &imsgo.Client{},
				phase:  sessionPhaseConnected,
				calls: map[string]*voiceCallState{
					"active": {
						info: VoiceCall{ID: "active", State: string(imsvoice.CallStateActive)},
					},
				},
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}
	c.markDisconnected("modem-1", 0, &imsgo.Client{})

	session := c.sessions["modem-1"]
	if session.phase != sessionPhaseConnected {
		t.Fatal("stale client disconnected the active session")
	}
	if got := session.calls["active"].info.State; got != string(imsvoice.CallStateActive) {
		t.Fatalf("active call state = %q, want active", got)
	}
}

func TestMapClientConnectionErrorMarksSessionDisconnected(t *testing.T) {
	client := &imsgo.Client{}
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				client: client,
				phase:  sessionPhaseConnected,
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}

	err := c.handleClientDisconnected("modem-1", client, errors.Join(errors.New("sending SMS"), imsgo.ErrClientNotConnected))

	if !errors.Is(err, ErrNotConnected) {
		t.Fatalf("handleClientDisconnected() error = %v, want %v", err, ErrNotConnected)
	}
	session := c.sessions["modem-1"]
	if session.client != nil {
		t.Fatal("disconnected session retained its client")
	}
	if session.phase != sessionPhaseDisconnected {
		t.Fatalf("phase = %q, want %q", session.phase, sessionPhaseDisconnected)
	}
}

func TestStopFailsOpenCallsBeforeRemovingSession(t *testing.T) {
	cancelled := false
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				cancel: func() {
					cancelled = true
				},
				phase: sessionPhaseConnected,
				calls: map[string]*voiceCallState{
					"active": {
						info: VoiceCall{ID: "active", State: string(imsvoice.CallStateActive)},
					},
				},
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}
	var events []VoiceEvent
	unsubscribe := c.SubscribeVoiceEvents(func(event VoiceEvent) {
		events = append(events, event)
	})
	defer unsubscribe()

	c.stop(t.Context(), "modem-1")

	if !cancelled {
		t.Fatal("session was not cancelled")
	}
	if _, ok := c.sessions["modem-1"]; ok {
		t.Fatal("session was not removed")
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if events[0].Call.ID != "active" || events[0].Call.State != string(imsvoice.CallStateFailed) {
		t.Fatalf("event = %+v, want failed active call", events[0])
	}
}

func TestRetiredVoLTESessionSkipsModemPreparation(t *testing.T) {
	modem := qmiTestModem("modem-1")
	target := modem.SIMIdentity()
	modem.InvalidateSIMActivation()
	c := &coordinator{
		access: AccessVoLTE,
		managedVoLTE: managedVoLTEOps{openDevice: func(*mmodem.Modem) (managedVoLTEDevice, error) {
			t.Fatal("retired VoLTE session opened the modem")
			return nil, nil
		}},
	}
	session := &sessionState{modem: modem, id: 1, profileID: target.ICCID, numberTarget: target}
	if err := c.connectLoop(t.Context(), session); err != nil {
		t.Fatalf("connectLoop() error = %v", err)
	}
}

func TestRestartWaitsForDetachedSessionBeforeStartingReplacement(t *testing.T) {
	replacementStarted := make(chan struct{})
	managedVoLTE := managedVoLTEOps{openDevice: func(*mmodem.Modem) (managedVoLTEDevice, error) {
		close(replacementStarted)
		return &fakeManagedVoLTEDevice{statusErr: errors.New("stop replacement")}, nil
	}}

	oldDone := make(chan struct{})
	oldCancelled := make(chan struct{})
	c := &coordinator{
		access:       AccessVoLTE,
		managedVoLTE: managedVoLTE,
		sessions: map[string]*sessionState{
			"modem-1": {
				id:     1,
				cancel: func() { close(oldCancelled) },
				done:   oldDone,
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}
	modem := &mmodem.Modem{
		EquipmentIdentifier: "modem-1",
		Ports: []mmodem.ModemPort{{
			Device:   "cdc-wdm0",
			PortType: wwanmodem.PortMBIM,
		}},
	}
	restartDone := make(chan struct{})
	go func() {
		c.restart(t.Context(), modem, "profile-1")
		close(restartDone)
	}()

	select {
	case <-oldCancelled:
	case <-time.After(time.Second):
		t.Fatal("old session was not cancelled")
	}
	select {
	case <-replacementStarted:
		t.Fatal("replacement started before old session stopped")
	default:
	}
	select {
	case <-restartDone:
		t.Fatal("restart returned before old session stopped")
	default:
	}

	close(oldDone)
	select {
	case <-replacementStarted:
	case <-time.After(time.Second):
		t.Fatal("replacement did not start after old session stopped")
	}
	select {
	case <-restartDone:
	case <-time.After(time.Second):
		t.Fatal("restart did not return after starting replacement")
	}
	c.stop(t.Context(), modem.EquipmentIdentifier)
}

func TestStopAllWaitsForDetachedAsyncSession(t *testing.T) {
	done := make(chan struct{})
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				modem: &mmodem.Modem{EquipmentIdentifier: "modem-1"},
				done:  done,
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}

	c.stopAsync(t.Context(), "modem-1")
	stopped := make(chan error, 1)
	go func() {
		_, err := c.stopAll(t.Context())
		stopped <- err
	}()
	select {
	case err := <-stopped:
		t.Fatalf("stopAll() returned before detached session stopped: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	close(done)
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stopAll() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("stopAll() did not return after detached session stopped")
	}

	c.start(t.Context(), &mmodem.Modem{EquipmentIdentifier: "modem-2"}, "profile-2")
	c.mu.Lock()
	started := c.sessions["modem-2"] != nil
	c.mu.Unlock()
	if started {
		t.Fatal("start() accepted a new session after shutdown began")
	}
}

func TestStopAllContextHonorsCleanupDeadline(t *testing.T) {
	done := make(chan struct{})
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				modem: &mmodem.Modem{EquipmentIdentifier: "modem-1"},
				done:  done,
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := c.stopAllContext(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stopAllContext() error = %v, want context deadline", err)
	}
	close(done)
}

type shutdownReader struct {
	fakeUSIMReader
	started chan struct{}
	release <-chan struct{}
	err     error
}

func (r *shutdownReader) Close() error {
	close(r.started)
	if r.release != nil {
		<-r.release
	}
	return r.err
}

func startTestClientSession(t *testing.T, c *coordinator, session *sessionState) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	session.cancel = cancel
	session.done = done
	client := session.client
	c.mu.Lock()
	c.sessions[session.modem.EquipmentIdentifier] = session
	c.mu.Unlock()
	go func() {
		defer close(done)
		_, session.closeErr = c.runClient(ctx, session, &connectedIMS{client: client, ussd: client.USSD().Events()})
	}()
}

func TestStopAllStartsEveryClientCloseBeforeWaiting(t *testing.T) {
	tests := []struct {
		name     string
		sessions int
	}{
		{name: "two sessions", sessions: 2},
		{name: "three sessions", sessions: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			release := make(chan struct{})
			var sessions []*sessionState
			t.Cleanup(func() {
				close(release)
				for _, session := range sessions {
					session.cancel()
					<-session.done
				}
			})
			c := &coordinator{sessions: make(map[string]*sessionState)}
			readers := make([]*shutdownReader, tt.sessions)
			for i := range tt.sessions {
				imei := fmt.Sprintf("%015d", i+1)
				reader := &shutdownReader{started: make(chan struct{}), release: release}
				client, err := imsgo.New(reader, modemClientConfigForIMEI(imei, AccessWiFiCalling))
				if err != nil {
					t.Fatal(err)
				}
				readers[i] = reader
				session := &sessionState{
					modem:  &mmodem.Modem{EquipmentIdentifier: imei},
					client: client,
				}
				sessions = append(sessions, session)
				startTestClientSession(t, c, session)
			}
			done := make(chan error, 1)
			go func() {
				_, err := c.stopAllContext(ctx)
				done <- err
			}()
			for i, reader := range readers {
				select {
				case <-reader.started:
				case <-ctx.Done():
					t.Fatalf("reader %d was not closed before the shared deadline", i)
				}
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("stopAllContext() = %v, want canceled wait", err)
				}
			case <-time.After(time.Second):
				t.Fatal("stopAllContext() did not honor cancellation")
			}
		})
	}
}

func TestCloseSessionRetainsIdentityAndError(t *testing.T) {
	readerErr := errors.New("reader close")
	tests := []struct {
		name string
		err  error
	}{
		{name: "reader failure", err: readerErr},
		{name: "reader deadline", err: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const imei = "123456789012345"
			reader := &shutdownReader{started: make(chan struct{}), err: tt.err}
			client, err := imsgo.New(reader, modemClientConfigForIMEI(imei, AccessWiFiCalling))
			if err != nil {
				t.Fatal(err)
			}
			session := &sessionState{
				id: 7, generation: 4,
				modem:  &mmodem.Modem{EquipmentIdentifier: imei},
				client: client,
			}
			c := &coordinator{sessions: make(map[string]*sessionState)}
			startTestClientSession(t, c, session)
			// The owner can finish Close before the coordinator joins it.
			session.cancel()
			<-session.done
			err = closeSessionContext(t.Context(), session)
			if !errors.Is(err, tt.err) {
				t.Fatalf("closeSessionContext() = %v, want %v", err, tt.err)
			}
			for _, want := range []string{imei, "generation=4", "session=7", "closing reader"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("closeSessionContext() = %v, missing %q", err, want)
				}
			}
		})
	}
}

func TestExpiredCleanupStillClosesClient(t *testing.T) {
	tests := []struct {
		name     string
		deadline bool
	}{
		{name: "canceled"},
		{name: "deadline exceeded", deadline: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if tt.deadline {
				ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				defer cancel()
			}
			reader := &shutdownReader{started: make(chan struct{})}
			client, err := imsgo.New(reader, modemClientConfigForIMEI("123456789012345", AccessWiFiCalling))
			if err != nil {
				t.Fatal(err)
			}
			session := &sessionState{modem: &mmodem.Modem{EquipmentIdentifier: "123456789012345"}, client: client}
			c := &coordinator{sessions: make(map[string]*sessionState)}
			startTestClientSession(t, c, session)
			t.Cleanup(func() {
				session.cancel()
				<-session.done
			})
			if err := closeSessionContext(ctx, session); err != nil && !errors.Is(err, ctx.Err()) {
				t.Errorf("closeSessionContext() = %v, want %v or completed close", err, ctx.Err())
			}
			select {
			case <-reader.started:
			case <-time.After(time.Second):
				t.Fatal("expired cleanup skipped client.Close")
			}
			if err := waitSessionContext(t.Context(), session); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestWaitSessionPrefersCompletedResult(t *testing.T) {
	closeErr := errors.New("close reader")
	tests := []struct {
		name string
		err  error
	}{
		{name: "successful cleanup"},
		{name: "failed cleanup", err: closeErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			done := make(chan struct{})
			close(done)
			session := &sessionState{done: done, closeErr: tt.err}
			for range 20 {
				if err := waitSessionContext(ctx, session); !errors.Is(err, tt.err) {
					t.Fatalf("waitSessionContext() = %v, want %v", err, tt.err)
				}
			}
		})
	}
}

func TestStopAllWaitsForSynchronouslyDetachedSession(t *testing.T) {
	done := make(chan struct{})
	cancelled := make(chan struct{})
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				modem:  &mmodem.Modem{EquipmentIdentifier: "modem-1"},
				cancel: func() { close(cancelled) },
				done:   done,
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}

	stopDone := make(chan struct{})
	go func() {
		c.stop(t.Context(), "modem-1")
		close(stopDone)
	}()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("stop() did not cancel the detached session")
	}

	shutdownDone := make(chan error, 1)
	go func() {
		_, err := c.stopAll(t.Context())
		shutdownDone <- err
	}()
	select {
	case err := <-shutdownDone:
		t.Fatalf("stopAll() returned before synchronously detached session stopped: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	close(done)
	select {
	case <-stopDone:
	case <-time.After(time.Second):
		t.Fatal("stop() did not return after detached session stopped")
	}
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("stopAll() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("stopAll() did not return after synchronously detached session stopped")
	}
}

func TestStopAllIgnoresCompletedDetachedSessionCleanupErrors(t *testing.T) {
	historicalErr := errors.New("close completed session")
	c := &coordinator{
		sessions:         make(map[string]*sessionState),
		cleanupErr:       historicalErr,
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}

	_, err := c.stopAll(t.Context())
	if err != nil {
		t.Fatalf("stopAll() error = %v, want nil", err)
	}
}

func TestStopAllReturnsInFlightDetachedSessionCleanupErrors(t *testing.T) {
	wantErr := errors.New("close in-flight session")
	c := &coordinator{
		sessions:         make(map[string]*sessionState),
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}
	c.cleanupWG.Add(1)

	stopped := make(chan error, 1)
	go func() {
		_, err := c.stopAll(t.Context())
		stopped <- err
	}()

	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		closing := c.closing
		c.mu.Unlock()
		if closing {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("stopAll() did not begin shutdown")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	c.completeDetachedSession(wantErr, true)

	select {
	case err := <-stopped:
		if !errors.Is(err, wantErr) {
			t.Fatalf("stopAll() error = %v, want %v", err, wantErr)
		}
	case <-time.After(time.Second):
		t.Fatal("stopAll() did not return after detached cleanup completed")
	}
}

func TestDisconnectRemovesSessionAndFailsOpenCalls(t *testing.T) {
	cancelled := false
	c := &coordinator{
		sessions: map[string]*sessionState{
			"modem-1": {
				cancel: func() {
					cancelled = true
				},
				phase: sessionPhaseConnected,
				calls: map[string]*voiceCallState{
					"active": {
						info: VoiceCall{ID: "active", State: string(imsvoice.CallStateActive)},
					},
				},
			},
		},
		voiceSubscribers: make(map[uint64]VoiceEventFunc),
	}
	var events []VoiceEvent
	unsubscribe := c.SubscribeVoiceEvents(func(event VoiceEvent) {
		events = append(events, event)
	})
	defer unsubscribe()

	err := c.Disconnect(t.Context(), &mmodem.Modem{EquipmentIdentifier: "modem-1"})

	if err != nil {
		t.Fatalf("Disconnect() error = %v", err)
	}
	if !cancelled {
		t.Fatal("session was not cancelled")
	}
	if _, ok := c.sessions["modem-1"]; ok {
		t.Fatal("session was not removed")
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if events[0].Call.ID != "active" || events[0].Call.State != string(imsvoice.CallStateFailed) {
		t.Fatalf("event = %+v, want failed active call", events[0])
	}
}

func TestDisconnectIsIdempotent(t *testing.T) {
	c := &coordinator{sessions: make(map[string]*sessionState)}

	if err := c.Disconnect(t.Context(), &mmodem.Modem{EquipmentIdentifier: "modem-1"}); err != nil {
		t.Fatalf("Disconnect() error = %v", err)
	}
	if err := c.Disconnect(t.Context(), nil); err != nil {
		t.Fatalf("Disconnect(nil) error = %v", err)
	}
}

func TestStopByDeviceStopsMatchingGeneration(t *testing.T) {
	tests := []struct {
		name          string
		deviceKey     string
		generation    uint64
		wantRemaining string
	}{
		{
			name:          "removes matching device generation",
			deviceKey:     "/devices/modem-1",
			generation:    1,
			wantRemaining: "modem-2",
		},
		{
			name:          "ignores unknown device",
			deviceKey:     "/devices/modem-3",
			generation:    1,
			wantRemaining: "modem-1,modem-2",
		},
		{
			name:          "ignores stale generation",
			deviceKey:     "/devices/modem-1",
			generation:    2,
			wantRemaining: "modem-1,modem-2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cancelled := make(map[string]bool)
			session := func(modemID, deviceKey string) *sessionState {
				return &sessionState{
					cancel: func() {
						cancelled[modemID] = true
					},
					deviceKey:  deviceKey,
					generation: 1,
					profileID:  modemID + "-profile",
					client:     nil,
					phase:      sessionPhaseConnected,
				}
			}
			c := &coordinator{sessions: map[string]*sessionState{
				"modem-1": session("modem-1", "/devices/modem-1"),
				"modem-2": session("modem-2", "/devices/modem-2"),
			}}

			c.stopByDevice(t.Context(), tt.deviceKey, tt.generation)

			gotRemaining := sessionKeys(c.sessions)
			if gotRemaining != tt.wantRemaining {
				t.Fatalf("remaining sessions = %q, want %q", gotRemaining, tt.wantRemaining)
			}
			if tt.deviceKey == "/devices/modem-1" && tt.generation == 1 && !cancelled["modem-1"] {
				t.Fatal("matching session was not cancelled")
			}
		})
	}
}

func sessionKeys(sessions map[string]*sessionState) string {
	return strings.Join(slices.Sorted(maps.Keys(sessions)), ",")
}
