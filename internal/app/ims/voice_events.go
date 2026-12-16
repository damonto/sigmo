package ims

import (
	"maps"
	"slices"
	"strings"

	imsgo "github.com/damonto/ims-go"
	imsvoice "github.com/damonto/ims-go/ims/voice"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func (c *coordinator) publishCallUpdate(call VoiceCall) {
	c.publishVoiceEvent(VoiceEvent{Call: call})
}

func (c *coordinator) publishVoiceEvent(event VoiceEvent) {
	c.mu.Lock()
	subscribers := slices.Collect(maps.Values(c.voiceSubscribers))
	c.mu.Unlock()
	for _, fn := range subscribers {
		fn(event)
	}
}

func (c *coordinator) forwardIncomingCall(modem *mmodem.Modem, profileID string, owner clientRef, incoming imsgo.IncomingCall) {
	if incoming.Call == nil {
		return
	}
	info, ok := c.storeVoiceCallForSession(modem.EquipmentIdentifier, owner, profileID, incoming.Call, incoming.FromNumber, incoming.ReceivedAt)
	if !ok {
		return
	}
	c.publishCallUpdate(info)
}

func (c *coordinator) forwardCallEvent(modemID string, owner clientRef, event imsgo.CallEvent) {
	hold := strings.TrimSpace(string(event.Hold))
	if hold == "" && event.Call != nil {
		hold = voiceHoldState(event.Call)
	}
	info, changed := c.applyCallEvent(modemID, owner, event, hold)
	if changed {
		c.publishCallUpdate(info)
	}
}

func (c *coordinator) applyCallEvent(modemID string, owner clientRef, event imsgo.CallEvent, hold string) (VoiceCall, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if !owner.matches(session) || event.CallID == "" {
		return VoiceCall{}, false
	}
	state := session.calls[event.CallID]
	if state == nil {
		// The first outgoing event can arrive before Dial returns its call.
		pending := session.pendingDial
		if pending == nil {
			return VoiceCall{}, false
		}
		state = &voiceCallState{info: VoiceCall{
			ID:        event.CallID,
			Route:     c.routeName(),
			ModemID:   modemID,
			ProfileID: pending.profileID,
			Direction: string(imsvoice.CallDirectionOutgoing),
			Number:    pending.number,
			Hold:      string(imsvoice.CallHoldNone),
			StartedAt: pending.startedAt,
		}}
		if session.calls == nil {
			session.calls = make(map[string]*voiceCallState)
		}
		session.calls[event.CallID] = state
	}
	if event.Call != nil {
		state.call = event.Call
	}
	if hold == "" && state.info.Hold == "" {
		hold = string(imsvoice.CallHoldNone)
	}
	info, changed := advanceVoiceCall(state.info, voiceCallTransition{
		state:     string(event.State),
		hold:      hold,
		reason:    event.Cause,
		reasonSet: true,
		at:        event.At,
	})
	state.info = info
	return info, changed
}

func (c *coordinator) forwardDTMFEvent(modemID string, owner clientRef, event imsvoice.DTMFEvent) {
	c.mu.Lock()
	session := c.sessions[modemID]
	if !owner.matches(session) {
		c.mu.Unlock()
		return
	}
	info := voiceCallInfoLocked(session, event.CallID)
	c.mu.Unlock()
	if info.ID == "" {
		return
	}
	// DTMF belongs to the event stream; it must not advance the call snapshot.
	c.publishVoiceEvent(VoiceEvent{
		Call: info,
		DTMF: &VoiceDTMF{Digit: event.Digit, At: event.At},
	})
}
