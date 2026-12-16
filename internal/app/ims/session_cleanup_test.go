package ims

import "testing"

func TestStopByDevicePreservesReplacementDuringCleanup(t *testing.T) {
	c := &coordinator{sessions: make(map[string]*sessionState)}
	replacement := &sessionState{id: 3, deviceKey: "port", generation: 2}
	// Whichever session closes first, simulate the other modem restarting
	// before the old device's cleanup reaches it.
	var replaced string
	for i, id := range []string{"a", "b"} {
		c.sessions[id] = &sessionState{
			id: uint64(i + 1), deviceKey: "port", generation: 1,
			cancel: func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				for other := range c.sessions {
					replaced = other
					c.sessions[other] = replacement
				}
			},
		}
	}
	c.stopByDevice(t.Context(), "port", 1)
	if replaced == "" || len(c.sessions) != 1 || c.sessions[replaced] != replacement {
		t.Fatal("device cleanup removed a replacement session")
	}
}
