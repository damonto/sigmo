package modem

import "log/slog"

func (r *Registry) trackSIMIdentity(current *Modem) {
	if r == nil || current == nil {
		return
	}
	r.mu.Lock()
	if r.simIdentities == nil {
		r.simIdentities = make(map[*Modem]SIMIdentity)
	}
	r.simIdentities[current] = current.SIMIdentity()
	r.mu.Unlock()
}

func (r *Registry) publishSIMChanged(current *Modem, previous SIMIdentity) {
	if r == nil || current == nil {
		return
	}
	r.mu.Lock()
	path := r.keyForModemLocked(current)
	if path == "" {
		r.mu.Unlock()
		return
	}
	if r.simIdentities == nil {
		r.simIdentities = make(map[*Modem]SIMIdentity)
	}
	// Read under the registry lock so concurrent watcher notifications cannot
	// overwrite a newer activation with an older snapshot.
	next := current.SIMIdentity()
	if tracked, ok := r.simIdentities[current]; ok {
		previous = tracked
	}
	r.simIdentities[current] = next
	if previous == next {
		r.mu.Unlock()
		return
	}
	current.markNetworkStateChanged()
	snapshot := r.copyModemsLocked()
	subscribers := append([]subscription(nil), r.subs...)
	r.mu.Unlock()
	slog.Info(
		"SIM profile changed",
		"imei", current.EquipmentIdentifier,
		"generation", current.Generation(),
		"previous_slot", previous.Slot,
		"slot", next.Slot,
		"previous_iccid", previous.ICCID,
		"iccid", next.ICCID,
	)
	r.publish(subscribers, ModemEvent{
		Type:        ModemEventSIMChanged,
		Modem:       current,
		Path:        path,
		Generation:  current.Generation(),
		PreviousSIM: previous,
		CurrentSIM:  next,
		Snapshot:    snapshot,
	})
}
