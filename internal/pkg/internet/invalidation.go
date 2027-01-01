package internet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

// InvalidateModem releases process-owned resources tied to one modem
// generation. Preferences remain available so a replacement generation can
// restore the connection without inheriting stale bearer or host state.
func (c *Connector) InvalidateModem(ctx context.Context, modem *mmodem.Modem) error {
	return c.invalidateConnections(ctx, modem, false)
}

// ReconcileSIMChange retires connections that belong to an earlier SIM activation.
func (c *Connector) ReconcileSIMChange(ctx context.Context, modem *mmodem.Modem) error {
	return c.invalidateConnections(ctx, modem, true)
}

func (c *Connector) invalidateConnections(ctx context.Context, modem *mmodem.Modem, keepActiveSIM bool) error {
	if modem == nil {
		return nil
	}
	modemID := strings.TrimSpace(modem.EquipmentIdentifier)
	generation := modem.Generation()
	if modemID == "" {
		return nil
	}
	unlock, lockErr := c.sessions.acquireModem(ctx, modemID)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	defer c.host.lockRoutes()()

	// A connection to the new SIM can finish while its notification waits for
	// the modem lock. Even the same ICCID and slot can have a new activation.
	var active mmodem.SIMIdentity
	if keepActiveSIM {
		active = modem.SIMIdentity()
	}
	detach := func(owner uint64, activation mmodem.SIMIdentity) bool {
		return owner == generation && (!keepActiveSIM || activation != active)
	}
	var (
		tracked    *trackedConnection
		qmap       *qmapConnection
		lease      qualcomm410DataFormatLease
		interfaces []string
	)
	c.sessions.mu.Lock()
	runtime := c.sessions.modems[modemID]
	if runtime == nil {
		c.sessions.mu.Unlock()
		return nil
	}
	if current := runtime.bearer; current != nil && detach(current.modemGeneration, current.activation) {
		tracked = current
		runtime.setBearer(nil)
	}
	if current := runtime.qmap; current != nil && detach(current.generation, current.primary.tracked.activation) {
		current.primary.tracked.diagnostics.retire()
		qmap = current
		runtime.qmap = nil
	}
	lostConnection := tracked != nil || qmap != nil
	retainedBearer, retainedQMAP := runtime.bearer, runtime.qmap
	state := &runtime.qualcomm410
	// The DATA5 lease belongs to the modem. A SIM notification only starts
	// recovery when it actually removes the connection using that data path.
	if state.generation == generation && (state.selected || state.lease != nil) &&
		(!keepActiveSIM || lostConnection && retainedBearer == nil && retainedQMAP == nil) {
		if !state.reconnectPending {
			switch {
			case tracked != nil:
				state.scheduleReconnect(tracked.activation.ICCID, tracked.prefs)
			case qmap != nil:
				state.scheduleReconnect(qmap.primary.tracked.activation.ICCID, qmap.primary.tracked.prefs)
			}
		}
		state.reloadPending = true
		lease = state.lease
		state.lease = nil
	}
	c.sessions.mu.Unlock()

	appendInterface := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !slices.Contains(interfaces, name) {
			interfaces = append(interfaces, name)
		}
	}
	var result error
	if lease != nil {
		if err := lease.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("release invalidated Qualcomm 410 Internet WDA lease: %w", err))
		}
	}
	switch {
	case tracked != nil && retainedQMAP != nil:
		name := tracked.interfaceName
		result = errors.Join(result, c.host.cleanupSupersededProxy(ctx, modemID, name, retainedQMAP.primary.tracked.interfaceName))
		if !retainedQMAP.usesInterface(name) {
			result = errors.Join(result, c.cleanupBearerNetwork(ctx, *tracked))
		}
	case qmap != nil && retainedBearer != nil:
		result = errors.Join(result,
			c.host.cleanupSupersededProxy(ctx, modemID, qmap.primary.tracked.interfaceName, retainedBearer.interfaceName),
			c.releaseQMAP(ctx, qmap, retainedBearer),
		)
	case lostConnection:
		if tracked != nil {
			appendInterface(tracked.interfaceName)
			result = errors.Join(result, c.cleanupTracked(ctx, modemID, *tracked))
		}
		if qmap != nil {
			appendInterface(qmap.primary.tracked.interfaceName)
			result = errors.Join(result, c.releaseQMAP(ctx, qmap, nil))
		}
		result = errors.Join(result, c.host.cleanupStaleConnectionState(ctx, modemID, interfaces...))
	}
	if result != nil {
		return fmt.Errorf("invalidate modem %s generation %d: %w", modemID, generation, result)
	}
	return nil
}
