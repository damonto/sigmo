package ims

import (
	"context"
	"errors"
	"strings"
	"time"

	imsgo "github.com/damonto/ims-go"
	imssip "github.com/damonto/ims-go/ims/sip"
	imsvoice "github.com/damonto/ims-go/ims/voice"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func (c *coordinator) DialCall(ctx context.Context, modem *mmodem.Modem, to string) (VoiceCall, error) {
	profileID, err := modem.ProfileID(ctx)
	if err != nil {
		return VoiceCall{}, err
	}
	client, pending, err := c.beginVoiceDial(modem.EquipmentIdentifier, profileID, to)
	if err != nil {
		return VoiceCall{}, err
	}
	defer c.clearPendingVoiceDial(modem.EquipmentIdentifier, pending)
	call, err := client.Voice().Dial(ctx, imsvoice.DialRequest{To: to, Media: voiceBridgeMediaOffer()})
	if err != nil {
		err = normalizeVoiceError(c.handleClientDisconnected(modem.EquipmentIdentifier, client, err))
		if errors.Is(err, ErrNotConnected) {
			return VoiceCall{}, err
		}
		if info, ok := c.finishFailedPendingVoiceDial(modem.EquipmentIdentifier, pending, err); ok {
			return info, err
		}
		return failedOutgoingVoiceCall(modem.EquipmentIdentifier, profileID, c.routeName(), to, err), err
	}
	info, ok := c.storeVoiceCallForSession(modem.EquipmentIdentifier, pending.owner, profileID, call, pending.number, time.Time{})
	if !ok {
		return VoiceCall{}, ErrNotConnected
	}
	c.publishCallUpdate(info)
	return info, nil
}

func (c *coordinator) AnswerCall(ctx context.Context, modem *mmodem.Modem, callID string) (VoiceCall, error) {
	return c.controlVoiceCall(ctx, modem, callID, voiceCallTransition{answered: true}, func(call *imsvoice.Call) error {
		return call.Answer(ctx, voiceBridgeMediaOffer())
	})
}

func (c *coordinator) RejectCall(ctx context.Context, modem *mmodem.Modem, callID string) (VoiceCall, error) {
	const reason = "Busy Here"
	transition := voiceCallTransition{ended: true, reason: reason, reasonSet: true}
	return c.controlVoiceCall(ctx, modem, callID, transition, func(call *imsvoice.Call) error {
		return call.Reject(ctx, 486, reason)
	})
}

func (c *coordinator) HangupCall(ctx context.Context, modem *mmodem.Modem, callID string) (VoiceCall, error) {
	return c.controlVoiceCall(ctx, modem, callID, voiceCallTransition{ended: true}, func(call *imsvoice.Call) error {
		return call.Hangup(ctx)
	})
}

func (c *coordinator) HoldCall(ctx context.Context, modem *mmodem.Modem, callID string) (VoiceCall, error) {
	return c.controlVoiceCall(ctx, modem, callID, voiceCallTransition{}, func(call *imsvoice.Call) error {
		return call.Hold(ctx)
	})
}

func (c *coordinator) ResumeCall(ctx context.Context, modem *mmodem.Modem, callID string) (VoiceCall, error) {
	return c.controlVoiceCall(ctx, modem, callID, voiceCallTransition{}, func(call *imsvoice.Call) error {
		return call.Resume(ctx)
	})
}

func (c *coordinator) controlVoiceCall(ctx context.Context, modem *mmodem.Modem, callID string, transition voiceCallTransition, action func(*imsvoice.Call) error) (VoiceCall, error) {
	ref, err := c.lookupVoiceCall(ctx, modem, callID)
	if err != nil {
		return VoiceCall{}, err
	}
	if err := action(ref.call); err != nil {
		return VoiceCall{}, normalizeVoiceError(c.handleClientDisconnected(modem.EquipmentIdentifier, ref.owner.client, err))
	}
	transition.state = string(ref.call.State())
	transition.hold = voiceHoldState(ref.call)
	info, changed, err := c.completeVoiceAction(modem.EquipmentIdentifier, ref, transition)
	if changed {
		c.publishCallUpdate(info)
	}
	return info, err
}

func (c *coordinator) SendCallDTMF(ctx context.Context, modem *mmodem.Modem, callID string, digits string) error {
	ref, err := c.lookupVoiceCall(ctx, modem, callID)
	if err != nil {
		return err
	}
	if err := ref.call.SendDTMF(ctx, imsvoice.DTMFRequest{Digits: digits}); err != nil {
		return normalizeVoiceError(c.handleClientDisconnected(modem.EquipmentIdentifier, ref.owner.client, err))
	}
	return nil
}

func (c *coordinator) SubscribeVoiceEvents(fn VoiceEventFunc) func() {
	if fn == nil {
		return func() {}
	}
	c.mu.Lock()
	c.nextVoiceSubID++
	id := c.nextVoiceSubID
	c.voiceSubscribers[id] = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.voiceSubscribers, id)
		c.mu.Unlock()
	}
}

func normalizeVoiceError(err error) error {
	if errors.Is(err, imsgo.ErrClientNotConnected) {
		return ErrNotConnected
	}
	var responseErr *imssip.ResponseError
	if errors.As(err, &responseErr) {
		if text := strings.TrimSpace(responseErr.WarningText()); text != "" {
			return errors.New(text)
		}
		if text := strings.TrimSpace(responseErr.Error()); text != "" {
			return errors.New(text)
		}
	}
	return err
}
