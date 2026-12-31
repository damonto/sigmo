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
	if modem == nil {
		return nil
	}
	return c.invalidateModemGeneration(ctx, modem.EquipmentIdentifier, modem.Generation())
}

func (c *Connector) invalidateModemGeneration(ctx context.Context, modemID string, generation uint64) error {
	modemID = strings.TrimSpace(modemID)
	if modemID == "" {
		return nil
	}
	unlock, lockErr := c.acquireModem(ctx, modemID)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	defer c.lockRoutes()()

	var (
		tracked    *trackedConnection
		qmap       *qmapConnection
		lease      qualcomm410DataFormatLease
		interfaces []string
	)
	c.mu.Lock()
	runtime := c.modems[modemID]
	if runtime == nil {
		c.mu.Unlock()
		return nil
	}
	if current := runtime.bearer; current != nil && current.modemGeneration == generation {
		tracked = current
		runtime.setBearer(nil)
	}
	if current := runtime.qmap; current != nil && current.generation == generation {
		current.primary.tracked.diagnostics.retire()
		qmap = current
		runtime.qmap = nil
	}
	state := &runtime.qualcomm410
	if state.generation == generation && (state.selected || state.lease != nil) {
		if !state.reconnectPending {
			switch {
			case tracked != nil:
				state.scheduleReconnect(tracked.profileID, tracked.prefs)
			case qmap != nil:
				state.scheduleReconnect(qmap.primary.tracked.profileID, qmap.primary.tracked.prefs)
			}
		}
		state.reloadPending = true
		lease = state.lease
		state.lease = nil
	}
	c.mu.Unlock()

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
	if tracked != nil {
		appendInterface(tracked.interfaceName)
		result = errors.Join(result, c.cleanupTracked(ctx, modemID, *tracked))
	}
	if qmap != nil {
		appendInterface(qmap.primary.tracked.interfaceName)
		result = errors.Join(result, c.releaseQMAP(ctx, qmap))
	}
	if tracked != nil || qmap != nil {
		result = errors.Join(result, c.cleanupStaleConnectionState(ctx, modemID, interfaces...))
	}
	if result != nil {
		return fmt.Errorf("invalidate modem %s generation %d: %w", modemID, generation, result)
	}
	return nil
}
