package modem

import (
	"log/slog"
	"strings"
)

func currentSIMIdentity(m *Modem) SIMIdentity {
	return m.Snapshot().SIMIdentity
}

func (r *Registry) trackSIMIdentity(current *Modem) {
	if r == nil || current == nil {
		return
	}
	r.mu.Lock()
	if r.simIdentities == nil {
		r.simIdentities = make(map[*Modem]SIMIdentity)
	}
	r.simIdentities[current] = currentSIMIdentity(current)
	r.mu.Unlock()
}

func (r *Registry) publishSIMChanged(current *Modem, previousSlot uint32, previous string) {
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
	next := currentSIMIdentity(current)
	providedPrevious := next
	providedPrevious.Slot = previousSlot
	providedPrevious.ICCID = strings.TrimSpace(previous)
	trackedPrevious, tracked := r.simIdentities[current]
	if tracked {
		providedPrevious = trackedPrevious
	}
	if providedPrevious == next {
		r.simIdentities[current] = next
		r.mu.Unlock()
		return
	}
	r.simIdentities[current] = next
	current.markNetworkStateChanged()
	snapshot := r.copyModemsLocked()
	subscribers := append([]subscription(nil), r.subs...)
	r.mu.Unlock()
	slog.Info(
		"SIM profile changed",
		"imei", current.EquipmentIdentifier,
		"generation", current.Generation(),
		"previous_slot", providedPrevious.Slot,
		"slot", next.Slot,
		"previous_iccid", providedPrevious.ICCID,
		"iccid", next.ICCID,
	)
	r.publish(subscribers, ModemEvent{
		Type:                  ModemEventSIMChanged,
		Modem:                 current,
		Path:                  path,
		Generation:            current.Generation(),
		PreviousSIMSlot:       providedPrevious.Slot,
		SIMSlot:               next.Slot,
		PreviousSIMIdentifier: providedPrevious.ICCID,
		SIMIdentifier:         next.ICCID,
		Snapshot:              snapshot,
	})
}
