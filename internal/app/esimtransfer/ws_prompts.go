package esimtransfer

import (
	"context"
	"errors"

	"github.com/damonto/ts43-go"
)

type wsPrompt struct {
	kind  wsMessageType
	reply chan wsClientMessage
}

// Replies have no request ID. Serialize prompt delivery and acceptance so an
// unsolicited answer cannot be saved for a later installation or deletion.
func (s *wsSession) ask(ctx context.Context, prompt wsServerMessage) (wsClientMessage, error) {
	if err := ctx.Err(); err != nil {
		return wsClientMessage{}, err
	}
	s.writeMu.Lock()
	if s.pendingPrompt != nil {
		s.writeMu.Unlock()
		return wsClientMessage{}, errors.New("another transfer prompt is pending")
	}
	if err := s.sendLocked(prompt); err != nil {
		s.writeMu.Unlock()
		return wsClientMessage{}, err
	}
	pending := &wsPrompt{kind: prompt.Type, reply: make(chan wsClientMessage, 1)}
	s.pendingPrompt = pending
	s.writeMu.Unlock()

	msg, err := s.waitMessage(ctx, pending.reply)
	if err != nil {
		s.writeMu.Lock()
		if s.pendingPrompt == pending {
			s.pendingPrompt = nil
		}
		s.writeMu.Unlock()
	}
	return msg, err
}

func (s *wsSession) acceptPromptReply(msg wsClientMessage) bool {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.pendingPrompt == nil || msg.Type != s.pendingPrompt.kind {
		return false
	}
	s.pendingPrompt.reply <- msg
	s.pendingPrompt = nil
	return true
}

func (s *wsSession) userInput(ctx context.Context, event ts43.UserInputEvent) (*ts43.UserInputResult, error) {
	message := event.Message
	msg, err := s.ask(ctx, wsServerMessage{
		Type: wsTypeUserInput,
		Input: &wsUserInputPrompt{
			Text:         message.Text,
			AcceptLabel:  message.AcceptButtonLabel,
			RejectLabel:  message.RejectButtonLabel,
			FreeText:     message.AcceptFreeText,
			FreeTextHint: message.AcceptFreeTextHint,
		},
	})
	if err != nil {
		return nil, err
	}
	if msg.Accept == nil && (!message.AcceptFreeText || msg.Response == "") {
		return nil, errors.New("missing transfer input decision")
	}
	result := &ts43.UserInputResult{Button: ts43.MessageButtonAccepted, Response: msg.Response}
	if msg.Accept != nil && !*msg.Accept {
		result.Button = ts43.MessageButtonRejected
	}
	return result, nil
}

func (s *wsSession) confirmSourceDeletion(ctx context.Context, iccid string) error {
	msg, err := s.ask(ctx, wsServerMessage{Type: wsTypeSourceDeletion, ICCID: iccid})
	if err != nil {
		return err
	}
	if msg.Accept == nil || !*msg.Accept {
		return errSourceDeletionDeclined
	}
	return nil
}
