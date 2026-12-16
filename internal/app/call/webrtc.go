package call

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

const mediaCleanupTimeout = 5 * time.Second

// Media owns the audio bridge for each active call.
type Media struct {
	calls *Calls

	ice webRTCICEProvider

	bridgeMu sync.Mutex
	bridges  map[string]*webRTCBridge
	closing  bool
}

// WebRTCSession owns the signaling and media bridge for a call client.
type WebRTCSession struct {
	bridge *webRTCBridge
}

// NewMedia creates the call media service. Call Shutdown to close its bridges.
func NewMedia(calls *Calls) *Media {
	return &Media{
		calls:   calls,
		ice:     newWebRTCICEProvider(),
		bridges: make(map[string]*webRTCBridge),
	}
}

// OpenWebRTCSession opens media for clients that do not send an endpoint identity.
func (m *Media) OpenWebRTCSession(ctx context.Context, modem *mmodem.Modem, callID string) (*WebRTCSession, error) {
	return m.OpenClientSession(ctx, modem, ClientMedia{CallID: callID})
}

// OpenClientSession replaces only this owner's previous bridge, after closing its
// RTP reader. A different client must never steal packets from an existing call.
func (m *Media) OpenClientSession(ctx context.Context, modem *mmodem.Modem, req ClientMedia) (*WebRTCSession, error) {
	owner, err := clientID(req.ClientID)
	if err != nil {
		return nil, err
	}
	release, err := modem.ReserveSIMSlot(ctx)
	if err != nil {
		return nil, fmt.Errorf("reserve call media SIM: %w", err)
	}
	defer release()
	call, err := m.calls.Get(ctx, modem, req.CallID)
	if err != nil {
		return nil, err
	}
	if call.State != StateEarlyMedia && call.State != StateActive && call.State != StateConfirmed {
		return nil, ErrMediaUnavailable
	}
	if call.OwnerClientID != "" && call.OwnerClientID != owner {
		return nil, ErrCallInUse
	}
	if call.OwnerClientID == "" {
		claimed, err := m.calls.claimCall(ctx, call.ID, owner)
		if err != nil {
			return nil, err
		}
		if isTerminalCallState(claimed.State) {
			return nil, ErrMediaUnavailable
		}
		m.calls.events.publish(Event{Call: claimed})
	}
	iceServers, err := m.webRTCICEServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetch WebRTC ICE servers: %w", err)
	}
	media, err := m.calls.OpenMedia(ctx, modem, call.ID)
	if err != nil {
		return nil, err
	}
	codec, err := mediaBridgeCodec(media.Media())
	if err != nil {
		return nil, err
	}
	m.bridgeMu.Lock()
	previous := m.bridges[call.ID]
	m.bridgeMu.Unlock()
	if previous != nil {
		if owner == "legacy" {
			return nil, ErrCallInUse
		}
		previous.close()
	}
	bridge, err := newWebRTCBridge(ctx, media, codec, iceServers)
	if err != nil {
		return nil, err
	}
	bridge.onClose = func() {
		m.unregisterBridge(call.ID, bridge)
	}
	if !m.registerBridge(call.ID, bridge) {
		bridge.close()
		return nil, ErrMediaUnavailable
	}
	return &WebRTCSession{bridge: bridge}, nil
}

func (s *WebRTCSession) Answer(ctx context.Context, offer WebRTCSessionDescription) (WebRTCSessionDescription, error) {
	if s == nil || s.bridge == nil {
		return WebRTCSessionDescription{}, ErrMediaUnavailable
	}
	offer.Type = strings.TrimSpace(strings.ToLower(offer.Type))
	if offer.Type != "offer" || strings.TrimSpace(offer.SDP) == "" {
		return WebRTCSessionDescription{}, ErrMediaUnavailable
	}
	return s.bridge.answer(ctx, offer)
}

func (s *WebRTCSession) AddICECandidate(candidate WebRTCICECandidate) error {
	if s == nil || s.bridge == nil {
		return ErrMediaUnavailable
	}
	return s.bridge.addRemoteICECandidate(candidate)
}

func (s *WebRTCSession) ICECandidates() <-chan WebRTCICECandidate {
	if s == nil || s.bridge == nil {
		return nil
	}
	return s.bridge.localICE
}

// Close stops the media bridge and waits for its workers.
func (s *WebRTCSession) Close() {
	if s == nil || s.bridge == nil {
		return
	}
	s.bridge.close()
}

// CloseIfNotConnected closes a session whose signaling ended before media connected.
func (s *WebRTCSession) CloseIfNotConnected() bool {
	if s == nil || s.bridge == nil {
		return false
	}
	b := s.bridge
	// Commit the decision under the same lock as the peer's connected event.
	b.stateMu.Lock()
	if b.connectedOnce || b.closed {
		b.stateMu.Unlock()
		return false
	}
	b.closed = true
	b.stateMu.Unlock()
	b.close()
	return true
}

func (s *WebRTCSession) Connected() bool {
	if s == nil || s.bridge == nil {
		return false
	}
	return s.bridge.connected()
}

func mediaCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), mediaCleanupTimeout)
}

func (m *Media) registerBridge(callID string, bridge *webRTCBridge) bool {
	m.bridgeMu.Lock()
	defer m.bridgeMu.Unlock()
	if m.closing || m.bridges[callID] != nil {
		return false
	}
	if m.bridges == nil {
		m.bridges = make(map[string]*webRTCBridge)
	}
	m.bridges[callID] = bridge
	return true
}

func (m *Media) unregisterBridge(callID string, bridge *webRTCBridge) {
	m.bridgeMu.Lock()
	defer m.bridgeMu.Unlock()
	if m.bridges[callID] == bridge {
		delete(m.bridges, callID)
	}
}

// Shutdown closes the active media bridges and prevents new bridges from opening.
func (m *Media) Shutdown(context.Context) error {
	if m == nil {
		return nil
	}
	m.bridgeMu.Lock()
	m.closing = true
	bridges := slices.Collect(maps.Values(m.bridges))
	m.bridgeMu.Unlock()

	for _, bridge := range bridges {
		bridge.close()
	}
	return nil
}
