package esimtransfer

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const peerVersion = 1

var (
	errPeerUnsupported     = errors.New("this Sigmo service does not support remote transfer")
	errPeerEnded           = errors.New("remote transfer ended; check both devices before retrying")
	errPeerResultUncertain = errors.New("remote transfer result is uncertain; check both devices before retrying")
	errPeerDisconnected    = errors.New("remote transfer connection lost; check both devices before retrying")
)

var peerVPNPrefix = netip.MustParsePrefix("100.64.0.0/10")

type peerMessageType string

const (
	peerTypeAuthorize   peerMessageType = "authorize"
	peerTypePending     peerMessageType = "pending"
	peerTypeApproved    peerMessageType = "approved"
	peerTypePrepare     peerMessageType = "prepare"
	peerTypeReady       peerMessageType = "ready"
	peerTypeIdentity    peerMessageType = "identity"
	peerTypeAKA         peerMessageType = "aka"
	peerTypeProgress    peerMessageType = "progress"
	peerTypeCloseSource peerMessageType = "close_source"
	peerTypeDelete      peerMessageType = "delete"
	peerTypeFinish      peerMessageType = "finish"
	peerTypeReply       peerMessageType = "reply"
	peerTypeError       peerMessageType = "error"
	peerTypeRequests    peerMessageType = "requests"
)

type peerErrorCode string

const (
	peerCodeUnsupported peerErrorCode = "unsupported"
	peerCodeDeclined    peerErrorCode = "declined"
	peerCodeExpired     peerErrorCode = "expired"
	peerCodeEnded       peerErrorCode = "ended"
)

// failure maps a terminal peer code to a local error without forwarding peer-supplied text.
func (code peerErrorCode) failure() error {
	switch code {
	case peerCodeUnsupported:
		return errPeerUnsupported
	case peerCodeDeclined:
		return errPeerDeclined
	case peerCodeExpired:
		return errPeerExpired
	default:
		return errPeerEnded
	}
}

// peerMessage carries the operations supported by the versioned peer transfer protocol.
type peerMessage struct {
	Type        peerMessageType  `json:"type"`
	ID          uint64           `json:"id,omitempty"`
	Code        peerErrorCode    `json:"code,omitempty"`
	Version     int              `json:"version,omitempty"`
	Target      *peerTarget      `json:"target,omitempty"`
	Profile     *ProfileResponse `json:"profile,omitempty"`
	SourceName  string           `json:"sourceName,omitempty"`
	SourceEID   string           `json:"sourceEid,omitempty"`
	Device      *peerDevice      `json:"device,omitempty"`
	Identity    *peerIdentity    `json:"identity,omitempty"`
	AKA         *peerAKARequest  `json:"aka,omitempty"`
	AKAResponse *peerAKAResponse `json:"akaResponse,omitempty"`
	ICCID       string           `json:"iccid,omitempty"`
	Message     string           `json:"message,omitempty"`
	Outcome     peerOutcome      `json:"outcome,omitempty"`
	Stage       transferStage    `json:"stage,omitempty"`
	Requests    []peerRequest    `json:"requests,omitempty"`
}

type peerSelection struct {
	SourceType SourceType `json:"sourceType"`
	SourceID   string     `json:"sourceId"`
	ProfileID  string     `json:"profileId"`
	SourceIMEI string     `json:"sourceImei,omitempty"`
}

func validPeerProfile(p *ProfileResponse) bool {
	return p != nil && p.ID != "" && p.ICCID != "" && p.Type == ProfileESIM && p.Supported
}

// peerWire has one reader and a serialized writer. Context cancellation closes
// the socket, including when an in-flight card operation uses a background ctx.
type peerWire struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	conn      *websocket.Conn
	messages  chan peerMessage
	writeMu   sync.Mutex
	wg        sync.WaitGroup
	closeOnce sync.Once
}

func newPeerWire(ctx context.Context, conn *websocket.Conn, allowed func() bool) *peerWire {
	ctx, cancel := context.WithCancelCause(ctx)
	w := &peerWire{ctx: ctx, cancel: cancel, conn: conn, messages: make(chan peerMessage, 4)}
	conn.SetReadLimit(4 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(45 * time.Second))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(45 * time.Second)) })
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	w.wg.Go(func() {
		defer stopClose()
		defer conn.Close()
		defer cancel(errPeerDisconnected)
		for {
			var message peerMessage
			if err := conn.ReadJSON(&message); err != nil {
				return
			}
			if message.Type == peerTypeError {
				// The sender can close immediately after this frame.
				cancel(message.Code.failure())
				return
			}
			select {
			case w.messages <- message:
			case <-ctx.Done():
				return
			default:
				return
			}
		}
	})
	w.wg.Go(func() {
		defer conn.Close()
		timer := time.NewTicker(15 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if allowed != nil && !allowed() {
					cancel(nil)
					return
				}
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					cancel(errPeerDisconnected)
					return
				}
			}
		}
	})
	return w
}

func (w *peerWire) close() {
	w.closeOnce.Do(func() {
		w.cancel(nil)
		_ = w.conn.Close() // A terminal connection has no recovery on close failure.
		w.wg.Wait()
	})
}

// abort returns the first failure, including a rejection that interrupted a write.
func (w *peerWire) abort(err error) error {
	w.cancel(err)
	return context.Cause(w.ctx)
}

func (w *peerWire) send(message peerMessage) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if err := context.Cause(w.ctx); err != nil {
		return err
	}
	if err := w.conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return w.abort(err)
	}
	if err := w.conn.WriteJSON(message); err != nil {
		return w.abort(err)
	}
	return nil
}

func (w *peerWire) receive(ctx context.Context) (peerMessage, error) {
	select {
	case <-w.ctx.Done():
		return peerMessage{}, context.Cause(w.ctx)
	case <-ctx.Done():
		return peerMessage{}, context.Cause(ctx)
	case message := <-w.messages:
		if err := context.Cause(w.ctx); err != nil {
			return peerMessage{}, err
		}
		return message, nil
	}
}

func peerURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid Sigmo service address")
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api/v1") + "/api/v1/esim-transfers/remote-sessions"
	u.RawPath = ""
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	return u, nil
}

func privatePeerAddress(address netip.Addr) bool {
	address = address.Unmap()
	return address.IsPrivate() || address.IsLoopback() || peerVPNPrefix.Contains(address)
}

func dialPeer(ctx context.Context, raw string) (*websocket.Conn, error) {
	u, err := peerURL(raw)
	if err != nil {
		return nil, err
	}
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second, Proxy: http.ProxyFromEnvironment}
	if u.Scheme == "ws" {
		// Validate resolved addresses at the actual dial, avoiding DNS rebinding and
		// redirects. Plain HTTP is restricted to local/private and VPN addresses.
		dialer.Proxy = nil
		dialer.NetDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range addresses {
				if !privatePeerAddress(ip) {
					return nil, errors.New("HTTP Sigmo addresses must resolve to a private network")
				}
			}
			var last error
			for _, ip := range addresses {
				conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				last = err
			}
			if last == nil {
				last = errors.New("Sigmo address has no network addresses")
			}
			return nil, last
		}
	}
	conn, response, err := dialer.DialContext(ctx, u.String(), nil)
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		if response != nil && response.StatusCode == http.StatusNotFound {
			return nil, errPeerUnsupported
		}
		// Dial errors can include the address. Keep credentials and remote replies out
		// of UI messages and logs, including reverse proxy authentication responses.
		if response != nil {
			return nil, errors.New("Sigmo service rejected the connection (HTTP " + strconv.Itoa(response.StatusCode) + ")")
		}
		return nil, errors.New("cannot connect to the Sigmo service")
	}
	return conn, nil
}
