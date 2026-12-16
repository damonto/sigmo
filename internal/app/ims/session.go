package ims

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	imsgo "github.com/damonto/ims-go"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

func (c *coordinator) startEnabled(ctx context.Context, registry *mmodem.Registry) error {
	modems, err := registry.Modems(ctx)
	if err != nil {
		return fmt.Errorf("list modems: %w", err)
	}
	for _, modem := range modems {
		c.startIfEnabled(ctx, modem)
	}
	return nil
}

func (c *coordinator) startIfEnabled(ctx context.Context, modem *mmodem.Modem) {
	target := modem.SIMIdentity()
	if target.ICCID == "" {
		return
	}
	profileID := target.ICCID
	if c.access == AccessWiFiCalling {
		settings, err := c.wifiCallingSettingsForProfile(ctx, modem, profileID)
		if err != nil {
			slog.Warn("read Wi-Fi Calling settings", "imei", modem.EquipmentIdentifier, "error", err)
			return
		}
		if !settings.Enabled {
			return
		}
		c.start(ctx, modem, profileID)
		return
	}
	airplaneMode, err := c.airplaneModeEnabled(ctx, modem)
	if err != nil {
		slog.Warn("read airplane mode before VoLTE start", "imei", modem.EquipmentIdentifier, "error", err)
		return
	}
	if airplaneMode {
		slog.Debug("skip VoLTE start in airplane mode", "imei", modem.EquipmentIdentifier)
		return
	}

	settings, err := c.voLTESettingsForProfile(ctx, modem, profileID)
	if err != nil {
		slog.Warn("read VoLTE settings", "imei", modem.EquipmentIdentifier, "error", err)
		return
	}
	if !modem.MatchesSIMActivation(target) {
		return
	}
	if c.internet != nil && settings.DataPath != DataPathMBIM {
		// The outgoing profile can leave a modem-wide Internet data path active.
		// Release paths the incoming profile does not use.
		if !settings.Enabled || settings.DataPath != DataPathQMAP {
			if err := c.restoreVoLTEDataPath(ctx, modem, DataPathQMAP); err != nil {
				slog.Warn("restore non-QMAP Internet mode", "imei", modem.EquipmentIdentifier, "error", err)
			}
		}
		if !settings.Enabled || settings.DataPath != DataPathQualcomm410 {
			if err := c.restoreVoLTEDataPath(ctx, modem, DataPathQualcomm410); err != nil {
				slog.Warn("restore normal Internet mode after Qualcomm 410", "imei", modem.EquipmentIdentifier, "error", err)
			}
		}
	}
	if settings.Enabled {
		c.start(ctx, modem, profileID)
		return
	}
	if err := c.restoreVoLTEDataPath(ctx, modem, DataPathLegacyBAMDMUX); err != nil {
		slog.Warn("restore suspended Internet", "imei", modem.EquipmentIdentifier, "error", err)
	}
}

func (c *coordinator) airplaneModeEnabled(ctx context.Context, modem *mmodem.Modem) (bool, error) {
	if modem == nil {
		return false, nil
	}
	if c.networkPreferences != nil {
		enabled, ok, err := c.networkPreferences.SavedAirplaneMode(ctx, modem.EquipmentIdentifier)
		if err != nil {
			return false, fmt.Errorf("read saved airplane mode: %w", err)
		}
		if ok && enabled {
			return true, nil
		}
	}
	snapshot := modem.Snapshot()
	if snapshot.StatusKnown {
		return snapshot.AirplaneMode(), nil
	}
	enabled, err := modem.AirplaneMode(ctx)
	if errors.Is(err, wwanmodem.ErrNotSupported) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read modem airplane mode: %w", err)
	}
	return enabled, nil
}

func (c *coordinator) start(ctx context.Context, modem *mmodem.Modem, profileID string) {
	if modem == nil || strings.TrimSpace(modem.EquipmentIdentifier) == "" {
		return
	}
	modemID := modem.EquipmentIdentifier
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return
	}
	if c.airplaneSuspended[modemID] {
		if c.deferredStarts == nil {
			c.deferredStarts = make(map[string]deferredSessionStart)
		}
		c.deferredStarts[modemID] = deferredSessionStart{modem: modem, profileID: profileID}
		c.mu.Unlock()
		return
	}
	delete(c.deferredStarts, modemID)
	if current := c.sessions[modemID]; current != nil {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	c.nextSessionID++
	sessionID := c.nextSessionID
	session := &sessionState{
		id:           sessionID,
		modem:        modem,
		cancel:       cancel,
		done:         done,
		phase:        sessionPhaseConnecting,
		deviceKey:    modem.Path(),
		generation:   modem.Generation(),
		profileID:    profileID,
		numberTarget: modem.Snapshot().SIMIdentity,
		calls:        make(map[string]*voiceCallState),
	}
	c.sessions[modemID] = session
	c.mu.Unlock()
	go func() {
		defer close(done)
		session.closeErr = c.connectLoop(ctx, session)
	}()
}

func (c *coordinator) beginAirplaneModeChange(modemID string, shouldSuspend bool) {
	modemID = strings.TrimSpace(modemID)
	if modemID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !shouldSuspend && !c.airplaneSuspended[modemID] {
		return
	}
	if c.airplaneSuspended == nil {
		c.airplaneSuspended = make(map[string]bool)
	}
	c.airplaneSuspended[modemID] = true
	// A new transition supersedes a start deferred by an older modem generation.
	delete(c.deferredStarts, modemID)
}

func (c *coordinator) endAirplaneModeChange(ctx context.Context, modemID string) {
	modemID = strings.TrimSpace(modemID)
	if modemID == "" {
		return
	}
	c.mu.Lock()
	delete(c.airplaneSuspended, modemID)
	deferred := c.deferredStarts[modemID]
	delete(c.deferredStarts, modemID)
	c.mu.Unlock()
	if deferred.modem != nil {
		c.start(ctx, deferred.modem, deferred.profileID)
	}
}

func (c *coordinator) connectedClient(modemID string, profileID string) (*imsgo.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connectedClientLocked(modemID, profileID)
}

func (c *coordinator) connectedClientLocked(modemID, profileID string) (*imsgo.Client, error) {
	session := c.sessions[modemID]
	if session == nil || !session.connected || session.client == nil || session.profileID != profileID {
		return nil, ErrNotConnected
	}
	return session.client, nil
}

// A session can survive multiple IMS clients. Events and dial results belong
// to the specific connection that produced them.
type clientRef struct {
	sessionID uint64
	client    *imsgo.Client
}

func (ref clientRef) matches(s *sessionState) bool {
	return s != nil && s.id == ref.sessionID && s.client == ref.client
}

func (c *coordinator) attachClient(modemID string, sessionID uint64, client *imsgo.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if session == nil || session.id != sessionID {
		return
	}
	session.client = client
	session.reconnect = make(chan struct{})
	c.markConnectedLocked(session)
}

func (c *coordinator) markConnected(modemID string, sessionID uint64, client *imsgo.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if session != nil && session.id == sessionID && session.client == client {
		c.markConnectedLocked(session)
	}
}

func (c *coordinator) markConnectedLocked(session *sessionState) {
	session.connected = true
	session.connectedAt = time.Now()
	session.lastError = ""
	session.phase = sessionPhaseConnected
	session.websheet = nil
	if session.client != nil {
		c.publishRegistrationLocked(session, session.client.Registration())
	}
}

func (c *coordinator) markClientReconnecting(modemID string, sessionID uint64, client *imsgo.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session != nil && session.id == sessionID && session.client == client {
		c.publishRegistrationLocked(session, client.Registration())
		session.connected = false
		session.connectedAt = time.Time{}
		session.phase = sessionPhaseConnecting
	}
}

func (c *coordinator) markConnecting(modemID string, sessionID uint64) {
	c.setConnectingPhase(modemID, sessionID, sessionPhaseConnecting)
}

func (c *coordinator) markWaitingForUplink(modemID string, sessionID uint64) {
	c.setConnectingPhase(modemID, sessionID, sessionPhaseWaitingForUplink)
}

func (c *coordinator) setConnectingPhase(modemID string, sessionID uint64, phase sessionPhase) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session != nil && session.id == sessionID {
		c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
		session.client = nil
		session.connected = false
		session.connectedAt = time.Time{}
		session.phase = phase
	}
}

func (c *coordinator) markDisconnected(modemID string, sessionID uint64, client *imsgo.Client) {
	c.mu.Lock()
	session := c.sessions[modemID]
	if session == nil || session.id != sessionID || session.client != client {
		c.mu.Unlock()
		return
	}
	events := c.disconnectLocked(session)
	c.mu.Unlock()

	for _, call := range events {
		c.publishCallUpdate(call)
	}
}

func (c *coordinator) handleClientDisconnected(modemID string, client *imsgo.Client, err error) error {
	if !errors.Is(err, imsgo.ErrClientNotConnected) {
		return err
	}
	if client != nil {
		c.requestReconnect(modemID, client)
	}
	return ErrNotConnected
}

func (c *coordinator) requestReconnect(modemID string, client *imsgo.Client) {
	c.mu.Lock()
	session := c.sessions[modemID]
	if session == nil || session.client != client {
		c.mu.Unlock()
		return
	}
	events := c.disconnectLocked(session)
	c.mu.Unlock()

	for _, call := range events {
		c.publishCallUpdate(call)
	}
}

func (c *coordinator) disconnectLocked(session *sessionState) []VoiceCall {
	if session.reconnect != nil {
		close(session.reconnect)
		session.reconnect = nil
	}
	c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
	session.client = nil
	session.connected = false
	session.connectedAt = time.Time{}
	session.phase = sessionPhaseDisconnected
	session.pendingDial = nil
	return c.disconnectedCallEvents(session)
}

func (c *coordinator) disconnectedCallEvents(session *sessionState) []VoiceCall {
	if session == nil || len(session.calls) == 0 {
		return nil
	}
	now := time.Now()
	events := make([]VoiceCall, 0, len(session.calls))
	for _, state := range session.calls {
		if state == nil || state.info.ID == "" || isTerminalVoiceCallState(state.info.State) {
			continue
		}
		state.info, _ = failVoiceCall(state.info, c.disconnectedReason(), now)
		events = append(events, state.info)
	}
	return events
}

func (c *coordinator) disconnectedReason() string {
	if c.access == AccessVoLTE {
		return "volte disconnected"
	}
	return "wifi calling disconnected"
}

func (c *coordinator) recordSessionError(modemID string, sessionID uint64, err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session != nil && session.id == sessionID {
		session.lastError = err.Error()
	}
}
