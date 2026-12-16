package forwarder

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	messagepkg "github.com/damonto/sigmo/internal/pkg/message"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

type modemSMSDeleter interface {
	Delete(context.Context, []modem.MessageRef) error
}

type modemSMSReceipt struct {
	stored  storage.Message
	refs    []modem.MessageRef
	deleter modemSMSDeleter
}

func (r *Relay) ForwardRoutedSMS(ctx context.Context, modemID string, message storage.Message) error {
	if !freshIncomingMessage(message, time.Now()) {
		slog.Debug("skipping stale routed SMS", "imei", modemID, "externalKey", message.ExternalKey, "timestamp", message.Timestamp)
		return nil
	}
	id, err := r.messages.InsertMessage(ctx, message)
	if err != nil {
		return err
	}
	message.ID = id
	r.mu.Lock()
	notifier := r.notifier
	r.mu.Unlock()
	return r.send(ctx, notifier, r.formatStoredMessage(modemID, message))
}

func (r *Relay) forwardModemSMS(ctx context.Context, m *modem.Modem, message *modem.SMS) error {
	if !incomingModemSMS(message) {
		return nil
	}
	profileID, err := m.ProfileID(ctx)
	if err != nil {
		return err
	}
	stored := storageMessageFromModemSMS(ctx, m, profileID, message)
	return r.forwardStoredModemSMS(ctx, modemSMSReceipt{
		stored:  stored,
		refs:    message.Refs,
		deleter: m.Messaging(),
	})
}

func (r *Relay) forwardStoredModemSMS(ctx context.Context, receipt modemSMSReceipt) error {
	if !receipt.stored.Incoming || receipt.stored.Source != storage.MessageSourceModem {
		return nil
	}
	id, err := r.messages.InsertMessage(ctx, receipt.stored)
	if err != nil {
		return err
	}
	receipt.stored.ID = id
	cleanupErr := r.deleteModemSMS(ctx, receipt)
	if !freshIncomingMessage(receipt.stored, time.Now()) {
		slog.Debug("skipping stale modem SMS notification", "imei", receipt.stored.ModemID, "refs", receipt.refs, "timestamp", receipt.stored.Timestamp)
		return cleanupErr
	}
	r.mu.Lock()
	notifier := r.notifier
	r.mu.Unlock()
	// Delivery failures must not stop the modem subscription after the SMS is stored.
	if err := r.send(ctx, notifier, r.formatStoredMessage(receipt.stored.ModemID, receipt.stored)); err != nil {
		slog.Warn("send modem SMS notification", "imei", receipt.stored.ModemID, "error", err)
	}
	return cleanupErr
}

func (r *Relay) deleteModemSMS(ctx context.Context, receipt modemSMSReceipt) error {
	if len(receipt.refs) == 0 {
		return nil
	}
	if err := r.messages.DeleteModemMessageRefs(ctx, receipt.stored.ModemRefs); err != nil {
		return fmt.Errorf("delete stored modem SMS references: %w", err)
	}
	if err := receipt.deleter.Delete(ctx, receipt.refs); err != nil {
		return fmt.Errorf("delete modem SMS: %w", err)
	}
	return nil
}

func freshIncomingMessage(message storage.Message, now time.Time) bool {
	if !message.Incoming || message.Timestamp.IsZero() {
		return true
	}
	diff := now.Sub(message.Timestamp)
	if diff < 0 {
		diff = -diff
	}
	return diff <= incomingNotificationFreshnessWindow
}

func storageMessageFromModemSMS(ctx context.Context, m *modem.Modem, profileID string, sms *modem.SMS) storage.Message {
	incoming := incomingMessageState(sms.State)
	remote := messagepkg.CanonicalAddress(ctx, m, sms.Number)
	number := m.Snapshot().Number
	sender, recipient := number, remote
	if incoming {
		sender, recipient = remote, number
	}
	return storage.Message{
		ModemID:   m.EquipmentIdentifier,
		ProfileID: profileID,
		Source:    storage.MessageSourceModem,
		Sender:    sender,
		Recipient: recipient,
		Text:      sms.Text,
		Timestamp: sms.Timestamp,
		Status:    messageStateName(sms.State),
		Incoming:  incoming,
		ModemRefs: messagepkg.StorageModemRefs(m.EquipmentIdentifier, sms.Generation, sms.Refs),
	}
}

func incomingMessageState(state wwanmodem.MessageState) bool {
	return state == wwanmodem.MessageStateReceivedUnread || state == wwanmodem.MessageStateReceivedRead
}

func messageStateName(state wwanmodem.MessageState) string {
	switch state {
	case wwanmodem.MessageStateReceivedUnread:
		return "received-unread"
	case wwanmodem.MessageStateReceivedRead:
		return "received-read"
	case wwanmodem.MessageStateStoredUnsent:
		return "stored-unsent"
	case wwanmodem.MessageStateStoredSent:
		return "stored-sent"
	default:
		return "unknown"
	}
}
