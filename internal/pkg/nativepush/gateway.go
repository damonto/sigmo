package nativepush

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/damonto/sigmo/internal/pkg/apierror"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

type deliveryAction uint8

const (
	deliveryDiscard deliveryAction = iota
	deliveryRevoke
	deliveryRetryLater
)

type deliveryFailure struct {
	remote *apierror.Error
	action deliveryAction
}

// Error includes gateway metadata without exposing response details or credentials.
func (e *deliveryFailure) Error() string {
	return fmt.Sprintf("gateway HTTP %d (%s), request %s", e.remote.StatusCode, e.remote.ErrorCode, e.remote.RequestID)
}

// Unwrap preserves the HTTP failure for retry decisions and diagnostics.
func (e *deliveryFailure) Unwrap() error { return e.remote }

func deliveryRetry(err error) (bool, time.Time) {
	var failure *deliveryFailure
	if errors.As(err, &failure) {
		return failure.action == deliveryRetryLater, failure.remote.RetryAt
	}
	return true, time.Time{}
}

func gatewayAction(remote *apierror.Error) deliveryAction {
	if remote.ParseErr == nil &&
		((remote.StatusCode == http.StatusUnauthorized && remote.ErrorCode == "invalid_push_credentials") ||
			(remote.StatusCode == http.StatusGone && remote.ErrorCode == "push_token_unregistered")) {
		return deliveryRevoke
	}
	if remote.StatusCode == http.StatusConflict && remote.ErrorCode == "push_delivery_in_progress" {
		return deliveryRetryLater
	}
	if remote.StatusCode == http.StatusBadGateway && remote.ErrorCode == "push_provider_rejected" {
		return deliveryDiscard
	}
	if remote.StatusCode >= 500 && remote.StatusCode != http.StatusNotImplemented && remote.StatusCode != http.StatusHTTPVersionNotSupported {
		return deliveryRetryLater
	}
	switch remote.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusRequestTimeout:
		return deliveryRetryLater
	default:
		return deliveryDiscard
	}
}

func (d *Dispatcher) sendGateway(ctx context.Context, sub storage.NativeSubscription, body deliveryRequest) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode gateway delivery: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("create gateway request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, "+apierror.MediaType)
	req.Header.Set("Authorization", "Bearer "+sub.SendToken)
	response, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("send gateway request: %w", err)
	}
	defer func() { _ = response.Body.Close() }() // The status and body read determine delivery success.
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		remote := apierror.Read(response)
		action := gatewayAction(remote)
		if action == deliveryRevoke {
			removed, err := d.store.DeleteNativeSubscriptionIfCurrent(ctx, sub)
			if err != nil {
				return err
			}
			if removed {
				slog.Warn("revoke native push subscription", "status", remote.StatusCode,
					"error_code", remote.ErrorCode, "request_id", remote.RequestID)
				return nil
			}
			// A credential rotated while this attempt was in flight. Try the
			// current grant without treating an old response as its revocation.
			action = deliveryRetryLater
		}
		return &deliveryFailure{remote: remote, action: action}
	}
	if _, err := io.Copy(io.Discard, io.LimitReader(response.Body, 8192)); err != nil {
		return fmt.Errorf("read gateway response: %w", err)
	}
	return nil
}
