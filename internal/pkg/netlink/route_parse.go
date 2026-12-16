package netlink

import (
	"encoding/binary"
	"net"
	"net/netip"

	"golang.org/x/sys/unix"
)

func parseDefaultRoutes(data []byte) []DefaultRoute {
	return parseDefaultRoutesInTable(data, unix.RT_TABLE_MAIN)
}

func parseDefaultRoutesInTable(data []byte, wantTable uint32) []DefaultRoute {
	if len(data) < unix.SizeofRtMsg {
		return nil
	}
	family := int(data[0])
	if family != FamilyIPv4 && family != FamilyIPv6 {
		return nil
	}
	dstLen := data[1]
	routeType := data[7]
	if dstLen != 0 || routeType != unix.RTN_UNICAST {
		return nil
	}
	attrs := parseAttrs(data[unix.SizeofRtMsg:])
	table := attrUint32(attrs[unix.RTA_TABLE])
	if table == 0 {
		table = uint32(data[4])
	}
	if table != wantTable {
		return nil
	}

	index := int(attrUint32(attrs[unix.RTA_OIF]))
	gateway := attrRouteGateway(family, attrs)
	source := attrAddr(family, attrs[unix.RTA_PREFSRC])
	metric := int(attrUint32(attrs[unix.RTA_PRIORITY]))
	route := DefaultRoute{
		Family:   family,
		Protocol: int(data[5]),
		Scope:    int(data[6]),
		Gateway:  gateway,
		Source:   source,
		Metric:   metric,
	}
	if table != unix.RT_TABLE_MAIN {
		route.Table = table
	}
	if index != 0 {
		ifi, err := net.InterfaceByIndex(index)
		if err != nil {
			return nil
		}
		route.Interface = ifi.Name
	}
	if multipath := attrs[unix.RTA_MULTIPATH]; len(multipath) > 0 {
		return parseMultipathDefaultRoutes(route, multipath)
	}
	if route.Interface == "" {
		return nil
	}
	return []DefaultRoute{route}
}

func parseMultipathDefaultRoutes(route DefaultRoute, data []byte) []DefaultRoute {
	var routes []DefaultRoute
	for len(data) >= unix.SizeofRtNexthop {
		length := int(binary.NativeEndian.Uint16(data[:2]))
		if length < unix.SizeofRtNexthop || length > len(data) {
			break
		}
		aligned := rtaAlign(length)
		if aligned > len(data) {
			break
		}
		nexthop := route
		index := int(int32(binary.NativeEndian.Uint32(data[4:8])))
		if index != 0 {
			ifi, err := net.InterfaceByIndex(index)
			if err != nil {
				data = data[aligned:]
				continue
			}
			nexthop.Interface = ifi.Name
		}
		attrs := parseAttrs(data[unix.SizeofRtNexthop:length])
		if gateway := attrRouteGateway(route.Family, attrs); gateway.IsValid() {
			nexthop.Gateway = gateway
		}
		if nexthop.Interface != "" {
			routes = append(routes, nexthop)
		}
		data = data[aligned:]
	}
	return routes
}

func attrRouteGateway(family int, attrs map[uint16][]byte) netip.Addr {
	if gateway := attrAddr(family, attrs[unix.RTA_GATEWAY]); gateway.IsValid() {
		return gateway
	}
	return attrViaAddr(attrs[unix.RTA_VIA])
}
