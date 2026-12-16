package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/damonto/sigmo/internal/app/mcpauth"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

func (t *coreTools) registerSMS(c *Catalog) error {
	if err := AddTool(c, "sms.read", ReadTool("list_sms_conversations", "List SMS conversations"), smsSearchModemIDs, t.listSMSConversations); err != nil {
		return err
	}
	if err := AddTool(c, "sms.read", ReadTool("list_sms_messages", "List SMS messages"), smsParticipantModemIDs, t.listSMSMessages); err != nil {
		return err
	}
	if err := AddGuardedTool(c, "sms.send", WriteTool("send_sms", "Send SMS", false, true), sendSMSModemIDs, t.sendSMSPolicy(), t.sendSMS); err != nil {
		return err
	}
	return AddGuardedTool(c, "sms.delete", WriteTool("delete_sms_conversation", "Delete SMS conversation", true, false), smsParticipantModemIDs, t.deleteSMSPolicy(), t.deleteSMSConversation)
}

type smsMessage struct {
	ID             int64     `json:"id" jsonschema:"Sigmo database identifier for this message"`
	ConversationID string    `json:"conversationId" jsonschema:"stable conversation identifier within this backend instance"`
	ProfileID      string    `json:"profileId" jsonschema:"SIM profile identifier owning the message"`
	Sender         string    `json:"sender" jsonschema:"message sender address or phone number"`
	Recipient      string    `json:"recipient" jsonschema:"message recipient address or phone number"`
	Text           string    `json:"text" jsonschema:"SMS message body"`
	Timestamp      time.Time `json:"timestamp" jsonschema:"message timestamp in UTC"`
	Status         string    `json:"status" jsonschema:"delivery or storage status reported for this message"`
	Incoming       bool      `json:"incoming" jsonschema:"whether the message was received by the modem"`
	Routed         bool      `json:"routed" jsonschema:"whether Sigmo has already processed this message through its configured route"`
}

type sendSMSOutput struct {
	To             string `json:"to" jsonschema:"normalized recipient address used to send the SMS"`
	ConversationID string `json:"conversationId,omitempty" jsonschema:"stable conversation identifier for the expected SIM profile and canonical recipient"`
}

func smsMessages(values []storage.Message) messagesOutput {
	messages := make([]smsMessage, 0, len(values))
	for _, msg := range values {
		messages = append(messages, smsMessage{
			ID:             msg.ID,
			ConversationID: msg.ConversationID,
			ProfileID:      msg.ProfileID,
			Sender:         msg.Sender,
			Recipient:      msg.Recipient,
			Text:           msg.Text,
			Timestamp:      msg.Timestamp,
			Status:         msg.Status,
			Incoming:       msg.Incoming,
			Routed:         msg.Routed,
		})
	}
	return messagesOutput{Messages: messages}
}

type smsSearchInput struct {
	ModemID string `json:"modemId"`
	Query   string `json:"query,omitempty"`
}

func smsSearchModemIDs(input smsSearchInput) []string { return []string{input.ModemID} }

type smsParticipantInput struct {
	ModemID     string `json:"modemId"`
	Participant string `json:"participant"`
}

func smsParticipantModemIDs(input smsParticipantInput) []string { return []string{input.ModemID} }

type messagesOutput struct {
	Messages []smsMessage `json:"messages" jsonschema:"SMS messages matching the request"`
}

func (t *coreTools) listSMSConversations(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input smsSearchInput) (messagesOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return messagesOutput{}, OperationError("find modem", err)
	}
	values, err := t.messages.ListConversations(ctx, device, input.Query)
	if err != nil {
		return messagesOutput{}, OperationError("list SMS conversations", err)
	}
	return smsMessages(values), nil
}

func (t *coreTools) listSMSMessages(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input smsParticipantInput) (messagesOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return messagesOutput{}, OperationError("find modem", err)
	}
	values, err := t.messages.ListByParticipant(ctx, device, input.Participant)
	if err != nil {
		return messagesOutput{}, OperationError("list SMS messages", err)
	}
	return smsMessages(values), nil
}

type sendSMSInput struct {
	ModemID        string `json:"modemId"`
	To             string `json:"to"`
	Text           string `json:"text"`
	IdempotencyKey string `json:"idempotencyKey" jsonschema:"unique key for this intended SMS; reuse only when retrying the same send"`
}

func sendSMSModemIDs(input sendSMSInput) []string { return []string{input.ModemID} }

func (t *coreTools) sendSMSPolicy() GuardedToolPolicy[sendSMSInput] {
	return GuardedToolPolicy[sendSMSInput]{
		Validate: func(ctx context.Context, input sendSMSInput) error {
			if strings.TrimSpace(input.To) == "" {
				return NewToolError("invalid_request", "SMS recipient is required", nil)
			}
			if strings.TrimSpace(input.Text) == "" {
				return NewToolError("invalid_request", "SMS text is required", nil)
			}
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input sendSMSInput) string {
			return fmt.Sprintf("Send this SMS from modem %q to %q?\n\n%s", input.ModemID, input.To, input.Text)
		},
		RateLimit:      RateLimit{Requests: 10, Window: time.Minute},
		IdempotencyKey: func(input sendSMSInput) string { return input.IdempotencyKey },
	}
}

func (t *coreTools) sendSMS(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input sendSMSInput) (sendSMSOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return sendSMSOutput{}, OperationError("find modem", err)
	}
	to, err := t.messages.Send(ctx, device, input.To, input.Text)
	if err != nil {
		return sendSMSOutput{}, OperationError("send SMS", err)
	}
	return sendSMSOutput{To: to}, nil
}

func (t *coreTools) deleteSMSPolicy() GuardedToolPolicy[smsParticipantInput] {
	return GuardedToolPolicy[smsParticipantInput]{
		Validate: func(ctx context.Context, input smsParticipantInput) error {
			if strings.TrimSpace(input.Participant) == "" {
				return NewToolError("invalid_request", "SMS participant is required", nil)
			}
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input smsParticipantInput) string {
			return fmt.Sprintf("Permanently delete the SMS conversation with %q from modem %q? This cannot be undone.", input.Participant, input.ModemID)
		},
	}
}

func (t *coreTools) deleteSMSConversation(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input smsParticipantInput) (successOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return successOutput{}, OperationError("find modem", err)
	}
	if err := t.messages.DeleteByParticipant(ctx, device, input.Participant); err != nil {
		return successOutput{}, OperationError("delete SMS conversation", err)
	}
	return successOutput{Success: true}, nil
}
