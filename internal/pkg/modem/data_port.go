package modem

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

// PrimaryControlPort returns the QMI or MBIM port opened by discovery.
func (m *Modem) PrimaryControlPort() (ModemPort, error) {
	if m == nil {
		return ModemPort{}, errModemRequired
	}
	port := m.primaryPort()
	if isDevicePortType(port.PortType) {
		return port, nil
	}
	return ModemPort{}, wwan.ErrUnsupported
}

func (m *Modem) primaryPort() ModemPort {
	if m == nil {
		return ModemPort{}
	}
	if m.core != nil {
		port := m.core.Port()
		return ModemPort{PortType: port.Type, Device: port.Path}
	}
	primary := strings.TrimSpace(m.PrimaryPort)
	if primary != "" {
		for _, port := range m.Ports {
			if strings.TrimSpace(port.Device) == primary {
				return port
			}
		}
	}
	return ModemPort{}
}

// NetworkInterface returns the preferred network interface associated with a
// control port. A single unassigned interface can be used by a single control
// port when discovery has no association for it.
func (m *Modem) NetworkInterface(control ModemPort) (string, error) {
	if m == nil {
		return "", errModemRequired
	}
	device := strings.TrimSpace(control.Device)
	if device == "" || !isDevicePortType(control.PortType) {
		return "", wwan.ErrUnsupported
	}

	var assigned ModemPort
	var unassigned string
	var controlCount, unassignedCount int
	var hasControl bool
	fixedName := m.qualcomm410Interface(control)
	for _, port := range m.Ports {
		if isDevicePortType(port.PortType) && strings.TrimSpace(port.Device) != "" {
			controlCount++
			hasControl = hasControl || port.PortType == control.PortType && strings.TrimSpace(port.Device) == device
		}
		name := strings.TrimSpace(port.Device)
		if port.PortType != wwanmodem.PortNetwork || name == "" {
			continue
		}
		port.Device = filepath.Base(name)
		if fixedName != "" && port.Device == fixedName {
			return fixedName, nil
		}
		owner := strings.TrimSpace(port.ControlPath)
		if owner == "" {
			unassigned = port.Device
			unassignedCount++
			continue
		}
		if owner == device && (assigned.Device == "" ||
			port.interfaceNumber < assigned.interfaceNumber ||
			port.interfaceNumber == assigned.interfaceNumber && port.Device < assigned.Device) {
			assigned = port
		}
	}
	if fixedName == "" {
		if assigned.Device != "" {
			return assigned.Device, nil
		}
		if hasControl && controlCount == 1 && unassignedCount == 1 {
			return unassigned, nil
		}
	}
	return "", fmt.Errorf("select network interface for %s: %w", device, wwan.ErrUnsupported)
}
