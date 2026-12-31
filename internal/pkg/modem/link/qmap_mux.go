package link

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

type qmapMuxInterface struct {
	name  string
	index int
}

// SupportsQMAP checks the USB data port and the driver's mux control without
// changing the data format or opening a QMI client.
func SupportsQMAP(modem *mmodem.Modem) bool {
	parent, err := qmapParentInterface(modem)
	if err != nil {
		return false
	}
	if _, err := qmapInterfaceNumber(parent); err != nil {
		return false
	}
	_, err = qmapMuxIDs(parent)
	return err == nil
}

// QMAPParent returns the underlying USB network interface for a QMI modem.
func QMAPParent(m *mmodem.Modem) (string, error) { return qmapParentInterface(m) }

// QMAPMuxName returns an existing mux name, or an empty name if unallocated.
func QMAPMuxName(modem *mmodem.Modem, id uint8) (string, error) {
	parent, err := qmapParentInterface(modem)
	if err != nil {
		return "", err
	}
	name, err := qmapMuxInterfaceName(parent, id)
	if errors.Is(err, errQMAPMuxNotFound) {
		return "", nil
	}
	return name, err
}

func qmapParentInterface(modem *mmodem.Modem) (string, error) {
	port, err := modem.PrimaryControlPort()
	if err != nil {
		return "", err
	}
	if port.PortType != wwanmodem.PortQMI {
		return "", wwan.ErrUnsupported
	}
	return modem.NetworkInterface(port)
}

func qmapInterfaceNumber(parent string) (uint32, error) {
	target, err := os.Readlink(filepath.Join("/sys/class/net", parent, "device"))
	if err != nil {
		return 0, fmt.Errorf("read QMAP USB interface: %w", err)
	}
	_, value, ok := strings.Cut(filepath.Base(target), ":1.")
	if !ok {
		return 0, fmt.Errorf("parse QMAP USB interface %q", target)
	}
	n, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("parse QMAP USB interface number: %w", err)
	}
	return uint32(n), nil
}

// ensureQMIMux reports ownership even when resolving the new interface fails.
func ensureQMIMux(parent string, muxID uint8) (string, bool, error) {
	name, err := qmapMuxInterfaceName(parent, muxID)
	if err == nil {
		return name, false, nil
	}
	if !errors.Is(err, errQMAPMuxNotFound) {
		return "", false, err
	}
	path := filepath.Join("/sys/class/net", parent, "qmi", "add_mux")
	addErr := os.WriteFile(path, []byte(strconv.Itoa(int(muxID))), 0)
	if addErr != nil && !errors.Is(addErr, syscall.EINVAL) {
		return "", false, fmt.Errorf("create QMAP mux %d: %w", muxID, addErr)
	}
	created := addErr == nil
	name, err = qmapMuxInterfaceName(parent, muxID)
	if err != nil {
		return "", created, fmt.Errorf("find QMAP mux %d interface: %w", muxID, err)
	}
	return name, created, nil
}

func removeNewQMAPMux(parent string, muxID uint8, created bool) error {
	if !created {
		return nil
	}
	return removeQMAPMuxes(parent, muxID)
}

// RemoveQMAPMuxes removes mux netdevs after their WDS sessions have stopped.
func RemoveQMAPMuxes(modem *mmodem.Modem, muxIDs ...uint8) error {
	if modem == nil {
		return errModemRequired
	}
	parent, err := qmapParentInterface(modem)
	if err != nil {
		return err
	}
	return removeQMAPMuxes(parent, muxIDs...)
}

func removeQMAPMuxes(parent string, muxIDs ...uint8) error {
	current, err := qmapMuxIDs(parent)
	if err != nil {
		return err
	}
	path := filepath.Join("/sys/class/net", parent, "qmi", "del_mux")
	var result error
	for _, muxID := range slices.Backward(muxIDs) {
		if !slices.Contains(current, muxID) {
			continue
		}
		if err := os.WriteFile(path, []byte(strconv.Itoa(int(muxID))), 0); err != nil && !errors.Is(err, syscall.EINVAL) {
			result = errors.Join(result, fmt.Errorf("delete QMAP mux %d: %w", muxID, err))
		}
	}
	return result
}

func qmapMuxInterfaceName(parent string, muxID uint8) (string, error) {
	ids, err := qmapMuxIDs(parent)
	if err != nil {
		return "", err
	}
	interfaces, err := qmapMuxInterfaces(parent)
	if err != nil {
		return "", err
	}
	return matchQMAPMuxInterface(muxID, ids, interfaces)
}

func qmapMuxIDs(parent string) ([]uint8, error) {
	path := filepath.Join("/sys/class/net", parent, "qmi", "add_mux")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read QMAP mux IDs: %w", err)
	}
	fields := strings.Fields(string(data))
	ids := make([]uint8, 0, len(fields))
	for _, field := range fields {
		value, err := strconv.ParseUint(field, 0, 8)
		if err != nil {
			return nil, fmt.Errorf("parse QMAP mux ID %q: %w", field, err)
		}
		ids = append(ids, uint8(value))
	}
	return ids, nil
}

func qmapMuxInterfaces(parent string) ([]qmapMuxInterface, error) {
	dir := filepath.Join("/sys/class/net", parent)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list QMAP interfaces: %w", err)
	}
	var interfaces []qmapMuxInterface
	for _, entry := range entries {
		name, ok := strings.CutPrefix(entry.Name(), "upper_")
		if !ok || !strings.HasPrefix(name, "qmimux") {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/sys/class/net", name, "ifindex"))
		if err != nil {
			return nil, fmt.Errorf("read QMAP interface %s index: %w", name, err)
		}
		index, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			return nil, fmt.Errorf("parse QMAP interface %s index: %w", name, err)
		}
		interfaces = append(interfaces, qmapMuxInterface{name: name, index: index})
	}
	slices.SortFunc(interfaces, func(a, b qmapMuxInterface) int {
		return a.index - b.index
	})
	return interfaces, nil
}

func matchQMAPMuxInterface(muxID uint8, ids []uint8, interfaces []qmapMuxInterface) (string, error) {
	if len(ids) != len(interfaces) {
		return "", fmt.Errorf("QMAP mux count %d does not match interface count %d", len(ids), len(interfaces))
	}
	for i, id := range ids {
		if id == muxID {
			return interfaces[i].name, nil
		}
	}
	return "", fmt.Errorf("%w: %d", errQMAPMuxNotFound, muxID)
}
