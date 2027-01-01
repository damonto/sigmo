package internet

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"golang.org/x/sync/semaphore"
)

// modemSessions owns the published data paths and their per-device operation
// gates. Queuing must not wait for route persistence or another modem's I/O.
type modemSessions struct {
	operationMu sync.Mutex
	operations  map[string]*semaphore.Weighted
	mu          sync.Mutex
	modems      map[string]*modemState
}

func (c *modemSessions) modemLock(modemID string) *semaphore.Weighted {
	modemID = strings.TrimSpace(modemID)
	c.operationMu.Lock()
	defer c.operationMu.Unlock()
	if c.operations == nil {
		c.operations = make(map[string]*semaphore.Weighted)
	}
	lock := c.operations[modemID]
	if lock == nil {
		lock = semaphore.NewWeighted(1)
		c.operations[modemID] = lock
	}
	return lock
}

// acquireModem lets canceled requests leave the operation queue without
// starting hardware work or spawning a goroutine solely to wait for a lock.
func (c *modemSessions) acquireModem(ctx context.Context, modemID string) (func(), error) {
	lock := c.modemLock(modemID)
	if err := lock.Acquire(ctx, 1); err != nil {
		return nil, fmt.Errorf("wait for modem operation: %w", err)
	}
	return func() { lock.Release(1) }, nil
}

func (c *modemSessions) lockModem(modemID string) func() {
	lock := c.modemLock(modemID)
	// Background acquisition cannot be canceled.
	_ = lock.Acquire(context.Background(), 1)
	return func() { lock.Release(1) }
}

// modemState is keyed by equipment identifier and protected by modemSessions.mu.
// Active connections belong to a device generation. Preferences and pending
// migrations survive a reload but can only be used for their original ICCID.
type modemState struct {
	bearer        *trackedConnection
	qmap          *qmapConnection
	preferences   profilePreferences
	qmapEnabled   bool
	pendingNormal *profilePreferences
	qualcomm410   qualcomm410State
	airplaneMode  *bool
}

// modemStateLocked returns the mutable state while the caller holds c.mu.
func (c *modemSessions) modemStateLocked(modemID string) *modemState {
	if c.modems == nil {
		c.modems = make(map[string]*modemState)
	}
	state := c.modems[modemID]
	if state == nil {
		state = &modemState{}
		c.modems[modemID] = state
	}
	return state
}

func (c *modemSessions) connection(modemID string) (trackedConnection, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modems[modemID]
	if state == nil || state.bearer == nil {
		return trackedConnection{}, false
	}
	return *state.bearer, true
}

func (s *modemState) setBearer(next *trackedConnection) {
	if s.bearer != nil && (next == nil || s.bearer.diagnostics != next.diagnostics) {
		s.bearer.diagnostics.retire()
	}
	s.bearer = next
}

func (c *modemSessions) storeBearerAndPreferences(modemID string, tracked trackedConnection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modemStateLocked(modemID)
	state.setBearer(&tracked)
	state.cachePreferences(tracked.activation.ICCID, tracked.prefs)
}

func (c *modemSessions) deleteConnection(modemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state := c.modems[modemID]; state != nil {
		state.setBearer(nil)
	}
}

func (c *modemSessions) deleteConnectionAndPreference(modemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state := c.modems[modemID]; state != nil {
		state.setBearer(nil)
		state.preferences = profilePreferences{}
	}
}
