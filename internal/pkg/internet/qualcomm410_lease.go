package internet

import (
	"context"
	"fmt"
	"strings"
)

type qualcomm410DataFormatLease interface {
	Close() error
}

// InvalidateQualcomm410 drops the WDA lease when the registry removes or
// replaces a modem. QMI clients cannot survive that device generation; the
// next enable restores an active bearer or waits for the next connection.
func (c *Connector) InvalidateQualcomm410(modemID string) error {
	modemID = strings.TrimSpace(modemID)
	if modemID == "" {
		return nil
	}
	defer c.sessions.lockModem(modemID)()

	state := c.sessions.qualcomm410StateFor(modemID)
	if !state.selected && state.lease == nil {
		return nil
	}
	if tracked, ok := c.sessions.connection(modemID); ok && !state.reconnectPending {
		state.scheduleReconnect(tracked.activation.ICCID, tracked.prefs)
	}
	state.reloadPending = true
	err := state.releaseLease()
	c.sessions.setQualcomm410State(modemID, state)
	if err != nil {
		return fmt.Errorf("release invalidated Qualcomm 410 Internet WDA lease: %w", err)
	}
	return nil
}

func (c *Connector) bindQualcomm410Generation(modemID string, generation uint64) error {
	state := c.sessions.qualcomm410StateFor(modemID)
	if generation == 0 || state.generation == generation {
		return nil
	}
	var closeErr error
	if state.generation != 0 && state.lease != nil {
		closeErr = state.releaseLease()
		state.reloadPending = true
	}
	state.generation = generation
	c.sessions.setQualcomm410State(modemID, state)
	if closeErr != nil {
		return fmt.Errorf("release stale Qualcomm 410 Internet WDA lease: %w", closeErr)
	}
	return nil
}

// prepareQualcomm410DataPathLocked acquires the mode-scoped WDA lease before
// any WDS bearer attempt. A failed bearer intentionally leaves the lease held
// so a retry in the same selected mode starts from the required data format.
func (c *Connector) prepareQualcomm410DataPathLocked(ctx context.Context, modemID string) error {
	state := c.sessions.qualcomm410StateFor(modemID)
	if !state.selected || state.lease != nil {
		return nil
	}
	lease, err := c.qualcomm410OperationSet().openLease(ctx)
	if err != nil {
		return fmt.Errorf("acquire Qualcomm 410 Internet WDA lease: %w", err)
	}
	state.lease = lease
	c.sessions.setQualcomm410State(modemID, state)
	return nil
}

func (s *qualcomm410State) releaseLease() error {
	if s.lease == nil {
		return nil
	}
	lease := s.lease
	s.lease = nil
	return lease.Close()
}
