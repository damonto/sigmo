package license

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Run refreshes service rights in the background. Authorization outages
// and expiry affect official catalogs, without restarting the application's base services.
func (c *Controller) Run(ctx context.Context) error {
	for {
		delay := 30 * time.Second
		lease, refreshAt, _ := c.currentLeaseState()
		if lease != nil && time.Now().Before(refreshAt) {
			delay = time.Until(refreshAt)
		} else if c.currentSession() != nil && c.baseURL != "" && len(c.licensePublicKey) != 0 {
			requestCtx, cancel := context.WithTimeout(ctx, metadataRequestTimeout)
			err := c.refresh(requestCtx)
			cancel()
			if ctx.Err() != nil {
				return nil
			}
			if err == nil {
				_, refreshAt, _ := c.currentLeaseState()
				delay = max(time.Second, time.Until(refreshAt))
			} else if !errors.Is(err, errExplicitUnauthorized) {
				slog.Warn("refresh service authorization", "error", err)
				var remote *serviceError
				if errors.As(err, &remote) {
					delay = max(delay, time.Until(remote.RetryAt))
				}
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-c.leaseChanged:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (c *Controller) revokeConfiguration(attempt *storedSession) {
	if attempt == nil {
		return
	}
	c.configuration.mu.Lock()
	defer c.configuration.mu.Unlock()
	if _, err := c.revokeConfigurationLocked(attempt.SessionID, attempt.Generation); err != nil {
		slog.Warn("remove revoked configuration cache", "error", err)
	}
}
