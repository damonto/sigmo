package netlink

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// IPv6Autoconfiguration is the interface state controlled by Linux autoconf
// and accept_ra sysctls.
type IPv6Autoconfiguration struct {
	Autoconf int
	AcceptRA int
}

func SetUp(name string) error {
	return setLinkUp(name, true)
}

// SetDown clears IFF_UP so drivers such as qmi_wwan can safely change their
// link-layer framing through sysfs.
func SetDown(name string) error {
	return setLinkUp(name, false)
}

func setLinkUp(name string, up bool) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return fmt.Errorf("open control socket: %w", err)
	}
	defer unix.Close(fd)

	ifr, err := unix.NewIfreq(name)
	if err != nil {
		return fmt.Errorf("prepare interface flags: %w", err)
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return fmt.Errorf("read interface flags: %w", err)
	}
	ifr.SetUint16(interfaceFlagsWithLinkState(ifr.Uint16(), up))
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		return fmt.Errorf("set interface link state: %w", err)
	}
	return nil
}

func interfaceFlagsWithLinkState(flags uint16, up bool) uint16 {
	if up {
		return flags | unix.IFF_UP
	}
	return flags &^ unix.IFF_UP
}

// DisableIPv6Autoconfiguration keeps a dedicated cellular PDN from installing
// SLAAC addresses and RA default routes that would take traffic from Internet.
func DisableIPv6Autoconfiguration(name string) error {
	return disableIPv6Autoconfiguration("/proc/sys/net/ipv6/conf", name, os.WriteFile)
}

func disableIPv6Autoconfiguration(root, name string, writeFile func(string, []byte, os.FileMode) error) error {
	return setIPv6Autoconfiguration(root, name, IPv6Autoconfiguration{}, writeFile)
}

// ReadIPv6Autoconfiguration reads the state needed to restore an interface
// after a failed dedicated-PDN configuration.
func ReadIPv6Autoconfiguration(name string) (IPv6Autoconfiguration, error) {
	return readIPv6Autoconfiguration("/proc/sys/net/ipv6/conf", name, os.ReadFile)
}

func readIPv6Autoconfiguration(root, name string, readFile func(string) ([]byte, error)) (IPv6Autoconfiguration, error) {
	name, err := validInterfaceName(name)
	if err != nil {
		return IPv6Autoconfiguration{}, err
	}
	read := func(setting string) (int, error) {
		path := filepath.Join(root, name, setting)
		raw, err := readFile(path)
		if err != nil {
			return 0, fmt.Errorf("read IPv6 %s on %s: %w", setting, name, err)
		}
		value, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			return 0, fmt.Errorf("parse IPv6 %s on %s: %w", setting, name, err)
		}
		return value, nil
	}
	autoconf, err := read("autoconf")
	if err != nil {
		return IPv6Autoconfiguration{}, err
	}
	acceptRA, err := read("accept_ra")
	if err != nil {
		return IPv6Autoconfiguration{}, err
	}
	return IPv6Autoconfiguration{Autoconf: autoconf, AcceptRA: acceptRA}, nil
}

// SetIPv6Autoconfiguration restores Linux autoconf and accept_ra sysctls.
func SetIPv6Autoconfiguration(name string, cfg IPv6Autoconfiguration) error {
	return setIPv6Autoconfiguration("/proc/sys/net/ipv6/conf", name, cfg, os.WriteFile)
}

func setIPv6Autoconfiguration(root, name string, cfg IPv6Autoconfiguration, writeFile func(string, []byte, os.FileMode) error) error {
	name, err := validInterfaceName(name)
	if err != nil {
		return err
	}
	if cfg.Autoconf < 0 || cfg.Autoconf > 1 {
		return fmt.Errorf("IPv6 autoconf value %d is outside 0..1", cfg.Autoconf)
	}
	if cfg.AcceptRA < 0 || cfg.AcceptRA > 2 {
		return fmt.Errorf("IPv6 accept_ra value %d is outside 0..2", cfg.AcceptRA)
	}
	settings := []struct {
		name  string
		value int
	}{
		{name: "autoconf", value: cfg.Autoconf},
		{name: "accept_ra", value: cfg.AcceptRA},
	}
	var result error
	for _, setting := range settings {
		path := filepath.Join(root, name, setting.name)
		if err := writeFile(path, []byte(strconv.Itoa(setting.value)), 0o644); err != nil {
			result = errors.Join(result, fmt.Errorf("set IPv6 %s on %s: %w", setting.name, name, err))
		}
	}
	return result
}

func validInterfaceName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("interface name is required")
	}
	if name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) || strings.ContainsRune(name, 0) {
		return "", errors.New("interface name is invalid")
	}
	return name, nil
}

func SetMTU(name string, mtu uint32) error {
	if mtu == 0 {
		return nil
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return fmt.Errorf("open control socket: %w", err)
	}
	defer unix.Close(fd)

	ifr, err := unix.NewIfreq(name)
	if err != nil {
		return fmt.Errorf("prepare interface mtu: %w", err)
	}
	ifr.SetUint32(mtu)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFMTU, ifr); err != nil {
		return fmt.Errorf("set interface mtu: %w", err)
	}
	return nil
}

func AddVLAN(parentName, name string, id uint16) error {
	if id == 0 || id > 4094 {
		return fmt.Errorf("VLAN ID %d is out of range", id)
	}
	parent, err := net.InterfaceByName(parentName)
	if err != nil {
		return fmt.Errorf("find VLAN parent interface: %w", err)
	}
	if name == "" {
		return errors.New("VLAN interface name is required")
	}
	msg := vlanLinkMessage(parent.Index, name, id)
	if err := send(unix.RTM_NEWLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_EXCL, msg); err != nil {
		return fmt.Errorf("create VLAN interface %s: %w", name, err)
	}
	return nil
}

func DeleteLink(name string) error {
	ifi, err := lookupInterface(name)
	if err != nil {
		if errors.Is(err, ErrInterfaceNotFound) {
			return nil
		}
		return fmt.Errorf("find interface: %w", err)
	}
	msg := make([]byte, unix.SizeofIfInfomsg)
	binary.NativeEndian.PutUint32(msg[4:8], uint32(ifi.Index))
	if err := send(unix.RTM_DELLINK, unix.NLM_F_REQUEST|unix.NLM_F_ACK, msg); err != nil {
		if errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENOENT) {
			return nil
		}
		return fmt.Errorf("delete interface %s: %w", name, err)
	}
	return nil
}

func vlanLinkMessage(parentIndex int, name string, id uint16) []byte {
	msg := make([]byte, unix.SizeofIfInfomsg)
	parent := make([]byte, 4)
	binary.NativeEndian.PutUint32(parent, uint32(parentIndex))
	msg = appendAttr(msg, unix.IFLA_LINK, parent)
	msg = appendAttr(msg, unix.IFLA_IFNAME, append([]byte(name), 0))

	vlanID := make([]byte, 2)
	binary.NativeEndian.PutUint16(vlanID, id)
	infoData := appendAttr(nil, unix.IFLA_VLAN_ID, vlanID)
	linkInfo := appendAttr(nil, unix.IFLA_INFO_KIND, []byte("vlan\x00"))
	linkInfo = appendAttr(linkInfo, unix.IFLA_INFO_DATA|unix.NLA_F_NESTED, infoData)
	return appendAttr(msg, unix.IFLA_LINKINFO|unix.NLA_F_NESTED, linkInfo)
}
