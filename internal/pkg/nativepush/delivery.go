package nativepush

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/damonto/sigmo/internal/pkg/storage"
)

type deliveryRequest struct {
	CallUUID       string    `json:"callUUID,omitempty"`
	SubscriptionID string    `json:"subscriptionId"`
	EventID        string    `json:"eventId"`
	Kind           string    `json:"kind"`
	Revision       int64     `json:"revision"`
	UnreadCount    int       `json:"unreadCount"`
	ExpiresAt      int64     `json:"expiresAt"`
	ThreadID       string    `json:"threadId,omitempty"`
	Envelope       *Envelope `json:"envelope,omitempty"`
}

func (d *Dispatcher) deliver(ctx context.Context, item storage.NativeDelivery) error {
	// Preferences or credentials can change while an item waits for a worker.
	sub, err := d.store.NativeSubscription(ctx, item.Subscription.ID)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	valid, err := d.subscriptionValid(ctx, sub)
	if err != nil {
		return err
	}
	// A revoked subscription still receives a zero badge before removal.
	if item.Content.Kind != "badge" {
		if !valid || !sub.Enabled {
			return nil
		}
		send, err := d.prepareNotification(ctx, sub, &item)
		if err != nil || !send {
			return err
		}
	}
	body, err := d.deliveryBody(ctx, sub, item, valid)
	if err != nil {
		return err
	}
	if err := d.sendGateway(ctx, sub, body); err != nil {
		return err
	}
	if !valid {
		_, err := d.store.DeleteNativeSubscriptionIfCurrent(ctx, sub)
		return err
	}
	return nil
}

func (d *Dispatcher) subscriptionValid(ctx context.Context, sub storage.NativeSubscription) (bool, error) {
	if d.authorized != nil && !d.authorized() {
		return false, nil
	}
	if d.settings == nil {
		return true, nil
	}
	auth := d.settings.Snapshot().Auth
	if auth.Mode == "none" {
		return true, nil
	}
	return d.store.AuthSessionActive(ctx, sub.AuthSessionID, auth.PolicyID())
}

// prepareNotification rechecks mutable event state and refreshes the SMS label.
func (d *Dispatcher) prepareNotification(ctx context.Context, sub storage.NativeSubscription, item *storage.NativeDelivery) (bool, error) {
	switch item.Content.Kind {
	case "sms":
		if !sub.SMS {
			return false, nil
		}
		conversation, err := d.store.Conversation(ctx, item.Content.ConversationID)
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if conversation.ReadThroughMessageID >= item.Content.MessageID {
			return false, nil
		}
		item.Content.ProfileName = conversation.LineLabel
	case "reminder":
		if !sub.Reminders {
			return false, nil
		}
	case "call":
		if !sub.Calls {
			return false, nil
		}
		call, err := d.store.Call(ctx, item.Content.CallID)
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if call.State != "ringing" || call.Direction != "incoming" ||
			call.OwnerClientID != "" || !time.Now().Before(item.ExpiresAt) {
			return false, nil
		}
	}

	return true, nil
}

func (d *Dispatcher) deliveryBody(ctx context.Context, sub storage.NativeSubscription, item storage.NativeDelivery, valid bool) (deliveryRequest, error) {
	state, err := d.store.MessagesState(ctx)
	if err != nil {
		return deliveryRequest{}, err
	}
	if !valid || !sub.Enabled || !sub.SMS {
		state.UnreadCount = 0
	}
	body := deliveryRequest{
		SubscriptionID: sub.ID,
		EventID:        item.EventID,
		Kind:           item.Content.Kind,
		Revision:       state.Revision,
		UnreadCount:    state.UnreadCount,
		ExpiresAt:      item.ExpiresAt.Unix(),
		CallUUID:       item.Content.CallUUID,
	}
	if item.Content.Kind == "badge" {
		body.EventID += ":" + strconv.FormatInt(item.Revision, 10)
		return body, nil
	}
	item.Content.BackendID, item.Content.BackendName = state.BackendID, sub.BackendName
	if d.settings != nil {
		item.Content.ModemName = d.settings.FindModem(item.Content.ModemID).Alias
	}
	envelope, err := Encrypt(Encryption{
		Key:            sub.EncryptionKey,
		SubscriptionID: sub.ID,
		EventID:        body.EventID,
		Content:        item.Content,
	})
	if err != nil {
		return deliveryRequest{}, err
	}
	body.Envelope = &envelope
	sum := sha256.Sum256([]byte(state.BackendID + ":" + item.Content.ProfileID + ":" + item.Content.ConversationID))
	body.ThreadID = hex.EncodeToString(sum[:16])

	return body, nil
}
