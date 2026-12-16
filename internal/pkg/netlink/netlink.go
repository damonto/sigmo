package netlink

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	FamilyIPv4 = unix.AF_INET
	FamilyIPv6 = unix.AF_INET6
)

var (
	ErrDefaultRouteExists = errors.New("default route already exists")
	// ErrInterfaceNotFound means the named link no longer exists.
	ErrInterfaceNotFound = errors.New("network interface not found")
)

// Deletion is idempotent when a route, address, or its interface has disappeared.
func ignoreMissingOnDelete(err error) error {
	if errors.Is(err, ErrInterfaceNotFound) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}

func lookupInterface(name string) (*net.Interface, error) {
	ifi, lookupErr := net.InterfaceByName(name)
	if lookupErr == nil {
		return ifi, nil
	}
	interfaces, listErr := net.Interfaces()
	if listErr != nil {
		return nil, errors.Join(lookupErr, fmt.Errorf("list interfaces: %w", listErr))
	}
	for _, ifi := range interfaces {
		if ifi.Name == name {
			return nil, lookupErr
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrInterfaceNotFound, name)
}

func send(msgType uint16, flags uint16, payload []byte) error {
	fd, err := openRouteSocket()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	seq, err := sendRouteRequest(fd, msgType, flags, payload)
	if err != nil {
		return err
	}
	return receiveACK(fd, seq)
}

func openRouteSocket() (int, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return -1, fmt.Errorf("open netlink socket: %w", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("bind netlink socket: %w", err)
	}
	return fd, nil
}

func sendRouteRequest(fd int, msgType uint16, flags uint16, payload []byte) (uint32, error) {
	seq := uint32(time.Now().UnixNano())
	req := make([]byte, unix.SizeofNlMsghdr+len(payload))
	binary.NativeEndian.PutUint32(req[0:4], uint32(len(req)))
	binary.NativeEndian.PutUint16(req[4:6], msgType)
	binary.NativeEndian.PutUint16(req[6:8], flags)
	binary.NativeEndian.PutUint32(req[8:12], seq)
	copy(req[unix.SizeofNlMsghdr:], payload)

	if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return 0, fmt.Errorf("send netlink request: %w", err)
	}
	return seq, nil
}

func routeDump(family int) ([]syscall.NetlinkMessage, error) {
	data, err := syscall.NetlinkRIB(int(unix.RTM_GETROUTE), family)
	if err != nil {
		return nil, fmt.Errorf("read netlink route dump: %w", err)
	}
	messages, err := syscall.ParseNetlinkMessage(data)
	if err != nil {
		return nil, fmt.Errorf("parse netlink route dump: %w", err)
	}
	return messages, nil
}

func receiveACK(fd int, seq uint32) error {
	buf := make([]byte, 8192)
	for {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			return fmt.Errorf("receive netlink ack: %w", err)
		}
		messages, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return fmt.Errorf("parse netlink ack: %w", err)
		}
		for _, msg := range messages {
			if msg.Header.Seq != seq {
				continue
			}
			switch msg.Header.Type {
			case unix.NLMSG_ERROR:
				return netlinkResponseError(msg.Data)
			case unix.NLMSG_DONE:
				return nil
			}
		}
	}
}

func netlinkResponseError(data []byte) error {
	if len(data) < 4 {
		return errors.New("netlink error response is truncated")
	}
	code := int32(binary.NativeEndian.Uint32(data[:4]))
	if code == 0 {
		return nil
	}
	return unix.Errno(-code)
}

func parseAttrs(data []byte) map[uint16][]byte {
	attrs := make(map[uint16][]byte)
	for len(data) >= unix.SizeofRtAttr {
		length := int(binary.NativeEndian.Uint16(data[:2]))
		if length < unix.SizeofRtAttr || length > len(data) {
			break
		}
		aligned := rtaAlign(length)
		if aligned > len(data) {
			break
		}
		attrType := binary.NativeEndian.Uint16(data[2:4])
		attrs[attrType] = data[unix.SizeofRtAttr:length]
		data = data[aligned:]
	}
	return attrs
}

func attrUint32(value []byte) uint32 {
	if len(value) < 4 {
		return 0
	}
	return binary.NativeEndian.Uint32(value[:4])
}

func attrUint8(value []byte) int {
	if len(value) == 0 {
		return 0
	}
	return int(value[0])
}

func attrAddr(family int, value []byte) netip.Addr {
	switch family {
	case FamilyIPv4:
		if len(value) < 4 {
			return netip.Addr{}
		}
		var raw [4]byte
		copy(raw[:], value[:4])
		return netip.AddrFrom4(raw)
	case FamilyIPv6:
		if len(value) < 16 {
			return netip.Addr{}
		}
		var raw [16]byte
		copy(raw[:], value[:16])
		return netip.AddrFrom16(raw)
	default:
		return netip.Addr{}
	}
}

func attrViaAddr(value []byte) netip.Addr {
	if len(value) < 2 {
		return netip.Addr{}
	}
	family := int(binary.NativeEndian.Uint16(value[:2]))
	return attrAddr(family, value[2:])
}

func appendAttr(msg []byte, attrType uint16, value []byte) []byte {
	length := unix.SizeofRtAttr + len(value)
	padded := rtaAlign(length)
	start := len(msg)
	msg = append(msg, make([]byte, padded)...)
	binary.NativeEndian.PutUint16(msg[start:start+2], uint16(length))
	binary.NativeEndian.PutUint16(msg[start+2:start+4], attrType)
	copy(msg[start+unix.SizeofRtAttr:start+length], value)
	return msg
}

func rtaAlign(length int) int {
	return (length + unix.RTA_ALIGNTO - 1) & ^(unix.RTA_ALIGNTO - 1)
}

func ipFamilyBytes(addr netip.Addr) (int, []byte, error) {
	if addr.Is4() {
		raw := addr.As4()
		return FamilyIPv4, raw[:], nil
	}
	if addr.Is6() {
		raw := addr.As16()
		return FamilyIPv6, raw[:], nil
	}
	return 0, nil, errors.New("ip address is invalid")
}
