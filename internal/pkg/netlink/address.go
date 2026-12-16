package netlink

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"golang.org/x/sys/unix"
)

func AddAddress(interfaceName string, prefix netip.Prefix) error {
	return changeAddress(unix.RTM_NEWADDR, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, interfaceName, prefix)
}

func AddPointToPointAddress(interfaceName string, local, peer netip.Addr) error {
	return changePointToPointAddress(unix.RTM_NEWADDR, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, interfaceName, local, peer)
}

func FlushAddresses(interfaceName string) error {
	return flushAddresses(interfaceName, func(netip.Addr) bool { return true })
}

// FlushGlobalAddresses removes stale PDN addresses while preserving the
// link-local address needed by IPv6 gateways on point-to-point links.
func FlushGlobalAddresses(interfaceName string) error {
	return flushAddresses(interfaceName, func(addr netip.Addr) bool {
		return !addr.IsLinkLocalUnicast()
	})
}

func flushAddresses(interfaceName string, shouldDelete func(netip.Addr) bool) error {
	ifi, err := net.InterfaceByName(interfaceName)
	if err != nil {
		return fmt.Errorf("find interface: %w", err)
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return fmt.Errorf("list addresses: %w", err)
	}

	var result error
	for _, addr := range addrs {
		prefix, err := prefixFromAddr(addr)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if !shouldDelete(prefix.Addr()) {
			continue
		}
		result = errors.Join(result, DeleteAddress(interfaceName, prefix))
	}
	return result
}

func DeleteAddress(interfaceName string, prefix netip.Prefix) error {
	err := changeAddress(unix.RTM_DELADDR, 0, interfaceName, prefix)
	if errors.Is(err, unix.EADDRNOTAVAIL) {
		return nil
	}
	return ignoreMissingOnDelete(err)
}

func DeletePointToPointAddress(interfaceName string, local, peer netip.Addr) error {
	err := changePointToPointAddress(unix.RTM_DELADDR, 0, interfaceName, local, peer)
	if errors.Is(err, unix.EADDRNOTAVAIL) {
		return nil
	}
	return ignoreMissingOnDelete(err)
}

func prefixFromAddr(addr net.Addr) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(addr.String())
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("parse address %q: %w", addr.String(), err)
	}
	return prefix, nil
}

func changeAddress(msgType uint16, flags uint16, interfaceName string, prefix netip.Prefix) error {
	if !prefix.IsValid() {
		return errors.New("address prefix is invalid")
	}
	ifi, err := lookupInterface(interfaceName)
	if err != nil {
		return fmt.Errorf("find interface: %w", err)
	}
	addr := prefix.Addr()
	family, raw, err := ipFamilyBytes(addr)
	if err != nil {
		return err
	}

	msg := make([]byte, unix.SizeofIfAddrmsg)
	msg[0] = byte(family)
	msg[1] = byte(prefix.Bits())
	if family == FamilyIPv6 {
		// Cellular point-to-point links already receive a unique address from
		// the network. Waiting for multicast DAD races immediate route setup on
		// freshly-created QMAP interfaces and may make RTM_NEWROUTE return EINVAL.
		msg[2] = unix.IFA_F_NODAD
	}
	binary.NativeEndian.PutUint32(msg[4:8], uint32(ifi.Index))
	msg = appendAttr(msg, unix.IFA_LOCAL, raw)
	msg = appendAttr(msg, unix.IFA_ADDRESS, raw)

	return send(msgType, unix.NLM_F_REQUEST|unix.NLM_F_ACK|flags, msg)
}

func changePointToPointAddress(msgType uint16, flags uint16, interfaceName string, local, peer netip.Addr) error {
	ifi, err := lookupInterface(interfaceName)
	if err != nil {
		return fmt.Errorf("find interface: %w", err)
	}
	msg, err := pointToPointAddressMessage(ifi.Index, local, peer)
	if err != nil {
		return err
	}
	return send(msgType, unix.NLM_F_REQUEST|unix.NLM_F_ACK|flags, msg)
}

func pointToPointAddressMessage(interfaceIndex int, local, peer netip.Addr) ([]byte, error) {
	if !local.IsValid() || !peer.IsValid() {
		return nil, errors.New("point-to-point address is invalid")
	}
	local = local.Unmap()
	peer = peer.Unmap()
	localFamily, localRaw, err := ipFamilyBytes(local)
	if err != nil {
		return nil, err
	}
	peerFamily, peerRaw, err := ipFamilyBytes(peer)
	if err != nil {
		return nil, err
	}
	if localFamily != peerFamily {
		return nil, errors.New("point-to-point peer family does not match local address")
	}

	msg := make([]byte, unix.SizeofIfAddrmsg)
	msg[0] = byte(localFamily)
	msg[1] = byte(local.BitLen())
	if localFamily == FamilyIPv6 {
		msg[2] = unix.IFA_F_NODAD
	}
	binary.NativeEndian.PutUint32(msg[4:8], uint32(interfaceIndex))
	msg = appendAttr(msg, unix.IFA_LOCAL, localRaw)
	msg = appendAttr(msg, unix.IFA_ADDRESS, peerRaw)
	return msg, nil
}
