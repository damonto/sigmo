package ims

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	imsgo "github.com/damonto/ims-go"
	imsvoice "github.com/damonto/ims-go/ims/voice"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

type voiceCallState struct {
	call *imsvoice.Call
	info VoiceCall
}

type voiceCallTransition struct {
	state     string
	hold      string
	reason    string
	reasonSet bool
	answered  bool
	ended     bool
	at        time.Time
}

type pendingVoiceDial struct {
	owner     clientRef
	profileID string
	number    string
	startedAt time.Time
}

func initialDialedVoiceCallState(info VoiceCall, state imsvoice.CallState) VoiceCall {
	next, _ := advanceVoiceCall(info, voiceCallTransition{state: string(state), at: info.UpdatedAt})
	return next
}

func advanceVoiceCall(info VoiceCall, transition voiceCallTransition) (VoiceCall, bool) {
	if info.ID == "" {
		return info, false
	}
	if isTerminalVoiceCallState(info.State) {
		return info, false
	}
	next := info
	if transition.state != "" {
		next.State = transition.state
	}
	if transition.hold != "" {
		next.Hold = transition.hold
	}
	if transition.reasonSet {
		next.Reason = transition.reason
	}
	if transition.at.IsZero() {
		transition.at = time.Now()
	}
	next.UpdatedAt = transition.at
	if (transition.answered || isAnsweredVoiceCallState(next.State)) && next.AnsweredAt.IsZero() {
		next.AnsweredAt = next.UpdatedAt
	}
	if transition.ended || isTerminalVoiceCallState(next.State) {
		next.EndedAt = next.UpdatedAt
	}
	return next, next != info
}

func failVoiceCall(info VoiceCall, reason string, at time.Time) (VoiceCall, bool) {
	return advanceVoiceCall(info, voiceCallTransition{
		state:     string(imsvoice.CallStateFailed),
		reason:    reason,
		reasonSet: true,
		at:        at,
	})
}

func isAnsweredVoiceCallState(state string) bool {
	return state == string(imsvoice.CallStateActive) || state == string(imsvoice.CallStateConfirmed)
}

func failedOutgoingVoiceCall(modemID string, profileID string, route string, to string, err error) VoiceCall {
	return failedOutgoingVoiceCallAt(modemID, profileID, route, to, err, time.Now())
}

func failedOutgoingVoiceCallAt(modemID string, profileID string, route string, to string, err error, at time.Time) VoiceCall {
	number := strings.TrimSpace(to)
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	return VoiceCall{
		ID:        failedVoiceCallID(modemID, profileID, number, at),
		Route:     route,
		ModemID:   modemID,
		ProfileID: profileID,
		Direction: string(imsvoice.CallDirectionOutgoing),
		Number:    number,
		State:     string(imsvoice.CallStateFailed),
		Reason:    reason,
		StartedAt: at,
		EndedAt:   at,
		UpdatedAt: at,
	}
}

func failedVoiceCallID(modemID string, profileID string, number string, at time.Time) string {
	sum := sha256.Sum256([]byte(modemID + "\x00" + profileID + "\x00" + number + "\x00" + at.UTC().Format(time.RFC3339Nano)))
	return "failed:" + hex.EncodeToString(sum[:12])
}

func (c *coordinator) finishFailedPendingVoiceDial(modemID string, pending pendingVoiceDial, err error) (VoiceCall, bool) {
	reason := ""
	if err != nil {
		reason = err.Error()
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	session := c.sessions[modemID]
	if !pending.owner.matches(session) {
		return VoiceCall{}, false
	}
	if session.pendingDial != nil && *session.pendingDial == pending {
		session.pendingDial = nil
	}
	for _, state := range session.calls {
		if state == nil || !samePendingVoiceDial(state.info, pending) {
			continue
		}
		info := state.info
		info, _ = failVoiceCall(info, reason, time.Now())
		if strings.TrimSpace(info.Reason) == "" {
			info.Reason = reason
		}
		state.info = info
		return info, true
	}
	return VoiceCall{}, false
}

func samePendingVoiceDial(call VoiceCall, pending pendingVoiceDial) bool {
	return call.ID != "" &&
		call.ProfileID == pending.profileID &&
		call.Direction == string(imsvoice.CallDirectionOutgoing) &&
		call.Number == pending.number &&
		call.StartedAt.Equal(pending.startedAt)
}

type voiceCallRef struct {
	owner  clientRef
	callID string
	call   *imsvoice.Call
}

func (c *coordinator) lookupVoiceCall(ctx context.Context, modem *mmodem.Modem, callID string) (voiceCallRef, error) {
	profileID, err := modem.ProfileID(ctx)
	if err != nil {
		return voiceCallRef{}, err
	}
	callID = strings.TrimSpace(callID)
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modem.EquipmentIdentifier]
	if session == nil || session.profileID != profileID || session.calls == nil {
		return voiceCallRef{}, ErrNotConnected
	}
	state := session.calls[callID]
	if state == nil || state.call == nil {
		return voiceCallRef{}, ErrUnavailable
	}
	return voiceCallRef{owner: clientRef{sessionID: session.id, client: session.client}, callID: callID, call: state.call}, nil
}

// A SIP action can finish after a newer event, a reconnect, or a SIM switch.
// Apply it to the latest snapshot only if the original call still owns the ID.
func (c *coordinator) completeVoiceAction(modemID string, ref voiceCallRef, transition voiceCallTransition) (VoiceCall, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if !ref.owner.matches(session) {
		return VoiceCall{}, false, ErrNotConnected
	}
	state := session.calls[ref.callID]
	if state == nil || state.call != ref.call {
		return VoiceCall{}, false, ErrUnavailable
	}
	info, changed := advanceVoiceCall(state.info, transition)
	if changed {
		state.info = info
	}
	return info, changed, nil
}

func (c *coordinator) storeVoiceCallForSession(modemID string, owner clientRef, profileID string, call *imsvoice.Call, number string, receivedAt time.Time) (VoiceCall, bool) {
	now := time.Now()
	if !receivedAt.IsZero() {
		now = receivedAt
	}
	state := call.State()
	info := VoiceCall{
		ID:        call.ID(),
		Route:     c.routeName(),
		ModemID:   modemID,
		ProfileID: profileID,
		Direction: string(call.Direction()),
		Number:    number,
		State:     string(state),
		Hold:      voiceHoldState(call),
		StartedAt: now,
		UpdatedAt: now,
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if !owner.matches(session) {
		return VoiceCall{}, false
	}
	if existing := voiceCallInfoLocked(session, info.ID); existing.ID != "" {
		if isTerminalVoiceCallState(existing.State) {
			return existing, true
		}
		if receivedAt.IsZero() && !existing.StartedAt.IsZero() {
			info.StartedAt = existing.StartedAt
		}
		info.AnsweredAt = existing.AnsweredAt
		if strings.TrimSpace(existing.Hold) != "" {
			info.Hold = existing.Hold
		}
	}
	if info.Direction == string(imsvoice.CallDirectionOutgoing) {
		info = initialDialedVoiceCallState(info, state)
	}
	if session.calls == nil {
		session.calls = make(map[string]*voiceCallState)
	}
	session.calls[info.ID] = &voiceCallState{call: call, info: info}
	return info, true
}

func voiceHoldState(call *imsvoice.Call) string {
	if call == nil {
		return string(imsvoice.CallHoldNone)
	}
	hold := strings.TrimSpace(string(call.HoldState()))
	if hold == "" {
		return string(imsvoice.CallHoldNone)
	}
	return hold
}

func (c *coordinator) voiceCallInfo(modemID string, callID string) VoiceCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return voiceCallInfoLocked(c.sessions[modemID], callID)
}

func voiceCallInfoLocked(session *sessionState, callID string) VoiceCall {
	if session == nil || session.calls == nil {
		return VoiceCall{}
	}
	state := session.calls[callID]
	if state == nil {
		return VoiceCall{}
	}
	return state.info
}

func (c *coordinator) beginVoiceDial(modemID, profileID, number string) (*imsgo.Client, pendingVoiceDial, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	client, err := c.connectedClientLocked(modemID, profileID)
	if err != nil {
		return nil, pendingVoiceDial{}, err
	}
	return client, c.sessions[modemID].setPendingVoiceDial(number), nil
}

func (s *sessionState) setPendingVoiceDial(number string) pendingVoiceDial {
	pending := pendingVoiceDial{
		owner:     clientRef{sessionID: s.id, client: s.client},
		profileID: s.profileID,
		number:    strings.TrimSpace(number),
		startedAt: time.Now(),
	}
	s.pendingDial = &pending
	return pending
}

func (c *coordinator) clearPendingVoiceDial(modemID string, pending pendingVoiceDial) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if session == nil || session.pendingDial == nil {
		return
	}
	if *session.pendingDial == pending {
		session.pendingDial = nil
	}
}

func isTerminalVoiceCallState(state string) bool {
	return state == string(imsvoice.CallStateEnded) || state == string(imsvoice.CallStateFailed)
}
