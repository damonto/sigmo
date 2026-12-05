package settings

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/forwarder"
	"github.com/damonto/sigmo/internal/app/httpapi"
	"github.com/damonto/sigmo/internal/pkg/notify"
	appsettings "github.com/damonto/sigmo/internal/pkg/settings"
)

// NotificationHandler manages delivery channels and business-event routing.
type NotificationHandler struct {
	store *appsettings.Store
	relay *forwarder.Relay
}

// NewNotificationHandler creates notification settings endpoints.
func NewNotificationHandler(store *appsettings.Store, relay *forwarder.Relay) *NotificationHandler {
	return &NotificationHandler{store: store, relay: relay}
}

var errChannelNotFound = errors.New("notification channel not found")

// CreateNotificationChannel adds an enabled channel without assigning any uses.
func (h *NotificationHandler) CreateNotificationChannel(c *echo.Context) error {
	var req createChannelRequest
	if err := httpapi.BindJSON(c, &req, "update_notification_invalid_request"); err != nil {
		return err
	}
	channel, err := channelFromInput(c, req.Type, req.channelInput, true)
	if err != nil {
		return httpapi.UnprocessableEntity(c, "update_notification_invalid", err)
	}
	id := rand.Text()
	return h.saveChannelChange(c, http.StatusCreated, id, func(current *appsettings.Settings) error {
		current.Channels[id] = channel
		return nil
	})
}

// UpdateNotificationChannel replaces the name and provider fields of an existing channel.
func (h *NotificationHandler) UpdateNotificationChannel(c *echo.Context) error {
	id := c.Param("id")
	var req channelInput
	if err := httpapi.BindJSON(c, &req, "update_notification_invalid_request"); err != nil {
		return err
	}
	return h.saveChannelChange(c, http.StatusOK, id, func(current *appsettings.Settings) error {
		existing, ok := current.Channels[id]
		if !ok {
			return errChannelNotFound
		}
		channel, err := channelFromInput(c, existing.Type, req, existing.Enabled)
		if err != nil {
			return err
		}
		current.Channels[id] = channel
		return nil
	})
}

// SetNotificationChannelEnabled changes delivery without modifying the saved configuration.
func (h *NotificationHandler) SetNotificationChannelEnabled(c *echo.Context) error {
	id := c.Param("id")
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := httpapi.BindJSON(c, &req, "update_notification_invalid_request"); err != nil {
		return err
	}
	if req.Enabled == nil {
		return httpapi.UnprocessableEntity(c, "update_notification_invalid", errors.New("enabled is required"))
	}
	return h.saveChannelChange(c, http.StatusOK, id, func(current *appsettings.Settings) error {
		channel, ok := current.Channels[id]
		if !ok {
			return errChannelNotFound
		}
		if *req.Enabled {
			// Validate the saved configuration the sender will actually use.
			input := channelInput{Name: strings.TrimSpace(channel.Name), ChannelValues: channelSettingsValues(channel)}
			if err := c.Validate(&input); err != nil {
				return err
			}
			if err := notify.ValidateChannel(channel); err != nil {
				return err
			}
		}
		channel.Enabled = *req.Enabled
		current.Channels[id] = channel
		return nil
	})
}

// DeleteNotificationChannel removes the channel and its routing references together.
func (h *NotificationHandler) DeleteNotificationChannel(c *echo.Context) error {
	id := c.Param("id")
	return h.saveChannelChange(c, http.StatusOK, id, func(current *appsettings.Settings) error {
		if _, ok := current.Channels[id]; !ok {
			return errChannelNotFound
		}
		delete(current.Channels, id)
		isDeleted := func(target string) bool { return id == target }
		current.Notifications.Channels = slices.DeleteFunc(current.Notifications.Channels, isDeleted)
		current.Auth.OTP.Channels = slices.DeleteFunc(current.Auth.OTP.Channels, isDeleted)
		return nil
	})
}

func channelFromInput(c *echo.Context, channelType string, req channelInput, enabled bool) (appsettings.Channel, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.ChannelValues = normalizeChannelValue(req.ChannelValues.providerFields(channelType))
	if err := c.Validate(&req); err != nil {
		return appsettings.Channel{}, err
	}
	channel := req.ChannelValues.settings(channelType, req.Name, enabled)
	if err := notify.ValidateChannel(channel); err != nil {
		return appsettings.Channel{}, err
	}
	return channel, nil
}

func (h *NotificationHandler) saveChannelChange(c *echo.Context, status int, id string, change func(*appsettings.Settings) error) error {
	var invalid error
	saved, err := h.store.Update(c.Request().Context(), func(current *appsettings.Settings) error {
		invalid = change(current)
		if invalid == nil {
			invalid = validateSettings(*current)
		}
		return invalid
	})
	switch {
	case errors.Is(invalid, errChannelNotFound):
		return httpapi.NotFound(c, "notification_channel_not_found", invalid)
	case errors.Is(invalid, appsettings.ErrOTPChannelRequired):
		return httpapi.UnprocessableEntity(c, "otp_channel_required", invalid)
	case invalid != nil:
		return httpapi.UnprocessableEntity(c, "update_notification_invalid", invalid)
	case err != nil:
		return httpapi.Internal(c, "update_notification_failed", fmt.Errorf("save notification channel: %w", err))
	}
	if err := h.relay.Reload(); err != nil {
		return httpapi.Internal(c, "reload_notification_relay_failed", fmt.Errorf("saved notification channel, reload notification relay: %w", err))
	}
	if status == http.StatusCreated {
		httpapi.SetResourceLocation(c, id)
	}
	return c.JSON(status, responseFromSettings(saved))
}

func (h *NotificationHandler) UpdateNotifications(c *echo.Context) error {
	var req appsettings.Notifications
	if err := httpapi.BindJSON(c, &req, "invalid_notification_settings"); err != nil {
		return err
	}
	req.Channels = normalizeNames(trimStringSlice(req.Channels))
	var invalid error
	saved, err := h.store.Update(c.Request().Context(), func(current *appsettings.Settings) error {
		current.Notifications = req
		invalid = validateSettings(*current)
		return invalid
	})
	if invalid != nil {
		return httpapi.UnprocessableEntity(c, "invalid_notification_settings", invalid)
	}
	if err != nil {
		return httpapi.Internal(c, "save_notifications_failed", err)
	}
	if err := h.relay.Reload(); err != nil {
		return httpapi.Internal(c, "reload_notifications_failed", err)
	}
	return c.JSON(http.StatusOK, responseFromSettings(saved))
}
