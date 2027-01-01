package modem

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
)

func (r *Registry) applyDeviceEvent(ctx context.Context, event wwanmodem.DeviceEvent) {
	key := physicalDeviceKey(event.Device)
	if key == "" {
		return
	}
	if event.Type == wwanmodem.DeviceRemoved {
		r.clearCIDRecoveryState(key)
		r.clearOpenRetry(key)
		r.mu.RLock()
		existingKey, existing := r.findByDeviceLocked(event.Device)
		r.mu.RUnlock()
		for _, port := range event.Device.Ports {
			r.proxy.Remove(port)
		}
		r.removeModemWithCause(existingKey, existing, ErrNotFound)
		r.abortRemovedSIMChanges(event.Device)
		return
	}
	if event.Type == wwanmodem.DeviceAdded {
		r.clearCIDRecoveryState(key)
	}

	r.mu.RLock()
	existingKey, existing := r.findByDeviceLocked(event.Device)
	r.mu.RUnlock()
	if event.Type == wwanmodem.DevicePresent && existing != nil && sameDeviceDescription(existing.deviceInfo, event.Device) {
		r.clearOpenRetry(key)
		return
	}
	if existing != nil {
		// The open below registers the ports in the new description.
		existing.pendingProxyPorts = nil
		for _, previous := range existing.deviceInfo.Ports {
			if !slices.ContainsFunc(event.Device.Ports, func(port wwanmodem.Port) bool {
				return port.Path == previous.Path && port.Type == previous.Type
			}) {
				r.proxy.Remove(previous)
			}
		}
	}
	if existing == nil && r.cidRecoveryState(key) == cidRecoverySuspended {
		r.clearOpenRetry(key)
		return
	}
	if existing != nil && sharesQMIControlPort(existing.deviceInfo, event.Device) {
		// Reuse Reload's retirement order: subscribers release their clients
		// before Close releases the generation's CIDs and a replacement opens.
		r.removeModem(existingKey, existing)
		existingKey, existing = "", nil
	}

	var (
		generation  uint64
		replacement *Modem
	)
	for {
		if ctx.Err() != nil {
			return
		}
		var err error
		replacement, generation, err = r.openGeneration(ctx, event.Device)
		if err == nil {
			break
		}

		slog.Warn("open changed modem", "device", controlPortPath(event.Device), "physical_path", key, "error", err)
		if !errors.Is(err, qcom.QMIErrorClientIDsExhausted) {
			r.scheduleOpenRetry(key)
			return
		}
		state := r.advanceCIDRecoveryState(key)
		if state == cidRecoverySuspended || ctx.Err() != nil {
			r.clearOpenRetry(key)
			return
		}
		if existing != nil {
			// Different control paths can still share the same firmware CID
			// budget. Retire the old generation before the bounded retry.
			r.removeModem(existingKey, existing)
			existingKey, existing = "", nil
		}
	}
	r.clearOpenRetry(key)
	r.installReplacement(ctx, key, replacement, generation, existingKey, existing)
}

// openGeneration bounds each attempt, including startup on a disappearing device.
func (r *Registry) openGeneration(ctx context.Context, device wwanmodem.Device) (*Modem, uint64, error) {
	generation := r.nextGenerationToken()
	openCtx, cancel := context.WithTimeout(ctx, registryOpenTimeout)
	defer cancel()
	current, err := r.open(openCtx, device, generation)
	return current, generation, err
}

// installReplacement commits the new generation under the registry lock, then
// publishes events and closes the previous device outside the lock.
func (r *Registry) installReplacement(ctx context.Context, key string, replacement *Modem, generation uint64, existingKey string, existing *Modem) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		if err := replacement.Close(); err != nil {
			slog.Warn("close replacement modem after registry shutdown", "device", controlPortPath(replacement.deviceInfo), "error", err)
		}
		return
	}
	previousKey, previous := r.findReplacementLocked(key, replacement)
	if previous == nil {
		previousKey, previous = existingKey, existing
	}
	if previousKey != "" && previousKey != key {
		delete(r.modems, previousKey)
	}
	r.modems[key] = replacement
	if previous != nil && previous != replacement {
		previous.retire()
		delete(r.simIdentities, previous)
	}
	if r.simIdentities == nil {
		r.simIdentities = make(map[*Modem]SIMIdentity)
	}
	r.simIdentities[replacement] = replacement.SIMIdentity()
	snapshot := r.copyModemsLocked()
	subscribers := append([]subscription(nil), r.subs...)
	r.mu.Unlock()

	typeOfEvent := ModemEventAdded
	if previous != nil {
		if samePhysicalModem(previous, replacement) {
			typeOfEvent = ModemEventChanged
		} else {
			r.publish(subscribers, ModemEvent{
				Type: ModemEventRemoved, Modem: previous, Path: previousKey,
				Generation: previous.Generation(), Snapshot: snapshot,
			})
		}
	}
	r.publish(subscribers, ModemEvent{
		Type: typeOfEvent, Modem: replacement, Previous: previous, Path: key,
		PreviousPath: previousKey, Generation: generation, Snapshot: snapshot,
	})
	r.watchModem(ctx, replacement)
	if previous != nil {
		if err := previous.Close(); err != nil {
			slog.Warn("close replaced modem", "path", previousKey, "error", err)
		}
	}
}

func (r *Registry) removeModem(key string, existing *Modem) {
	r.removeModemWithCause(key, existing, nil)
}

func (r *Registry) removeModemWithCause(key string, existing *Modem, cause error) {
	if existing == nil {
		return
	}
	r.mu.Lock()
	if current := r.modems[key]; current != existing {
		key = r.keyForModemLocked(existing)
	}
	if key == "" || r.modems[key] != existing {
		r.mu.Unlock()
		return
	}
	delete(r.modems, key)
	delete(r.simIdentities, existing)
	existing.retire()
	if cause != nil {
		r.abortSIMChangeLocked(existing.EquipmentIdentifier, cause)
	}
	snapshot := r.copyModemsLocked()
	subscribers := append([]subscription(nil), r.subs...)
	r.mu.Unlock()
	r.publish(subscribers, ModemEvent{Type: ModemEventRemoved, Modem: existing, Path: key, Generation: existing.Generation(), Snapshot: snapshot})
	if err := existing.Close(); err != nil {
		slog.Warn("close removed modem", "path", key, "error", err)
	}
}

func (r *Registry) findByDeviceLocked(device wwanmodem.Device) (string, *Modem) {
	key := physicalDeviceKey(device)
	if modem := r.modems[key]; modem != nil {
		return key, modem
	}
	for candidateKey, modem := range r.modems {
		if modem != nil && sameControlDevice(modem.deviceInfo, device) {
			return candidateKey, modem
		}
	}
	return "", nil
}

func (r *Registry) findReplacementLocked(key string, replacement *Modem) (string, *Modem) {
	if modem := r.modems[key]; modem != nil {
		return key, modem
	}
	for candidateKey, modem := range r.modems {
		if samePhysicalModem(modem, replacement) {
			return candidateKey, modem
		}
	}
	return "", nil
}

func (r *Registry) keyForModemLocked(target *Modem) string {
	for key, modem := range r.modems {
		if modem == target {
			return key
		}
	}
	return ""
}

func (r *Registry) newerGenerationLocked(current *Modem) *Modem {
	for _, candidate := range r.modems {
		if candidate != nil && candidate.Generation() > current.Generation() && samePhysicalModem(current, candidate) {
			return candidate
		}
	}
	return nil
}

func (r *Registry) publish(subscribers []subscription, event ModemEvent) {
	for _, subscriber := range subscribers {
		if err := subscriber.fn(event); err != nil {
			slog.Error("process modem event", "type", event.Type, "path", event.Path, "error", err)
		}
	}
}

func (r *Registry) nextGenerationToken() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextGeneration++
	return r.nextGeneration
}
