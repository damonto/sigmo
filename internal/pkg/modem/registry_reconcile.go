package modem

import (
	"context"
	"fmt"

	wwanmodem "github.com/damonto/wwan-go/modem"
)

func (r *Registry) discoverPresent(ctx context.Context) ([]wwanmodem.Device, map[string]wwanmodem.Device, error) {
	devices, err := r.discover(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("discover modems: %w", err)
	}
	r.proxy.RemoveAbsent(devices)
	present := make(map[string]wwanmodem.Device, len(devices))
	for _, device := range devices {
		key := physicalDeviceKey(device)
		if key == "" {
			continue
		}
		present[key] = device
	}
	r.clearAbsentRecoveryStates(present)
	return devices, present, nil
}

func (r *Registry) reconcile(ctx context.Context) error {
	devices, present, err := r.discoverPresent(ctx)
	if err != nil {
		return err
	}
	for _, device := range devices {
		if physicalDeviceKey(device) == "" {
			continue
		}
		r.applyDeviceEvent(ctx, wwanmodem.DeviceEvent{Type: wwanmodem.DevicePresent, Device: device})
	}

	r.mu.RLock()
	current := r.copyModemsLocked()
	r.mu.RUnlock()
	for key, modem := range current {
		if _, ok := present[key]; ok {
			continue
		}
		if modem != nil && devicePresentInSnapshot(modem.deviceInfo, present) {
			continue
		}
		r.removeModemWithCause(key, modem, ErrNotFound)
	}
	r.abortAbsentSIMChanges(present)
	return nil
}

func devicePresentInSnapshot(device wwanmodem.Device, devices map[string]wwanmodem.Device) bool {
	for _, candidate := range devices {
		if sameControlDevice(device, candidate) {
			return true
		}
	}
	return false
}
