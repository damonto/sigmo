package internet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/damonto/sigmo/internal/pkg/storage"
	"golang.org/x/sync/errgroup"
)

const (
	speedTestOrigin              = "https://speed.cloudflare.com"
	speedTestDialTimeout         = 20 * time.Second
	speedTestParallelConnections = 12
)

func measureBoundSpeed(ctx context.Context, connection *Connection, size SpeedTestSize, mode SpeedTestMode) (storage.InternetSpeedTest, error) {
	transport := boundTransportWithTimeout(strings.TrimSpace(connection.InterfaceName), connection.DNS, speedTestDialTimeout)
	transport.DisableCompression = true
	transport.DisableKeepAlives = true
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	if d := connection.DualDial; mode == SpeedTestMulti && d != nil && (d.IPv4 == DialActive || d.IPv6 == DialActive) {
		// Binding the TCP socket would bypass ECMP. Keep DNS on the primary
		// and check every selected local address before sending any payload.
		transport.DialContext = multipathSpeedDialer(connection)
	}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()
	return measureInternetSpeed(ctx, client, speedTestOrigin, size, mode)
}

func measureInternetSpeed(ctx context.Context, client *http.Client, origin string, size SpeedTestSize, mode SpeedTestMode) (storage.InternetSpeedTest, error) {
	totalBytes := int64(size) * 1_000_000
	uploadBytes := totalBytes / 5
	count := 1
	if mode == SpeedTestMulti {
		count = speedTestParallelConnections
	}
	download, err := speedPhase(ctx, client, origin+"/__down", totalBytes-uploadBytes, count, speedDownload)
	if err != nil {
		return storage.InternetSpeedTest{}, fmt.Errorf("measure download speed: %w", err)
	}
	upload, err := speedPhase(ctx, client, origin+"/__up", uploadBytes, count, speedUpload)
	if err != nil {
		return storage.InternetSpeedTest{}, fmt.Errorf("measure upload speed: %w", err)
	}
	return storage.InternetSpeedTest{Mode: string(mode), DownloadBPS: download, UploadBPS: upload, TestedAt: time.Now().UTC().Truncate(time.Millisecond)}, nil
}

func multipathSpeedDialer(connection *Connection) func(context.Context, string, string) (net.Conn, error) {
	d := connection.DualDial
	// Permit normal dual-stack address selection when both policies are
	// active. Never let fallback choose a family owned by another default.
	network := "tcp"
	if d.IPv4 != DialActive {
		network = "tcp6"
	} else if d.IPv6 != DialActive {
		network = "tcp4"
	}
	sources := make(map[netip.Addr]bool)
	for _, path := range []DialPath{d.Primary, d.Secondary} {
		for _, value := range slices.Concat(path.IPv4Addresses, path.IPv6Addresses) {
			if addr, err := netip.ParsePrefix(value); err == nil {
				sources[addr.Addr()] = true
			}
		}
	}
	dialer := net.Dialer{Timeout: speedTestDialTimeout, Resolver: boundResolverWithTimeout(connection.InterfaceName, connection.DNS, speedTestDialTimeout)}
	return func(ctx context.Context, _ string, address string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		local, ok := conn.LocalAddr().(*net.TCPAddr)
		if !ok || !sources[local.AddrPort().Addr().Unmap()] {
			return nil, errors.Join(errors.New("speed test selected a different connection"), conn.Close())
		}
		return conn, nil
	}
}

// Each worker reports when its connection became ready. Measure from the
// first transfer to the last completion, including any straggling requests.
func speedPhase(ctx context.Context, client *http.Client, url string, size int64, count int, transfer func(context.Context, *http.Client, string, int64) (time.Time, error)) (int64, error) {
	group, ctx := errgroup.WithContext(ctx)
	starts := make([]time.Time, count)
	for i := range count {
		part := size / int64(count)
		if int64(i) < size%int64(count) {
			part++
		}
		group.Go(func() error {
			start, err := transfer(ctx, client, url, part)
			starts[i] = start
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return 0, err
	}
	first := starts[0]
	for _, start := range starts[1:] {
		if start.Before(first) {
			first = start
		}
	}
	return speedRate(size, first)
}

func speedDownload(ctx context.Context, client *http.Client, url string, size int64) (time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"?bytes="+strconv.FormatInt(size, 10), nil)
	if err != nil {
		return time.Time{}, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, started, err := speedRequest(client, req)
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	// Read one extra byte at most to detect an unexpectedly large payload.
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, size+1))
	if err != nil {
		return time.Time{}, err
	}
	if n != size {
		return time.Time{}, fmt.Errorf("downloaded %d bytes, expected %d", n, size)
	}
	return started, nil
}

func speedUpload(ctx context.Context, client *http.Client, url string, size int64) (time.Time, error) {
	payload := io.LimitReader(speedTestPayload{}, size)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"?bytes="+strconv.FormatInt(size, 10), payload)
	if err != nil {
		return time.Time{}, err
	}
	// The fixed-length body is non-rewindable, so the transport cannot replay the upload payload.
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, started, err := speedRequest(client, req)
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	return started, nil
}

// speedTestPayload supplies bytes for the uncompressed upload using the transport's buffers.
type speedTestPayload struct{}

func (speedTestPayload) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func speedRequest(client *http.Client, req *http.Request) (*http.Response, time.Time, error) {
	var started time.Time
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { started = time.Now() }}
	var wroteUpload chan error
	if req.Method == http.MethodPost {
		wroteUpload = make(chan error, 1)
		trace.WroteRequest = func(info httptrace.WroteRequestInfo) {
			select {
			case wroteUpload <- info.Err:
			default:
			}
		}
	}
	resp, err := client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err != nil {
		return nil, time.Time{}, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		resp.Body.Close()
		return nil, time.Time{}, fmt.Errorf("measurement returned HTTP status %d", resp.StatusCode)
	}
	if wroteUpload != nil {
		select {
		case err = <-wroteUpload:
		case <-req.Context().Done():
			err = req.Context().Err()
		}
		if err != nil {
			resp.Body.Close()
			return nil, time.Time{}, err
		}
	}
	return resp, started, nil
}

func speedRate(n int64, started time.Time) (int64, error) {
	elapsed := time.Since(started)
	if started.IsZero() || elapsed <= 0 {
		return 0, errors.New("measurement has no elapsed time")
	}
	return int64(float64(n*8) / elapsed.Seconds()), nil
}
