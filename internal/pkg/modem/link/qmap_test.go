package link

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/common"
	"github.com/damonto/wwan-go/qcom/idl/wda"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

func TestOpenQMAPSessionsRejectsMismatchedCallParameters(t *testing.T) {
	tests := []struct {
		name    string
		configs []QMAPConfig
		want    string
	}{
		{
			name: "APN",
			configs: []QMAPConfig{
				{APN: "internet", IPPreference: wds.IPFamilyPrefIPv4, MuxID: 1},
				{APN: "ims", IPPreference: wds.IPFamilyPrefIPv6, MuxID: 1},
			},
			want: "uses APN",
		},
		{
			name: "profile",
			configs: []QMAPConfig{
				{APN: "internet", IPPreference: wds.IPFamilyPrefIPv4, ProfileIndex: 4, MuxID: 1},
				{APN: "internet", IPPreference: wds.IPFamilyPrefIPv6, ProfileIndex: 6, MuxID: 1},
			},
			want: "uses profile",
		},
		{
			name: "family",
			configs: []QMAPConfig{
				{APN: "internet", IPPreference: wds.IPFamilyPrefIPv4, MuxID: 1},
				{APN: "internet", IPPreference: wds.IPFamilyPrefIPv4, MuxID: 1},
			},
			want: "IPv4 session is duplicated",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := OpenQMAPSessions(t.Context(), nil, tt.configs)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("OpenQMAPSessions() error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestQMAPSessionCopiesShareCloseLifecycle(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("close client")
	closeCalls := 0
	session := QMAPSession{state: &qmapSessionState{closeClient: func() error {
		closeCalls++
		return wantErr
	}}}
	copy := session

	if err := session.Close(); !errors.Is(err, wantErr) {
		t.Fatalf("QMAPSession.Close() error = %v, want %v", err, wantErr)
	}
	if err := copy.Close(); !errors.Is(err, wantErr) {
		t.Fatalf("copied QMAPSession.Close() error = %v, want %v", err, wantErr)
	}
	if closeCalls != 1 {
		t.Fatalf("shared client close calls = %d, want 1", closeCalls)
	}
}

func TestNonQMAPLinkLayerForRawIP(t *testing.T) {
	tests := []struct {
		name    string
		rawIP   string
		want    wda.LinkLayerProtocol
		wantErr bool
	}{
		{name: "current Ethernet still prefers raw IP", rawIP: "N\n", want: wda.LinkLayerIPMode},
		{name: "raw IP framing", rawIP: "Y\n", want: wda.LinkLayerIPMode},
		{name: "invalid state", rawIP: "maybe", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := nonQMAPLinkLayerForRawIP(tt.rawIP)
			if (err != nil) != tt.wantErr {
				t.Fatalf("nonQMAPLinkLayerForRawIP() error = %v, wantErr %t", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("nonQMAPLinkLayerForRawIP() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestNonQMAPLinkLayerForFlags(t *testing.T) {
	tests := []struct {
		name  string
		flags net.Flags
		want  wda.LinkLayerProtocol
	}{
		{name: "point-to-point fallback", flags: net.FlagPointToPoint | net.FlagUp, want: wda.LinkLayerIPMode},
		{name: "Ethernet fallback", flags: net.FlagBroadcast, want: wda.LinkLayerEthernetMode},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := nonQMAPLinkLayerForFlags(tt.flags); got != tt.want {
				t.Fatalf("nonQMAPLinkLayerForFlags() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSyncNonQMAPHostDataFormat(t *testing.T) {
	tests := []struct {
		name        string
		linkLayer   wda.LinkLayerProtocol
		passThrough bool
		wantRawIP   string
	}{
		{name: "raw IP disables pass-through", linkLayer: wda.LinkLayerIPMode, passThrough: true, wantRawIP: "Y"},
		{name: "Ethernet without pass-through attribute", linkLayer: wda.LinkLayerEthernetMode, wantRawIP: "N"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			qmiDir := t.TempDir()
			rawIPPath := filepath.Join(qmiDir, "raw_ip")
			if err := os.WriteFile(rawIPPath, []byte("N"), 0o644); err != nil {
				t.Fatalf("create raw_ip: %v", err)
			}
			passThroughPath := filepath.Join(qmiDir, "pass_through")
			if tt.passThrough {
				if err := os.WriteFile(passThroughPath, []byte("Y"), 0o644); err != nil {
					t.Fatalf("create pass_through: %v", err)
				}
			}

			if err := syncNonQMAPHostDataFormat(qmiDir, tt.linkLayer); err != nil {
				t.Fatalf("syncNonQMAPHostDataFormat() error = %v", err)
			}
			rawIP, err := os.ReadFile(rawIPPath)
			if err != nil {
				t.Fatalf("read raw_ip: %v", err)
			}
			if got := string(rawIP); got != tt.wantRawIP {
				t.Fatalf("raw_ip = %q, want %q", got, tt.wantRawIP)
			}
			if tt.passThrough {
				passThrough, err := os.ReadFile(passThroughPath)
				if err != nil {
					t.Fatalf("read pass_through: %v", err)
				}
				if got := string(passThrough); got != "N" {
					t.Fatalf("pass_through = %q, want N", got)
				}
			}
		})
	}
}

func TestQMAPEndpointUsesPrimaryControlPortAndItsInterface(t *testing.T) {
	modem := &mmodem.Modem{
		PrimaryPort: "/dev/wwan0qmi1",
		Ports: []mmodem.ModemPort{
			{PortType: wwanmodem.PortQMI, Device: "/dev/wwan0qmi0"},
			{PortType: wwanmodem.PortQMI, Device: "/dev/wwan0qmi1"},
			{PortType: wwanmodem.PortNetwork, Device: "wwan0", ControlPath: "/dev/wwan0qmi0"},
			{PortType: wwanmodem.PortNetwork, Device: "wwan1", ControlPath: "/dev/wwan0qmi1"},
		},
	}

	got, err := qmapParentInterface(modem)
	if err != nil {
		t.Fatalf("qmapParentInterface() error = %v", err)
	}
	if got != "wwan1" {
		t.Fatalf("qmapParentInterface() = %q, want wwan1", got)
	}
}

func TestQMAPEndpointRejectsMissingPrimaryPort(t *testing.T) {
	modem := &mmodem.Modem{
		PrimaryPort: "/dev/ttyUSB0",
		Ports: []mmodem.ModemPort{
			{PortType: wwanmodem.PortQMI, Device: "/dev/wwan0qmi0"},
			{PortType: wwanmodem.PortQMI, Device: "/dev/wwan0qmi1"},
		},
	}

	if _, err := qmapParentInterface(modem); !errors.Is(err, wwan.ErrUnsupported) {
		t.Fatalf("qmapParentInterface() error = %v, want %v", err, wwan.ErrUnsupported)
	}
}

func TestRestoreNonQMAPWDADataFormat(t *testing.T) {
	endpoint := &wda.DataEpIDType{EpType: common.DataEpTypeHsusb, IfaceID: 4}
	rawIP := testWDADataFormat(wda.LinkLayerIPMode)
	ethernet := testWDADataFormat(wda.LinkLayerEthernetMode)

	tests := []struct {
		name             string
		endpoint         *wda.DataEpIDType
		defaultResults   []testWDAResult
		endpointResults  []testWDAResult
		setResults       []error
		wantSetEndpoints []bool
		wantErr          bool
	}{
		{
			name:           "already configured",
			defaultResults: []testWDAResult{{format: rawIP}},
		},
		{
			name: "missing downlink aggregation needs an explicit disable",
			defaultResults: []testWDAResult{
				{format: &wda.GetDataFormatResponse{LinkProt: new(wda.LinkLayerIPMode), UlDataAggregationProtocol: new(wda.UlDataAggDisabled)}},
				{format: rawIP},
			},
			setResults:       []error{nil},
			wantSetEndpoints: []bool{false},
		},
		{
			name:             "sets and verifies default endpoint",
			defaultResults:   []testWDAResult{{format: ethernet}, {format: rawIP}},
			setResults:       []error{nil},
			wantSetEndpoints: []bool{false},
		},
		{
			name:             "get retries with endpoint",
			endpoint:         endpoint,
			defaultResults:   []testWDAResult{{err: qcom.QMIErrorMissingArgument}},
			endpointResults:  []testWDAResult{{format: ethernet}, {format: rawIP}},
			setResults:       []error{nil},
			wantSetEndpoints: []bool{true},
		},
		{
			name:             "set retries with endpoint",
			endpoint:         endpoint,
			defaultResults:   []testWDAResult{{format: ethernet}},
			endpointResults:  []testWDAResult{{format: rawIP}},
			setResults:       []error{qcom.QMIErrorMissingArgument, nil},
			wantSetEndpoints: []bool{false, true},
		},
		{
			name:             "rejects verification mismatch",
			defaultResults:   []testWDAResult{{format: ethernet}, {format: ethernet}},
			setResults:       []error{nil},
			wantSetEndpoints: []bool{false},
			wantErr:          true,
		},
		{
			name:           "missing endpoint remains an error",
			defaultResults: []testWDAResult{{err: qcom.QMIErrorMissingArgument}},
			wantErr:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &testWDADataFormatter{
				defaultResults:  tt.defaultResults,
				endpointResults: tt.endpointResults,
				setResults:      tt.setResults,
			}
			err := restoreNonQMAPWDADataFormat(t.Context(), client, wda.LinkLayerIPMode, tt.endpoint)
			if (err != nil) != tt.wantErr {
				t.Fatalf("restoreNonQMAPWDADataFormat() error = %v, wantErr %t", err, tt.wantErr)
			}
			if len(client.setConfigs) != len(tt.wantSetEndpoints) {
				t.Fatalf("SetWDADataFormat() calls = %d, want %d", len(client.setConfigs), len(tt.wantSetEndpoints))
			}
			for i, wantEndpoint := range tt.wantSetEndpoints {
				req := client.setConfigs[i]
				if req.LinkProt == nil || *req.LinkProt != wda.LinkLayerIPMode ||
					req.UlDataAggregationProtocol == nil || *req.UlDataAggregationProtocol != wda.UlDataAggDisabled ||
					req.DlDataAggregationProtocol == nil || *req.DlDataAggregationProtocol != wda.DlDataAggDisabled {
					t.Fatalf("set request %d did not explicitly disable aggregation in raw-IP mode: %+v", i, req)
				}
				gotEndpoint := req.EpID != nil
				if gotEndpoint != wantEndpoint {
					t.Fatalf("SetWDADataFormat() call %d endpoint = %t, want %t", i, gotEndpoint, wantEndpoint)
				}
			}
		})
	}
}

type testWDAResult struct {
	format *wda.GetDataFormatResponse
	err    error
}

type testWDADataFormatter struct {
	defaultResults  []testWDAResult
	endpointResults []testWDAResult
	setResults      []error
	setConfigs      []wda.SetDataFormatRequest
}

func (f *testWDADataFormatter) getFormat(_ context.Context, endpoint *wda.DataEpIDType) (*wda.GetDataFormatResponse, error) {
	if endpoint == nil {
		return popTestWDAResult(&f.defaultResults)
	}
	return popTestWDAResult(&f.endpointResults)
}

func (f *testWDADataFormatter) setFormat(_ context.Context, config *wda.SetDataFormatRequest) error {
	f.setConfigs = append(f.setConfigs, *config)
	if len(f.setResults) == 0 {
		return errors.New("unexpected WDA set call")
	}
	err := f.setResults[0]
	f.setResults = f.setResults[1:]
	return err
}

func popTestWDAResult(results *[]testWDAResult) (*wda.GetDataFormatResponse, error) {
	if len(*results) == 0 {
		return nil, errors.New("unexpected WDA call")
	}
	result := (*results)[0]
	*results = (*results)[1:]
	return result.format, result.err
}

func testWDADataFormat(linkLayer wda.LinkLayerProtocol) *wda.GetDataFormatResponse {
	return &wda.GetDataFormatResponse{
		LinkProt:                  &linkLayer,
		UlDataAggregationProtocol: new(wda.UlDataAggDisabled),
		DlDataAggregationProtocol: new(wda.DlDataAggDisabled),
	}
}

func TestMatchQMAPMuxInterface(t *testing.T) {
	tests := []struct {
		name       string
		muxID      uint8
		ids        []uint8
		interfaces []qmapMuxInterface
		want       string
		wantErr    bool
	}{
		{
			name:  "dense mux IDs",
			muxID: 2,
			ids:   []uint8{1, 2, 3},
			interfaces: []qmapMuxInterface{
				{name: "qmimux0", index: 10},
				{name: "qmimux1", index: 11},
				{name: "qmimux2", index: 12},
			},
			want: "qmimux1",
		},
		{
			name:  "sparse mux IDs use creation order",
			muxID: 3,
			ids:   []uint8{1, 3},
			interfaces: []qmapMuxInterface{
				{name: "qmimux0", index: 10},
				{name: "qmimux1", index: 11},
			},
			want: "qmimux1",
		},
		{
			name:  "missing mux",
			muxID: 2,
			ids:   []uint8{1, 3},
			interfaces: []qmapMuxInterface{
				{name: "qmimux0", index: 10},
				{name: "qmimux1", index: 11},
			},
			wantErr: true,
		},
		{
			name:       "mismatched counts",
			muxID:      1,
			ids:        []uint8{1, 3},
			interfaces: []qmapMuxInterface{{name: "qmimux0", index: 10}},
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := matchQMAPMuxInterface(tt.muxID, tt.ids, tt.interfaces)
			if tt.wantErr {
				if err == nil {
					t.Fatal("matchQMAPMuxInterface() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("matchQMAPMuxInterface() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("matchQMAPMuxInterface() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestQMAPDualStackSharesProfileInRequestOrder(t *testing.T) {
	configs := []QMAPConfig{
		{APN: " internet ", IPPreference: wds.IPFamilyPrefIPv6},
		{APN: "INTERNET", IPPreference: wds.IPFamilyPrefIPv4, ProfileIndex: 7},
	}
	profile, err := validateQMAPConfigs(configs)
	if err != nil || profile != 7 {
		t.Fatalf("profile = %d, err = %v", profile, err)
	}
	pdns, err := qmapPDNConfigs(t.Context(), nil, nil, configs, profile)
	if err != nil {
		t.Fatal(err)
	}
	for i, cfg := range configs {
		if pdns[i].IPPreference != cfg.IPPreference || pdns[i].ProfileIndex != 7 || pdns[i].APN != "internet" {
			t.Errorf("PDN %d = %+v", i, pdns[i])
		}
	}
}

func TestQMAPSessionOwnership(t *testing.T) {
	configs := []QMAPConfig{{IPPreference: wds.IPFamilyPrefIPv4}, {IPPreference: wds.IPFamilyPrefIPv6}}
	openErr := errors.New("open PDN")
	closeErr := errors.New("close QMI")
	for _, count := range []int{0, 1, 2} {
		opened := []qcom.PDNOpenResult{{Err: openErr}, {}}
		for i := range count {
			opened[i] = qcom.PDNOpenResult{Session: &qcom.PDNSession{}}
		}
		closed := 0
		results, err := adoptQMAPSessions("mux", configs, opened, func() error {
			closed++
			return closeErr
		})
		if count == 0 {
			if results != nil || closed != 1 || !errors.Is(err, openErr) || !errors.Is(err, closeErr) {
				t.Fatalf("all failed: results=%v, closed=%d, err=%v", results, closed, err)
			}
			continue
		}
		if err != nil || closed != 0 || len(results) != 2 {
			t.Fatalf("%d sessions: results=%v, closed=%d, err=%v", count, results, closed, err)
		}
		if count == 1 && (results[1].Err == nil || results[1].Session != nil) {
			t.Fatal("missing PDN must be a per-family failure")
		}
		for i := range count {
			if closed != 0 || results[i].Session == nil {
				t.Fatalf("session %d unavailable or client closed prematurely", i)
			}
			if err := results[i].Session.Close(); errors.Is(err, closeErr) != (i == count-1) {
				t.Fatalf("session %d: close error = %v", i, err)
			}
		}
		if closed != 1 {
			t.Fatalf("shared client closed %d times", closed)
		}
	}
}

func TestConcurrentQMAPCloseReleasesClientOnce(t *testing.T) {
	var closes atomic.Int32
	results, err := adoptQMAPSessions("mux", []QMAPConfig{{IPPreference: wds.IPFamilyPrefIPv4}, {IPPreference: wds.IPFamilyPrefIPv6}},
		[]qcom.PDNOpenResult{{Session: &qcom.PDNSession{}}, {Session: &qcom.PDNSession{}}}, func() error {
			closes.Add(1)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, result := range results {
		for range 4 {
			session := *result.Session
			wg.Go(func() {
				if err := session.Close(); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	if got := closes.Load(); got != 1 {
		t.Fatalf("shared client closed %d times", got)
	}
}
