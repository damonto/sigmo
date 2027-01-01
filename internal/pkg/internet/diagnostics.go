package internet

import (
	"context"
	"strings"
	"sync"

	"github.com/damonto/sigmo/internal/pkg/netlink"
)

// diagnosticMonitor keeps speed test reservations independent of route and
// session locks. Each traffic meter is sampled under its modem's operation lock.
type diagnosticMonitor struct {
	mu            sync.Mutex
	speedTests    map[string]struct{}
	readLinkBytes func(string) (netlink.LinkBytes, error)
}

// Diagnostic work lives only as long as the tracked cellular connection.
// Copies of trackedConnection share its diagnostics, even when preferences change.
type connectionDiagnostics struct {
	lifetime context.Context
	cancel   context.CancelFunc
	publicIP publicIPCache
}

func (s *connectionDiagnostics) retire() {
	if s != nil {
		s.cancel()
	}
}

func (c *diagnosticMonitor) startConnectionMonitoring(tracked *trackedConnection) {
	tracked.traffic = c.startConnectionTraffic(tracked.interfaceName)
	lifetime, cancel := context.WithCancel(context.Background())
	tracked.diagnostics = &connectionDiagnostics{lifetime: lifetime, cancel: cancel}
}

// The caller holds the modem operation lock until it has captured the route.
func (c *Connector) diagnosticsLocked(ctx context.Context, access modemAccess) (*Connection, *connectionDiagnostics, error) {
	var tracked trackedConnection
	if qmap := c.sessions.qmapConnection(access.modem); qmap != nil {
		tracked = qmap.primary.tracked
	} else {
		tracked, _ = c.sessions.connection(access.id())
	}
	if tracked.modemGeneration != access.generation() || tracked.activation != access.simIdentity() ||
		tracked.diagnostics == nil || tracked.diagnostics.lifetime.Err() != nil {
		return nil, nil, ErrNotConnected
	}
	connection, err := c.currentModemLocked(ctx, access)
	if err != nil {
		return nil, nil, err
	}
	if connection.Status != StatusConnected || strings.TrimSpace(connection.InterfaceName) == "" ||
		connection.SessionID == "" || connection.SessionID != tracked.sessionID() {
		return nil, nil, ErrNotConnected
	}
	return connection, tracked.diagnostics, nil
}
