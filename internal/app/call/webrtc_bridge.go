package call

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"

	"github.com/damonto/ims-go/ims/voice/codec/pcmu"
	"github.com/damonto/sigmo/internal/pkg/voicecodec"
)

const (
	pcmuPayloadType             = 0
	opusPayloadType             = 111
	webRTCUDPPortMin            = 40000
	webRTCUDPPortMax            = 40100
	webRTCDisconnectedGraceTime = 5 * time.Second
)

type webRTCBridge struct {
	media MediaSession
	pc    *webrtc.PeerConnection
	track *webrtc.TrackLocalStaticRTP
	codec bridgeCodec
	opus  *voicecodec.OpusEncoder

	cancel       context.CancelFunc
	once         sync.Once
	wg           sync.WaitGroup
	downlinkOnce sync.Once

	stateMu         sync.Mutex
	closed          bool
	connectedOnce   bool
	disconnectTimer *time.Timer

	doneOnce sync.Once
	onClose  func()

	iceMu     sync.Mutex
	localICE  chan WebRTCICECandidate
	iceClosed bool
}

type webRTCBridgeAction int

const (
	webRTCBridgeActionNone webRTCBridgeAction = iota
	webRTCBridgeActionReady
	webRTCBridgeActionGraceClose
	webRTCBridgeActionCloseNow
)

func newWebRTCBridge(ctx context.Context, media MediaSession, codec bridgeCodec, iceServers []webrtc.ICEServer) (*webRTCBridge, error) {
	mediaEngine := &webrtc.MediaEngine{}
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypePCMU,
			ClockRate: pcmu.SampleRate,
			Channels:  1,
		},
		PayloadType: pcmuPayloadType,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, fmt.Errorf("register PCMU codec: %w", err)
	}
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeOpus, ClockRate: voicecodec.OpusClockRate, Channels: 2,
			// Keep capability matching independent of the peer's receive-only
			// Opus parameters. prepareAudioTrack supplies our answer parameters.
		}, PayloadType: opusPayloadType,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, fmt.Errorf("register Opus codec: %w", err)
	}
	interceptors := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(mediaEngine, interceptors); err != nil {
		return nil, fmt.Errorf("register WebRTC interceptors: %w", err)
	}
	settingEngine := webrtc.SettingEngine{}
	if err := settingEngine.SetEphemeralUDPPortRange(webRTCUDPPortMin, webRTCUDPPortMax); err != nil {
		return nil, fmt.Errorf("set WebRTC UDP port range: %w", err)
	}
	// Keep Pion's default interface selection so LAN and VPN paths can participate
	// in ICE even when they do not carry the system default route.
	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(mediaEngine),
		webrtc.WithInterceptorRegistry(interceptors),
		webrtc.WithSettingEngine(settingEngine),
	)
	pc, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers: iceServers,
	})
	if err != nil {
		return nil, fmt.Errorf("create WebRTC peer connection: %w", err)
	}
	bridgeCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	bridge := &webRTCBridge{
		media:    media,
		pc:       pc,
		codec:    codec,
		cancel:   cancel,
		localICE: make(chan WebRTCICECandidate, 32),
	}
	pc.OnICECandidate(func(candidate *webrtc.ICECandidate) {
		if candidate == nil {
			return
		}
		bridge.sendLocalICECandidate(webRTCICECandidateFromPion(candidate.ToJSON()))
	})
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch bridgeActionForPeerState(state) {
		case webRTCBridgeActionReady:
			bridge.markConnected()
			bridge.startDownlink(bridgeCtx)
		case webRTCBridgeActionGraceClose:
			bridge.closeAfterDisconnectGrace()
		case webRTCBridgeActionCloseNow:
			go bridge.close()
		}
	})
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if !strings.EqualFold(track.Codec().MimeType, webrtc.MimeTypePCMU) && !strings.EqualFold(track.Codec().MimeType, webrtc.MimeTypeOpus) {
			return
		}
		bridge.startUplink(bridgeCtx, track, codec)
	})
	return bridge, nil
}

func (b *webRTCBridge) answer(ctx context.Context, offer WebRTCSessionDescription) (WebRTCSessionDescription, error) {
	if err := b.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offer.SDP,
	}); err != nil {
		return WebRTCSessionDescription{}, fmt.Errorf("set WebRTC offer: %w", err)
	}
	// Select the sending codec from negotiated audio, including recvonly offers
	// that never produce OnTrack. Limit the answer to that codec in both directions.
	if err := b.prepareAudioTrack(); err != nil {
		return WebRTCSessionDescription{}, err
	}
	answer, err := b.pc.CreateAnswer(nil)
	if err != nil {
		return WebRTCSessionDescription{}, fmt.Errorf("create WebRTC answer: %w", err)
	}
	if err := b.pc.SetLocalDescription(answer); err != nil {
		return WebRTCSessionDescription{}, fmt.Errorf("set WebRTC answer: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return WebRTCSessionDescription{}, err
	}
	local := b.pc.LocalDescription()
	if local == nil {
		return WebRTCSessionDescription{}, fmt.Errorf("read WebRTC local description: %w", ErrMediaUnavailable)
	}
	return WebRTCSessionDescription{Type: "answer", SDP: local.SDP}, nil
}

func (b *webRTCBridge) close() {
	b.stop()
	b.wg.Wait()
	b.doneOnce.Do(func() {
		if b.onClose != nil {
			b.onClose()
		}
	})
}

func (b *webRTCBridge) stop() {
	b.once.Do(func() {
		b.stateMu.Lock()
		b.closed = true
		b.cancelDisconnectTimerLocked()
		b.stateMu.Unlock()
		if b.cancel != nil {
			b.cancel()
		}
		if b.pc != nil {
			_ = b.pc.Close()
		}
		b.closeLocalICECandidates()
	})
}

func (b *webRTCBridge) markConnected() {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	if b.closed {
		return
	}
	b.connectedOnce = true
	b.cancelDisconnectTimerLocked()
}

func (b *webRTCBridge) connected() bool {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	return b.connectedOnce
}

func (b *webRTCBridge) addRemoteICECandidate(candidate WebRTCICECandidate) error {
	candidate.Candidate = strings.TrimSpace(candidate.Candidate)
	if candidate.Candidate == "" {
		return ErrMediaUnavailable
	}
	if err := b.pc.AddICECandidate(webrtc.ICECandidateInit{
		Candidate:        candidate.Candidate,
		SDPMid:           candidate.SDPMid,
		SDPMLineIndex:    candidate.SDPMLineIndex,
		UsernameFragment: candidate.UsernameFragment,
	}); err != nil {
		return fmt.Errorf("add WebRTC ICE candidate: %w", err)
	}
	return nil
}

func (b *webRTCBridge) sendLocalICECandidate(candidate WebRTCICECandidate) {
	b.iceMu.Lock()
	defer b.iceMu.Unlock()
	if b.iceClosed {
		return
	}
	select {
	case b.localICE <- candidate:
	default:
		slog.Warn("drop WebRTC ICE candidate")
	}
}

func (b *webRTCBridge) closeLocalICECandidates() {
	b.iceMu.Lock()
	defer b.iceMu.Unlock()
	if b.iceClosed {
		return
	}
	b.iceClosed = true
	if b.localICE != nil {
		close(b.localICE)
	}
}

func (b *webRTCBridge) closeAfterDisconnectGrace() {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	if b.closed || b.disconnectTimer != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(webRTCDisconnectedGraceTime, func() {
		b.stateMu.Lock()
		// A stopped timer may already be running. Only the current grace
		// period can close the bridge, even across rapid reconnects.
		if b.disconnectTimer != timer {
			b.stateMu.Unlock()
			return
		}
		b.disconnectTimer = nil
		shouldClose := !b.closed && shouldCloseDisconnectedBridge(b.pc.ConnectionState())
		if shouldClose {
			b.closed = true
		}
		b.stateMu.Unlock()
		if shouldClose {
			b.close()
		}
	})
	b.disconnectTimer = timer
}

func (b *webRTCBridge) cancelDisconnectTimerLocked() {
	if b.disconnectTimer != nil {
		b.disconnectTimer.Stop()
		b.disconnectTimer = nil
	}
}

func (b *webRTCBridge) startDownlink(ctx context.Context) {
	b.downlinkOnce.Do(func() {
		b.startWorker(func() { b.runDownlink(ctx, b.codec) })
	})
}

func (b *webRTCBridge) startUplink(ctx context.Context, track *webrtc.TrackRemote, codec bridgeCodec) {
	b.startWorker(func() { b.runUplink(ctx, track, codec) })
}

// startWorker serializes worker registration with stop so close can safely
// wait for all accepted media workers before releasing the call.
func (b *webRTCBridge) startWorker(run func()) {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	if !b.closed {
		b.wg.Go(run)
	}
}

func shouldCloseDisconnectedBridge(state webrtc.PeerConnectionState) bool {
	return state == webrtc.PeerConnectionStateDisconnected
}

func bridgeActionForPeerState(state webrtc.PeerConnectionState) webRTCBridgeAction {
	switch state {
	case webrtc.PeerConnectionStateConnected:
		return webRTCBridgeActionReady
	case webrtc.PeerConnectionStateDisconnected:
		return webRTCBridgeActionGraceClose
	case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
		return webRTCBridgeActionCloseNow
	default:
		return webRTCBridgeActionNone
	}
}

func drainRTCP(sender *webrtc.RTPSender) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := sender.Read(buf); err != nil {
			return
		}
	}
}

func webRTCICECandidateFromPion(candidate webrtc.ICECandidateInit) WebRTCICECandidate {
	return WebRTCICECandidate{
		Candidate:        candidate.Candidate,
		SDPMid:           candidate.SDPMid,
		SDPMLineIndex:    candidate.SDPMLineIndex,
		UsernameFragment: candidate.UsernameFragment,
	}
}
