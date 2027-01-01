package internet

// qualcomm410State records the selected DATA5 data path and its lifecycle.
// Sigmo owns the Internet bearer through wwan-go. The lease keeps DATA5 in WDA
// raw-IP, non-QMAP mode before and throughout each bearer attempt.
type qualcomm410State struct {
	generation           uint64
	selected             bool
	lease                qualcomm410DataFormatLease
	reconnectPending     bool
	reconnectProfileID   string
	reconnectPreferences Preferences
	reloadPending        bool
}

func (s *qualcomm410State) scheduleReconnect(profileID string, prefs Preferences) {
	s.reconnectPending = true
	s.reconnectProfileID = profileID
	s.reconnectPreferences = prefs
}

func (s *qualcomm410State) clearReconnect() {
	s.reconnectPending = false
	s.reconnectProfileID = ""
	s.reconnectPreferences = Preferences{}
}

func (c *modemSessions) qualcomm410SelectedFor(modemID string) bool {
	return c.qualcomm410StateFor(modemID).selected
}

func (c *modemSessions) qualcomm410StateFor(modemID string) qualcomm410State {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state := c.modems[modemID]; state != nil {
		return state.qualcomm410
	}
	return qualcomm410State{}
}

func (c *modemSessions) setQualcomm410State(modemID string, state qualcomm410State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !state.selected && state.lease == nil && !state.reconnectPending && !state.reloadPending {
		state = qualcomm410State{}
	}
	c.modemStateLocked(modemID).qualcomm410 = state
}

// completeQualcomm410ConnectLocked commits a successful bearer attempt. The
// modem operation lock must be held by the caller.
func (c *modemSessions) completeQualcomm410ConnectLocked(modemID string) {
	state := c.qualcomm410StateFor(modemID)
	if !state.selected {
		return
	}
	state.clearReconnect()
	state.reloadPending = false
	c.setQualcomm410State(modemID, state)
}
