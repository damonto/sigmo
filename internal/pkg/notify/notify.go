package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/damonto/sigmo/internal/pkg/locale"
	notifybark "github.com/damonto/sigmo/internal/pkg/notify/bark"
	notifycontent "github.com/damonto/sigmo/internal/pkg/notify/content"
	notifyemail "github.com/damonto/sigmo/internal/pkg/notify/email"
	notifyevent "github.com/damonto/sigmo/internal/pkg/notify/event"
	notifygotify "github.com/damonto/sigmo/internal/pkg/notify/gotify"
	notifylark "github.com/damonto/sigmo/internal/pkg/notify/lark"
	notifysc3 "github.com/damonto/sigmo/internal/pkg/notify/sc3"
	notifytelegram "github.com/damonto/sigmo/internal/pkg/notify/telegram"
	notifywebhook "github.com/damonto/sigmo/internal/pkg/notify/webhook"
	notifywecom "github.com/damonto/sigmo/internal/pkg/notify/wecom"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

// Sender delivers composed notification content through one channel.
type Sender interface {
	Send(ctx context.Context, msg notifycontent.Message) error
}

// Notifier manages multiple notification channels.
type Notifier struct {
	channels map[string]Sender
}

// SendOTP succeeds when at least one selected destination accepts the code.
// Partial delivery must not invalidate a code already received by another destination.
func (n *Notifier) SendOTP(ctx context.Context, lang locale.Tag, event notifyevent.OTPEvent) error {
	if len(n.channels) == 0 {
		return errors.New("OTP has no delivery targets")
	}
	message, err := notifycontent.Compose(lang, event)
	if err != nil {
		return err
	}
	delivered := false
	var combined error
	for name, sender := range n.channels {
		if err := sender.Send(ctx, message); err != nil {
			combined = errors.Join(combined, fmt.Errorf("%s delivery: %w", name, err))
			slog.Warn("OTP delivery rejected", "channel", name)
			continue
		}
		delivered = true
	}
	if delivered {
		return nil
	}
	return combined
}

// New creates a new Notifier from the current settings.
func New(currentSettings *settings.Settings) (*Notifier, error) {
	return ForChannels(currentSettings, currentSettings.Notifications.Channels)
}

// ForChannels constructs the enabled senders for the selected channel IDs.
func ForChannels(currentSettings *settings.Settings, targets []string) (*Notifier, error) {
	channels := make(map[string]Sender, len(targets))
	for _, id := range targets {
		channel, ok := currentSettings.Channels[id]
		if !ok {
			return nil, fmt.Errorf("channel %q is not configured", id)
		}
		if !channel.Enabled {
			continue
		}
		sender, err := createSender(channel)
		if err != nil {
			return nil, fmt.Errorf("create channel %q (%s): %w", id, channel.Type, err)
		}
		channels[id] = sender
	}

	return &Notifier{channels: channels}, nil
}

// ValidateChannel checks a configuration without sending a message.
func ValidateChannel(channel settings.Channel) error {
	_, err := createSender(channel)
	return err
}

func createSender(channel settings.Channel) (Sender, error) {
	switch channel.Type {
	case "telegram":
		return notifytelegram.New(&channel)
	case "http":
		return notifywebhook.New(&channel)
	case "email":
		return notifyemail.New(&channel)
	case "bark":
		return notifybark.New(&channel)
	case "gotify":
		return notifygotify.New(&channel)
	case "sc3":
		return notifysc3.New(&channel)
	case "lark":
		return notifylark.New(&channel)
	case "wecom":
		return notifywecom.New(&channel)
	default:
		return nil, fmt.Errorf("unsupported channel type: %s", channel.Type)
	}
}

// Send sends an event, written in lang, to the specified channels.
// If no channel IDs are specified, the message goes to all senders in the notifier.
func (n *Notifier) Send(ctx context.Context, lang locale.Tag, event notifyevent.Event, channels ...string) error {
	var targets []string
	if len(channels) == 0 {
		for name := range n.channels {
			targets = append(targets, name)
		}
	} else {
		for _, id := range channels {
			if _, exists := n.channels[id]; !exists {
				slog.Warn("channel not found", "channel", id)
				continue
			}
			targets = append(targets, id)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	msg, err := notifycontent.Compose(lang, event)
	if err != nil {
		return err
	}
	slices.Sort(targets)
	var combined error
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, target := range targets {
		sender := n.channels[target]
		wg.Add(1)
		go func(target string, sender Sender) {
			defer wg.Done()
			if err := sender.Send(ctx, msg); err != nil {
				mu.Lock()
				combined = errors.Join(combined, fmt.Errorf("%s send failed: %w", target, err))
				mu.Unlock()
			}
		}(target, sender)
	}
	wg.Wait()
	return combined
}
