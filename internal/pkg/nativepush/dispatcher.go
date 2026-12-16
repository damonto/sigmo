package nativepush

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

// GatewayURL may be set by official release builds; subscriptions cannot override it.
var GatewayURL = "https://sigmo.952007.xyz"

// Config supplies backend-owned state and a transport replaceable in integration tests.
type Config struct {
	Storage    *storage.Store
	Settings   *settings.Store
	URL        string
	Client     *http.Client
	Authorized func() bool
}

// Dispatcher owns the lifecycle of durable notification retries.
type Dispatcher struct {
	store      *storage.Store
	settings   *settings.Store
	endpoint   string
	client     *http.Client
	authorized func() bool
}

// New configures a bounded HTTPS-only gateway transport.
func New(cfg Config) (*Dispatcher, error) {
	if cfg.Storage == nil {
		return nil, errors.New("native push storage is required")
	}
	if cfg.URL == "" {
		cfg.URL = GatewayURL
	}
	endpoint, err := url.Parse(cfg.URL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("invalid native push gateway URL")
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Dispatcher{
		store:      cfg.Storage,
		settings:   cfg.Settings,
		endpoint:   strings.TrimRight(cfg.URL, "/") + "/v1/push-deliveries",
		client:     cfg.Client,
		authorized: cfg.Authorized,
	}, nil
}

// Run stops all requests and workers when the server context is canceled.
func (d *Dispatcher) Run(ctx context.Context) error {
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return d.runNotifications(ctx) })
	group.Go(func() error { return d.runCalls(ctx) })
	return group.Wait()
}

func (d *Dispatcher) runNotifications(ctx context.Context) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if err := d.drain(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("dispatch native notifications", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (d *Dispatcher) drain(ctx context.Context) error {
	items, err := d.store.NativeDeliveries(ctx, time.Now())
	if err != nil {
		return err
	}
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for _, item := range items {
		group.Go(func() error {
			if err := d.deliver(ctx, item); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				retry, retryAt := deliveryRetry(err)
				slog.Warn("deliver native notification", "kind", item.Content.Kind, "error", err, "retry", retry)
				if retry {
					return d.store.RetryNativeDelivery(ctx, item, retryAt)
				}
			}
			return d.store.FinishNativeDelivery(ctx, item)
		})
	}
	return group.Wait()
}
