package netlink

import (
	"encoding/binary"
	"errors"
	"net/netip"

	"golang.org/x/sys/unix"
)

// NextHop describes one gateway in a multipath route. Weight is one-based.
type NextHop struct {
	Index   int32
	Gateway netip.Addr
	Weight  int
}

// MultipathRoute keeps the entire policy default together for exact deletion.
type MultipathRoute struct {
	Family   int
	Table    uint32
	Protocol int
	Metric   int
	NextHops []NextHop
}

// MultipathRoutes lists multipath defaults without flattening their gateways.
func MultipathRoutes(family int, table uint32) ([]MultipathRoute, error) {
	if err := validatePolicyRouteTable(table); err != nil {
		return nil, err
	}
	messages, err := routeDump(family)
	if err != nil {
		return nil, err
	}
	var routes []MultipathRoute
	for _, m := range messages {
		if m.Header.Type != unix.RTM_NEWROUTE {
			continue
		}
		if route, ok := parseMultipathRoute(m.Data); ok && route.Table == table && route.Family == family {
			routes = append(routes, route)
		}
	}
	return routes, nil
}

func parseMultipathRoute(data []byte) (MultipathRoute, bool) {
	entry, ok := parseRouteEntry(data)
	if !ok || !entry.Default {
		return MultipathRoute{}, false
	}
	attrs := parseAttrs(data[unix.SizeofRtMsg:])
	r := MultipathRoute{Family: entry.Family, Table: entry.Table, Protocol: entry.Protocol, Metric: int(attrUint32(attrs[unix.RTA_PRIORITY]))}
	hops := attrs[unix.RTA_MULTIPATH]
	for len(hops) > 0 {
		if len(hops) < unix.SizeofRtNexthop {
			return MultipathRoute{}, false
		}
		n := int(binary.NativeEndian.Uint16(hops))
		if n < unix.SizeofRtNexthop || rtaAlign(n) > len(hops) {
			return MultipathRoute{}, false
		}
		hop := NextHop{Index: int32(binary.NativeEndian.Uint32(hops[4:])), Weight: int(hops[3]) + 1,
			Gateway: attrRouteGateway(entry.Family, parseAttrs(hops[unix.SizeofRtNexthop:n]))}
		if hop.Index <= 0 || !hop.Gateway.IsValid() {
			return MultipathRoute{}, false
		}
		r.NextHops = append(r.NextHops, hop)
		hops = hops[rtaAlign(n):]
	}
	return r, len(r.NextHops) > 0
}

// AddMultipathRoute installs one group exclusively in a non-reserved table.
func AddMultipathRoute(r MultipathRoute) error {
	return changeMultipathRoute(r, unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_EXCL)
}

// DeleteMultipathRoute removes the specified group, tolerating missing routes.
func DeleteMultipathRoute(r MultipathRoute) error {
	return ignoreMissingOnDelete(changeMultipathRoute(r, unix.RTM_DELROUTE, 0))
}

func changeMultipathRoute(r MultipathRoute, kind uint16, flags uint16) error {
	msg, err := multipathMessage(r)
	if err != nil {
		return err
	}
	return send(kind, flags|unix.NLM_F_REQUEST|unix.NLM_F_ACK, msg)
}

func multipathMessage(r MultipathRoute) ([]byte, error) {
	if err := validatePolicyRouteTable(r.Table); err != nil {
		return nil, err
	}
	if len(r.NextHops) < 2 || r.Protocol <= 0 || r.Protocol > 255 || r.Metric <= 0 {
		return nil, errors.New("invalid multipath default")
	}
	msg := make([]byte, unix.SizeofRtMsg)
	msg[0] = byte(r.Family)
	msg[5] = byte(r.Protocol)
	msg[7] = unix.RTN_UNICAST
	msg = appendAttr(msg, unix.RTA_TABLE, binary.NativeEndian.AppendUint32(nil, r.Table))
	msg = appendAttr(msg, unix.RTA_PRIORITY, binary.NativeEndian.AppendUint32(nil, uint32(r.Metric)))
	var hops []byte
	for _, hop := range r.NextHops {
		family, raw, err := ipFamilyBytes(hop.Gateway)
		if err != nil || family != r.Family || hop.Gateway.IsUnspecified() || hop.Index <= 0 || hop.Weight < 1 || hop.Weight > 256 {
			return nil, errors.New("invalid multipath next hop")
		}
		h := make([]byte, unix.SizeofRtNexthop)
		// PDNs are point-to-point. Gateways may be outside the modem prefix.
		h[2] = unix.RTNH_F_ONLINK
		h[3] = byte(hop.Weight - 1)
		binary.NativeEndian.PutUint32(h[4:], uint32(hop.Index))
		h = appendAttr(h, unix.RTA_GATEWAY, raw)
		binary.NativeEndian.PutUint16(h, uint16(len(h)))
		hops = append(hops, h...)
	}
	return appendAttr(msg, unix.RTA_MULTIPATH, hops), nil
}
