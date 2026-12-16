package netlink

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"golang.org/x/sys/unix"
)

type DefaultRoute struct {
	Interface string
	Family    int
	// Table is zero for the main routing table.
	Table    uint32
	Protocol int
	Scope    int
	Gateway  netip.Addr
	Source   netip.Addr
	Metric   int
}

func DefaultRoutes() ([]DefaultRoute, error) {
	return defaultRoutesInTable(unix.RT_TABLE_MAIN)
}

// DefaultRoutesInTable returns default routes from one non-reserved policy table.
func DefaultRoutesInTable(table uint32) ([]DefaultRoute, error) {
	if err := validatePolicyRouteTable(table); err != nil {
		return nil, err
	}
	return defaultRoutesInTable(table)
}

func defaultRoutesInTable(table uint32) ([]DefaultRoute, error) {
	var routes []DefaultRoute
	for _, family := range []int{unix.AF_UNSPEC, FamilyIPv4, FamilyIPv6} {
		messages, err := routeDump(family)
		if err != nil {
			return nil, err
		}
		for _, msg := range messages {
			if msg.Header.Type != unix.RTM_NEWROUTE {
				continue
			}
			for _, route := range parseDefaultRoutesInTable(msg.Data, table) {
				if !defaultRouteExists(route, routes) {
					routes = append(routes, route)
				}
			}
		}
	}
	return routes, nil
}

func FlushDefaultRoutes(interfaceName string) error {
	routes, err := DefaultRoutes()
	if err != nil {
		return err
	}
	var result error
	for _, route := range routes {
		if route.Interface == interfaceName {
			result = errors.Join(result, DeleteDefaultRoute(route))
		}
	}
	return result
}

func AddDefaultRoute(route DefaultRoute) error {
	err := changeDefaultRoute(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_EXCL, route)
	if errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("%w: interface %s metric %d", ErrDefaultRouteExists, route.Interface, route.Metric)
	}
	return err
}

func DeleteDefaultRoute(route DefaultRoute) error {
	err := changeDefaultRoute(unix.RTM_DELROUTE, 0, route)
	return ignoreMissingOnDelete(err)
}

// FlushDefaultRoutesInTable removes default routes from one non-reserved policy table.
func FlushDefaultRoutesInTable(table uint32, protocol int) error {
	routes, err := DefaultRoutesInTable(table)
	if err != nil {
		return err
	}
	var result error
	for _, route := range routes {
		if protocol > 0 && route.Protocol != protocol {
			continue
		}
		result = errors.Join(result, DeleteDefaultRoute(route))
	}
	return result
}

func AddHostRoute(interfaceName string, destination netip.Addr) error {
	return changeHostRoute(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, interfaceName, destination)
}

func DeleteHostRoute(interfaceName string, destination netip.Addr) error {
	err := changeHostRoute(unix.RTM_DELROUTE, 0, interfaceName, destination)
	return ignoreMissingOnDelete(err)
}

func changeDefaultRoute(msgType uint16, flags uint16, route DefaultRoute) error {
	ifi, err := lookupInterface(route.Interface)
	if err != nil {
		return fmt.Errorf("find interface: %w", err)
	}
	msg, err := defaultRouteMessage(ifi.Index, route)
	if err != nil {
		return err
	}
	return send(msgType, unix.NLM_F_REQUEST|unix.NLM_F_ACK|flags, msg)
}

func defaultRouteMessage(interfaceIndex int, route DefaultRoute) ([]byte, error) {
	if route.Family != FamilyIPv4 && route.Family != FamilyIPv6 {
		return nil, errors.New("route family is invalid")
	}
	table := defaultRouteTable(route)
	if table == unix.RT_TABLE_UNSPEC {
		return nil, errors.New("route table is invalid")
	}

	msg := make([]byte, unix.SizeofRtMsg)
	msg[0] = byte(route.Family)
	if table <= 255 {
		msg[4] = byte(table)
	} else {
		tableAttr := make([]byte, 4)
		binary.NativeEndian.PutUint32(tableAttr, table)
		msg = appendAttr(msg, unix.RTA_TABLE, tableAttr)
	}
	msg[5] = byte(routeProtocol(route))
	msg[6] = byte(route.Scope)
	msg[7] = unix.RTN_UNICAST

	oif := make([]byte, 4)
	binary.NativeEndian.PutUint32(oif, uint32(interfaceIndex))
	msg = appendAttr(msg, unix.RTA_OIF, oif)
	if route.Metric > 0 {
		priority := make([]byte, 4)
		binary.NativeEndian.PutUint32(priority, uint32(route.Metric))
		msg = appendAttr(msg, unix.RTA_PRIORITY, priority)
	}
	if route.Gateway.IsValid() {
		family, raw, err := ipFamilyBytes(route.Gateway)
		if err != nil {
			return nil, err
		}
		if family != route.Family {
			return nil, errors.New("route gateway family does not match route family")
		}
		msg = appendAttr(msg, unix.RTA_GATEWAY, raw)
	}
	if route.Source.IsValid() {
		family, raw, err := ipFamilyBytes(route.Source)
		if err != nil {
			return nil, err
		}
		if family != route.Family {
			return nil, errors.New("route source family does not match route family")
		}
		msg = appendAttr(msg, unix.RTA_PREFSRC, raw)
	}

	return msg, nil
}

func changeHostRoute(msgType uint16, flags uint16, interfaceName string, destination netip.Addr) error {
	if !destination.IsValid() {
		return errors.New("host route destination is invalid")
	}
	ifi, err := lookupInterface(interfaceName)
	if err != nil {
		return fmt.Errorf("find interface: %w", err)
	}
	msg, err := hostRouteMessage(ifi.Index, destination)
	if err != nil {
		return err
	}
	return send(msgType, unix.NLM_F_REQUEST|unix.NLM_F_ACK|flags, msg)
}

func hostRouteMessage(interfaceIndex int, destination netip.Addr) ([]byte, error) {
	family, raw, err := ipFamilyBytes(destination)
	if err != nil {
		return nil, err
	}
	bits := 128
	if destination.Is4() {
		bits = 32
	}
	msg := make([]byte, unix.SizeofRtMsg)
	msg[0] = byte(family)
	msg[1] = byte(bits)
	msg[4] = unix.RT_TABLE_MAIN
	msg[5] = unix.RTPROT_STATIC
	msg[6] = unix.RT_SCOPE_LINK
	msg[7] = unix.RTN_UNICAST
	oif := make([]byte, 4)
	binary.NativeEndian.PutUint32(oif, uint32(interfaceIndex))
	msg = appendAttr(msg, unix.RTA_DST, raw)
	msg = appendAttr(msg, unix.RTA_OIF, oif)
	return msg, nil
}

func routeProtocol(route DefaultRoute) int {
	if route.Protocol != 0 {
		return route.Protocol
	}
	return unix.RTPROT_STATIC
}

func defaultRouteTable(route DefaultRoute) uint32 {
	if route.Table != 0 {
		return route.Table
	}
	return unix.RT_TABLE_MAIN
}

func validatePolicyRouteTable(table uint32) error {
	switch table {
	case unix.RT_TABLE_UNSPEC, unix.RT_TABLE_DEFAULT, unix.RT_TABLE_MAIN, unix.RT_TABLE_LOCAL:
		return fmt.Errorf("routing table %d is reserved", table)
	default:
		return nil
	}
}

func defaultRouteExists(route DefaultRoute, routes []DefaultRoute) bool {
	for _, existing := range routes {
		if sameDefaultRoute(route, existing) {
			return true
		}
	}
	return false
}

func sameDefaultRoute(a, b DefaultRoute) bool {
	return a.Interface == b.Interface &&
		a.Family == b.Family &&
		defaultRouteTable(a) == defaultRouteTable(b) &&
		routeProtocol(a) == routeProtocol(b) &&
		a.Scope == b.Scope &&
		a.Gateway == b.Gateway &&
		a.Source == b.Source &&
		a.Metric == b.Metric
}
