package forwarder

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modemtask"
	"github.com/damonto/sigmo/internal/pkg/notify"
	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/sigmo/internal/pkg/storage"
	"github.com/damonto/sigmo/internal/pkg/webpush"
)

const incomingNotificationFreshnessWindow = 30 * time.Minute

// modemRegistry is the slice of modem.Registry the relay depends on. It is
// an interface so tests can stand in a fake without a real device loop.
type modemRegistry interface {
	modemtask.Registry
	Find(ctx context.Context, id string) (*modem.Modem, error)
}

// Relay stores incoming modem messages and forwards message and call notifications.
type Relay struct {
	store         *settings.Store
	registry      modemRegistry
	notifier      *notify.Notifier
	webPush       *webpush.Client
	messages      *storage.Store
	mu            sync.Mutex
	notifiedCalls map[string]struct{}
}

// New creates a relay using the current notification settings.
func New(store *settings.Store, registry modemRegistry, messages *storage.Store, webPush *webpush.Client) (*Relay, error) {
	if messages == nil {
		return nil, errors.New("message storage is required")
	}
	current := store.Snapshot()
	notifier, err := notify.New(&current)
	if err != nil {
		return nil, fmt.Errorf("creating notifier: %w", err)
	}
	return &Relay{
		store:         store,
		registry:      registry,
		notifier:      notifier,
		webPush:       webPush,
		messages:      messages,
		notifiedCalls: make(map[string]struct{}),
	}, nil
}

// Reload applies the latest notification settings to future deliveries.
func (r *Relay) Reload() error {
	// Serialize snapshots and replacement so an older reload cannot win.
	r.mu.Lock()
	defer r.mu.Unlock()

	current := r.store.Snapshot()
	notifier, err := notify.New(&current)
	if err != nil {
		return fmt.Errorf("creating notifier: %w", err)
	}
	r.notifier = notifier
	return nil
}
