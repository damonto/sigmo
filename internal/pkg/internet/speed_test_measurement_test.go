package internet

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

func TestParallelTransferBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var counts [2]atomic.Int32
	var total [2]atomic.Int64
	ready := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		phase := 0
		if r.Method == http.MethodPost {
			phase = 1
		}
		if counts[phase].Add(1) == 12 {
			close(ready[phase])
		}
		select {
		case <-ready[phase]:
		case <-ctx.Done():
			return
		}
		size, err := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
		if err != nil {
			t.Error(err)
			return
		}
		var n int64
		if phase == 0 {
			n, err = io.CopyN(w, speedTestPayload{}, size)
		} else {
			n, err = io.Copy(io.Discard, r.Body)
		}
		if err != nil || n != size {
			t.Errorf("phase %d: %d of %d bytes: %v", phase, n, size, err)
		}
		total[phase].Add(n)
	}))
	defer server.Close()
	result, err := measureInternetSpeed(ctx, server.Client(), server.URL, 10, SpeedTestMulti)
	if err != nil || result.Mode != "multi" || result.DownloadBPS <= 0 || result.UploadBPS <= 0 {
		t.Fatal(result, err)
	}
	for i, want := range []int64{8000000, 2000000} {
		if counts[i].Load() != 12 || total[i].Load() != want {
			t.Fatalf("phase %d: %d transfers, %d bytes", i, counts[i].Load(), total[i].Load())
		}
	}
}

func TestMultipathSpeedDialerChecksSourceBeforeSending(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	local := server.Listener.Addr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	if !local.Is4() {
		t.Skip("requires IPv4 loopback")
	}
	for _, tc := range []struct {
		secondary string
		allowed   bool
	}{
		{"192.0.2.2/32", false},
		{local.String() + "/32", true},
	} {
		connection := &Connection{DualDial: &DualDialStatus{
			IPv4:      DialActive,
			Primary:   DialPath{IPv4Addresses: []string{"192.0.2.1/32"}},
			Secondary: DialPath{IPv4Addresses: []string{tc.secondary}},
		}}
		client := &http.Client{Transport: &http.Transport{DialContext: multipathSpeedDialer(connection)}}
		resp, err := client.Get(server.URL)
		if resp != nil {
			resp.Body.Close()
		}
		client.CloseIdleConnections()
		if (err == nil) != tc.allowed || (hits.Load() == 1) != tc.allowed {
			t.Fatalf("source %s: hits=%d, error=%v", tc.secondary, hits.Load(), err)
		}
	}
}

func TestMultiSpeedTestRejectsChangedPaths(t *testing.T) {
	c, m, _ := speedTestConnection(t)
	q := c.sessions.qmapConnection(m)
	q.dual = &dualConnection{revision: 1}
	iccid := m.SIMIdentity().ICCID
	_, err := c.runSpeedTest(t.Context(), m, iccid, 10, func(_ context.Context, conn *Connection, _ SpeedTestSize) (storage.InternetSpeedTest, error) {
		if conn.DualDial == nil || conn.dialRevision != 1 {
			t.Fatal("missing dual dial snapshot")
		}
		q.dual.revision++
		return storage.InternetSpeedTest{Mode: "multi", DownloadBPS: 123, UploadBPS: 45, TestedAt: time.Now()}, nil
	})
	if !errors.Is(err, ErrNotConnected) {
		t.Fatalf("stale measurement returned %v", err)
	}
	if result, err := c.state.LatestInternetSpeedTest(t.Context(), iccid); err != nil || result != nil {
		t.Fatalf("saved a measurement across a path change: %v, %v", result, err)
	}
}

func TestMeasureInternetSpeed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		size          SpeedTestSize
		downloadSize  int64
		uploadSize    int64
		timeout       time.Duration
		uploadStatus  int
		downloadDelta int64
	}{
		{"10 MB", 10, 8_000_000, 2_000_000, time.Minute, http.StatusOK, 0},
		{"25 MB", 25, 20_000_000, 5_000_000, time.Minute, http.StatusOK, 0},
		{"50 MB", 50, 40_000_000, 10_000_000, 100 * time.Second, http.StatusOK, 0},
		{"100 MB", 100, 80_000_000, 20_000_000, 200 * time.Second, http.StatusOK, 0},
		{"upload failed", 25, 20_000_000, 5_000_000, time.Minute, http.StatusServiceUnavailable, 0},
		{"short download", 10, 8_000_000, 2_000_000, time.Minute, http.StatusOK, -1},
		{"oversized download", 10, 8_000_000, 2_000_000, time.Minute, http.StatusOK, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.size.timeout(); got != tt.timeout {
				t.Errorf("timeout = %v, want %v", got, tt.timeout)
			}
			var uploads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/__down":
					if r.Method != http.MethodGet || r.URL.Query().Get("bytes") != strconv.FormatInt(tt.downloadSize, 10) {
						t.Errorf("unexpected download request: %s %s", r.Method, r.URL)
					}
					_, _ = io.CopyN(w, speedTestPayload{}, tt.downloadSize+tt.downloadDelta)
				case "/__up":
					uploads.Add(1)
					if r.Method != http.MethodPost || r.ContentLength != tt.uploadSize {
						t.Errorf("upload = %s %d bytes", r.Method, r.ContentLength)
					}
					if got := r.URL.Query().Get("bytes"); got != strconv.FormatInt(tt.uploadSize, 10) {
						t.Errorf("upload bytes parameter = %q, want %d", got, tt.uploadSize)
					}
					if n, err := io.Copy(io.Discard, r.Body); err != nil || n != tt.uploadSize {
						t.Errorf("upload body = %d bytes, %v", n, err)
					}
					w.WriteHeader(tt.uploadStatus)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			result, err := measureInternetSpeed(t.Context(), srv.Client(), srv.URL, tt.size, SpeedTestSingle)
			if tt.downloadDelta == 0 && tt.uploadStatus == http.StatusOK {
				if err != nil || result.DownloadBPS <= 0 || result.UploadBPS <= 0 || result.TestedAt.IsZero() {
					t.Fatalf("measurement = %+v, %v", result, err)
				}
			} else if err == nil || result != (storage.InternetSpeedTest{}) {
				t.Fatalf("failed measurement = %+v, %v", result, err)
			}
			var wantUploads int32
			if tt.downloadDelta == 0 {
				wantUploads = 1
			}
			if got := uploads.Load(); got != wantUploads {
				t.Errorf("upload requests = %d, want %d", got, wantUploads)
			}
		})
	}
}

func TestRunSpeedTestKeepsLastSuccessfulResultForSIM(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	connector, modem, session := speedTestConnection(t)
	iccid := modem.SIMIdentity().ICCID
	previous := storage.InternetSpeedTest{Mode: "single", DownloadBPS: 12_000_000, UploadBPS: 2_000_000, TestedAt: time.Unix(1000, 0).UTC()}
	if err := connector.state.SaveInternetSpeedTest(ctx, iccid, previous); err != nil {
		t.Fatal(err)
	}
	latest := storage.InternetSpeedTest{Mode: "single", DownloadBPS: 32_000_000, UploadBPS: 4_000_000, TestedAt: time.Unix(2000, 0).UTC()}
	measurementErr := errors.New("upload unavailable")
	const size SpeedTestSize = 50
	failedMeasurement := func(context.Context, *Connection, SpeedTestSize) (storage.InternetSpeedTest, error) {
		return storage.InternetSpeedTest{}, measurementErr
	}
	if _, err := connector.runSpeedTest(ctx, modem, iccid, size, failedMeasurement); !errors.Is(err, measurementErr) {
		t.Fatalf("failed test: %v", err)
	}
	if status, err := connector.LatestSpeedTest(ctx, modem); err != nil || status.Result == nil || *status.Result != previous {
		t.Fatalf("latest result after failure = %+v, %v", status, err)
	}
	if _, err := connector.runSpeedTest(ctx, modem, "8986000000000000002", size, failedMeasurement); !errors.Is(err, mmodem.ErrSIMChanged) {
		t.Fatalf("stale SIM test: %v", err)
	}
	started, complete := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		_, err := connector.runSpeedTest(ctx, modem, iccid, size, func(ctx context.Context, connection *Connection, selected SpeedTestSize) (storage.InternetSpeedTest, error) {
			if selected != size {
				t.Errorf("measurement size = %v, want %v", selected, size)
			}
			if connection.InterfaceName != "test-wwan" || len(connection.DNS) != 1 || connection.DNS[0] != "192.0.2.1" {
				t.Errorf("wrong connection for measurement: %+v", connection)
			}
			close(started)
			select {
			case <-complete:
				return latest, nil
			case <-ctx.Done():
				return storage.InternetSpeedTest{}, ctx.Err()
			}
		})
		finished <- err
	}()
	select {
	case <-started:
	case err := <-finished:
		t.Fatalf("test did not start: %v", err)
	}
	if _, err := connector.runSpeedTest(ctx, modem, iccid, size, failedMeasurement); !errors.Is(err, ErrOperationInProgress) {
		t.Fatalf("parallel test: %v", err)
	}
	close(complete)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}

	if _, err := connector.runSpeedTest(ctx, modem, iccid, size, func(context.Context, *Connection, SpeedTestSize) (storage.InternetSpeedTest, error) {
		release, err := modem.ReserveSIMSlot(ctx)
		if err != nil {
			return storage.InternetSpeedTest{}, err
		}
		modem.InvalidateSIMActivation()
		release()
		return previous, nil
	}); !errors.Is(err, mmodem.ErrSIMChanged) {
		t.Fatalf("changed SIM activation: %v", err)
	}
	if _, err := connector.runSpeedTest(ctx, modem, iccid, size, func(ctx context.Context, _ *Connection, _ SpeedTestSize) (storage.InternetSpeedTest, error) {
		session.retire()
		<-ctx.Done()
		return previous, ctx.Err()
	}); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("retired connection: %v", err)
	}
	if status, err := connector.LatestSpeedTest(ctx, modem); err != nil || status.Result == nil || *status.Result != latest {
		t.Fatalf("latest result = %+v, %v", status, err)
	}
	other := &mmodem.Modem{EquipmentIdentifier: modem.EquipmentIdentifier, SIM: &mmodem.SIM{Identifier: "8986000000000000002"}}
	if status, err := connector.LatestSpeedTest(ctx, other); err != nil || status.ICCID != other.SIM.Identifier || status.Result != nil {
		t.Fatalf("result on another SIM = %+v, %v", status, err)
	}
}

func speedTestConnection(t *testing.T) (*Connector, *mmodem.Modem, *connectionDiagnostics) {
	t.Helper()
	connector, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatal(err)
	}
	connector.diagnostics.readLinkBytes = func(string) (netlink.LinkBytes, error) { return netlink.LinkBytes{}, nil }
	modem := &mmodem.Modem{EquipmentIdentifier: "test-modem", SIM: &mmodem.SIM{Identifier: "8986000000000000001"}}
	tracked := trackedConnection{activation: modem.SIMIdentity(), interfaceName: "test-wwan", carrierDNS: []string{"192.0.2.1"}}
	connector.diagnostics.startConnectionMonitoring(&tracked)
	connector.sessions.modems[modem.EquipmentIdentifier] = &modemState{qmap: &qmapConnection{modem: modem, primary: qmapPDN{tracked: tracked}}}
	t.Cleanup(tracked.diagnostics.retire)
	return connector, modem, tracked.diagnostics
}

func TestMultipathSpeedDialerUsesOnlyActiveFamilies(t *testing.T) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("IPv6 loopback is unavailable", err)
	}
	defer listener.Close()
	d := &DualDialStatus{
		IPv4:    DialActive,
		IPv6:    DialActive,
		Primary: DialPath{IPv6Addresses: []string{"::1/128"}},
	}
	connection := &Connection{DualDial: d}
	dial := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		conn, err := multipathSpeedDialer(connection)(ctx, "tcp", listener.Addr().String())
		if err != nil {
			return err
		}
		return conn.Close()
	}
	if err := dial(); err != nil {
		t.Fatal("both families active, IPv6 endpoint failed", err)
	}
	d.IPv6 = DialDefaultConflict
	if err := dial(); err == nil {
		t.Fatal("used IPv6 despite the default route conflict")
	}
}
