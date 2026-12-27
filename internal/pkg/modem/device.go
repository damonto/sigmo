package modem

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	wwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
	"github.com/damonto/wwan-go/mbim"
	wwanmodem "github.com/damonto/wwan-go/modem"
	modemmbim "github.com/damonto/wwan-go/modem/mbim"
	"github.com/damonto/wwan-go/qcom"
	usimcard "github.com/damonto/wwan-go/sim/card"
)

const maxSIMSlot = wwan.MaxSIMSlot

// DeviceEndpoint identifies the protocol port and active SIM used for WWAN access.
type DeviceEndpoint struct {
	Port    ModemPort
	SIMSlot uint8
}

type deviceControl interface {
	ActivateProvisioningIfSIMMissing(ctx context.Context) error
	SIMState(ctx context.Context, target wwan.Target) (wwan.SIMState, error)
	MSISDN(ctx context.Context) (string, error)
	UpdateMSISDN(ctx context.Context, number string) error
}

// Device exposes modem operations without transferring ownership of the
// generation-scoped protocol session. Callers must close USIM readers when
// finished. QMI readers own a client, while MBIM readers borrow the session's.
type Device interface {
	deviceControl
	USIM(ctx context.Context) (usimcard.Reader, error)
	ActiveUSIM(ctx context.Context) (usimcard.Reader, error)
	USIMWithCAT(ctx context.Context, profile wwan.CATProfile) (usimcard.Reader, error)
	WatchSIMRefresh(ctx context.Context) (<-chan wwan.SIMRefreshEvent, error)
	VoLTEStatus(ctx context.Context) (wwan.VoLTEStatus, error)
	PacketServiceStatus(ctx context.Context) (wwan.PacketServiceStatus, error)
	NetworkSelection(ctx context.Context) (wwan.NetworkSelection, error)
	IMSProfile(ctx context.Context) (wwan.IMSProfile, error)
	IMSSTestMode(ctx context.Context) (bool, error)
	SetIMSSTestMode(ctx context.Context, enabled bool) error
}

type deviceControlOpener func(wwan.Config) (deviceControl, error)

type deviceSessionStore struct {
	mu       sync.Mutex
	closed   bool
	sessions map[wwan.Config]*wwan.Session
}

func (s *deviceSessionStore) open(m *Modem, cfg wwan.Config) (Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil, wwanmodem.ErrClosed
	}
	if session := s.sessions[cfg]; session != nil {
		return session, nil
	}
	session, err := openDeviceSession(m, cfg)
	if err != nil {
		return nil, err
	}
	if s.sessions == nil {
		s.sessions = make(map[wwan.Config]*wwan.Session)
	}
	s.sessions[cfg] = session
	return session, nil
}

func openDeviceSession(m *Modem, cfg wwan.Config) (*wwan.Session, error) {
	switch cfg.PortType {
	case wwan.PortTypeQMI:
		if core := m.coreForPort(cfg.Device, wwanmodem.PortQMI); core != nil {
			return wwan.OpenQMISession(cfg, core)
		}
	case wwan.PortTypeMBIM:
		if core := m.coreForPort(cfg.Device, wwanmodem.PortMBIM); core != nil {
			return wwan.OpenMBIMSession(cfg, core)
		}
	}
	return wwan.OpenSession(cfg)
}

func (m *Modem) coreForPort(device string, portType wwanmodem.PortType) *wwanmodem.Modem {
	if m == nil || m.core == nil {
		return nil
	}
	port := m.core.Port()
	if port.Type == portType && strings.TrimSpace(port.Path) == strings.TrimSpace(device) {
		return m.core
	}
	return nil
}

// OpenQMIClient opens a caller-owned client on the active QMI control port.
// A zero slot selects the first slot.
func (m *Modem) OpenQMIClient(ctx context.Context, slot uint8) (*qcom.Client, error) {
	core, err := m.activeCore(wwanmodem.PortQMI)
	if err != nil {
		return nil, err
	}
	if slot == 0 {
		slot = 1
	}
	return core.QMIClient(ctx, slot)
}

// OpenMBIMClient opens a caller-owned client on the active MBIM control port.
func (m *Modem) OpenMBIMClient(ctx context.Context, slot uint8) (*mbim.Client, error) {
	core, err := m.activeCore(wwanmodem.PortMBIM)
	if err != nil {
		return nil, err
	}
	return core.MBIMClient(ctx, slot)
}

// OpenMBIMIMSPDN opens a caller-owned IMS session on the same backend as
// Internet bearers. Close the session when its host network is torn down.
func (m *Modem) OpenMBIMIMSPDN(ctx context.Context, cfg mbim.IMSPDNConfig) (*modemmbim.IMSPDNSession, error) {
	core, err := m.activeCore(wwanmodem.PortMBIM)
	if err != nil {
		return nil, err
	}
	return core.OpenMBIMIMSPDN(ctx, cfg)
}

func (m *Modem) activeCore(portType wwanmodem.PortType) (*wwanmodem.Modem, error) {
	if m == nil {
		return nil, errModemRequired
	}
	select {
	case <-m.Done():
		return nil, wwanmodem.ErrClosed
	default:
	}
	if m.core == nil || m.core.Port().Type != portType {
		return nil, wwan.ErrUnsupported
	}
	return m.core, nil
}

func (s *deviceSessionStore) close() error {
	s.mu.Lock()
	s.closed = true
	sessions := make([]*wwan.Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		sessions = append(sessions, session)
	}
	s.sessions = nil
	s.mu.Unlock()

	var result error
	for _, session := range sessions {
		result = errors.Join(result, session.Close())
	}
	return result
}

// OpenDevice returns a non-owning device facade. QMI and MBIM control clients
// are reused until the modem generation closes.
func OpenDevice(m *Modem) (Device, error) {
	cfg, err := deviceConfig(m)
	if err != nil {
		return nil, err
	}
	return m.deviceSessions.open(m, cfg)
}

func openQMIDeviceForSlot(m *Modem, slot uint8, open deviceControlOpener) (deviceControl, error) {
	cfg, err := qmiDeviceConfigForSlot(m, slot)
	if err != nil {
		return nil, err
	}
	return openDeviceWith(m, cfg, open)
}

func openDeviceForSlot(m *Modem, slot uint8, open deviceControlOpener) (deviceControl, error) {
	cfg, err := deviceConfigForSlot(m, slot)
	if err != nil {
		return nil, err
	}
	return openDeviceWith(m, cfg, open)
}

func openDeviceWith(m *Modem, cfg wwan.Config, open deviceControlOpener) (deviceControl, error) {
	if open == nil {
		return m.deviceSessions.open(m, cfg)
	}
	return open(cfg)
}

func deviceConfig(m *Modem) (wwan.Config, error) {
	endpoint, err := ResolveDeviceEndpoint(m)
	if err != nil {
		return wwan.Config{}, err
	}
	return deviceConfigForEndpoint(endpoint, m.EquipmentIdentifier)
}

func deviceConfigForSlot(m *Modem, slot uint8) (wwan.Config, error) {
	if m == nil {
		return wwan.Config{}, errModemRequired
	}
	if slot == 0 || slot > maxSIMSlot {
		return wwan.Config{}, fmt.Errorf("sim slot %d is out of range", slot)
	}
	port, err := ResolveControlPort(m)
	if err != nil {
		return wwan.Config{}, err
	}
	return deviceConfigForEndpoint(DeviceEndpoint{Port: port, SIMSlot: slot}, m.EquipmentIdentifier)
}

func qmiDeviceConfigForSlot(m *Modem, slot uint8) (wwan.Config, error) {
	if m == nil {
		return wwan.Config{}, errModemRequired
	}
	port, err := selectQMIDevicePort(m)
	if err != nil {
		return wwan.Config{}, err
	}
	return wwan.Config{
		PortType: wwan.PortTypeQMI,
		Device:   port.Device,
		Slot:     slot,
		IMEI:     m.EquipmentIdentifier,
	}, nil
}

func deviceConfigForEndpoint(endpoint DeviceEndpoint, imei string) (wwan.Config, error) {
	portType, ok := devicePortType(endpoint.Port.PortType)
	if !ok {
		return wwan.Config{}, wwan.ErrUnsupported
	}
	return wwan.Config{
		PortType: portType,
		Device:   endpoint.Port.Device,
		Slot:     endpoint.SIMSlot,
		IMEI:     imei,
	}, nil
}

// ResolveDeviceEndpoint selects the primary QMI or MBIM port, then falls back
// to QMI and MBIM in that order.
func ResolveDeviceEndpoint(m *Modem) (DeviceEndpoint, error) {
	if m == nil {
		return DeviceEndpoint{}, errModemRequired
	}
	slot, err := ActiveSIMSlot(m)
	if err != nil {
		return DeviceEndpoint{}, err
	}
	port, err := ResolveControlPort(m)
	if err != nil {
		return DeviceEndpoint{}, err
	}
	return DeviceEndpoint{Port: port, SIMSlot: slot}, nil
}

// ResolveControlPort returns the primary QMI or MBIM port. When a device has
// no active primary, it falls back to a discovered QMI port, then MBIM.
func ResolveControlPort(m *Modem) (ModemPort, error) {
	if m == nil {
		return ModemPort{}, errModemRequired
	}
	if primary, err := m.PrimaryControlPort(); err == nil {
		return primary, nil
	}

	for _, want := range []wwanmodem.PortType{wwanmodem.PortQMI, wwanmodem.PortMBIM} {
		for _, port := range m.Ports {
			if port.PortType != want || strings.TrimSpace(port.Device) == "" {
				continue
			}
			return port, nil
		}
	}
	return ModemPort{}, wwan.ErrUnsupported
}

func selectQMIDevicePort(m *Modem) (ModemPort, error) {
	if primary, err := m.PrimaryControlPort(); err == nil && primary.PortType == wwanmodem.PortQMI {
		return primary, nil
	}
	for _, port := range m.Ports {
		if port.PortType != wwanmodem.PortQMI || strings.TrimSpace(port.Device) == "" {
			continue
		}
		return port, nil
	}
	return ModemPort{}, wwan.ErrUnsupported
}

func isDevicePortType(portType wwanmodem.PortType) bool {
	return portType == wwanmodem.PortQMI || portType == wwanmodem.PortMBIM
}

func devicePortType(portType wwanmodem.PortType) (wwan.PortType, bool) {
	switch portType {
	case wwanmodem.PortQMI:
		return wwan.PortTypeQMI, true
	case wwanmodem.PortMBIM:
		return wwan.PortTypeMBIM, true
	default:
		return 0, false
	}
}

// ActiveSIMSlot returns the selected SIM slot, defaulting an unknown slot to
// the first slot.
func ActiveSIMSlot(m *Modem) (uint8, error) {
	if m == nil {
		return 0, errModemRequired
	}
	slot := m.SIMIdentity().Slot
	if slot == 0 {
		return 1, nil
	}
	if slot > maxSIMSlot {
		return 0, fmt.Errorf("sim slot %d is out of range", slot)
	}
	return uint8(slot), nil
}

func deviceTargetSlot(m *Modem, target SIMTarget) (uint8, error) {
	if m == nil {
		return 0, errModemRequired
	}
	slot, err := ActiveSIMSlot(m)
	if err != nil {
		return 0, err
	}
	if target.Slot != 0 {
		if target.Slot > maxSIMSlot {
			return 0, fmt.Errorf("sim slot %d is out of range", target.Slot)
		}
		return uint8(target.Slot), nil
	}
	return slot, nil
}
