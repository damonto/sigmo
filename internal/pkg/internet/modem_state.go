package internet

// modemState is keyed by equipment identifier and protected by Connector.mu.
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
func (c *Connector) modemStateLocked(modemID string) *modemState {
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

func (c *Connector) connection(modemID string) (trackedConnection, bool) {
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

func (c *Connector) storeBearerAndPreferences(modemID string, tracked trackedConnection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modemStateLocked(modemID)
	state.setBearer(&tracked)
	state.cachePreferences(tracked.profileID, tracked.prefs)
}

func (c *Connector) deleteConnection(modemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state := c.modems[modemID]; state != nil {
		state.setBearer(nil)
	}
}

func (c *Connector) deleteConnectionAndPreference(modemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state := c.modems[modemID]; state != nil {
		state.setBearer(nil)
		state.preferences = profilePreferences{}
	}
}
