package internet

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/netlink"
)

// qualcomm410InterfaceState records the host setting changed while the
// bearer uses the Qualcomm 410 point-to-point data path.
type qualcomm410InterfaceState struct {
	originalIPv6 netlink.IPv6Autoconfiguration
	restoreIPv6  bool
}

type qualcomm410NetworkOps struct {
	readIPv6Autoconfiguration    func(string) (netlink.IPv6Autoconfiguration, error)
	setIPv6Autoconfiguration     func(string, netlink.IPv6Autoconfiguration) error
	disableIPv6Autoconfiguration func(string) error
	flushDefaultRoutes           func(string) error
	flushGlobalAddresses         func(string) error
	setUp                        func(string) error
	setMTU                       func(string, uint32) error
	defaultRoutes                func() ([]netlink.DefaultRoute, error)
	addPointToPointAddress       func(string, netip.Addr, netip.Addr) error
	deletePointToPointAddress    func(string, netip.Addr, netip.Addr) error
	addDefaultRoute              func(netlink.DefaultRoute) error
	deleteDefaultRoute           func(netlink.DefaultRoute) error
}

func (o qualcomm410NetworkOps) routeOps() defaultRouteOps {
	return defaultRouteOps{
		defaultRoutes:      o.defaultRoutes,
		addDefaultRoute:    o.addDefaultRoute,
		deleteDefaultRoute: o.deleteDefaultRoute,
	}
}

func systemQualcomm410NetworkOperations() qualcomm410NetworkOps {
	return qualcomm410NetworkOps{
		readIPv6Autoconfiguration:    netlink.ReadIPv6Autoconfiguration,
		setIPv6Autoconfiguration:     netlink.SetIPv6Autoconfiguration,
		disableIPv6Autoconfiguration: netlink.DisableIPv6Autoconfiguration,
		flushDefaultRoutes:           netlink.FlushDefaultRoutes,
		flushGlobalAddresses:         netlink.FlushGlobalAddresses,
		setUp:                        netlink.SetUp,
		setMTU:                       netlink.SetMTU,
		defaultRoutes:                netlink.DefaultRoutes,
		addPointToPointAddress:       netlink.AddPointToPointAddress,
		deletePointToPointAddress:    netlink.DeletePointToPointAddress,
		addDefaultRoute:              netlink.AddDefaultRoute,
		deleteDefaultRoute:           netlink.DeleteDefaultRoute,
	}
}

func (c *Connector) configureConnectedBearer(ctx context.Context, modemID string, bearer *mmodem.Bearer, prefs Preferences) (trackedConnection, error) {
	if c.sessions.qualcomm410SelectedFor(modemID) {
		return configureQualcomm410Bearer(ctx, c.host.persistence, modemID, bearer, prefs)
	}
	return configureBearer(ctx, c.host.persistence, modemID, bearer, prefs, c.host.routeOperationSet())
}

func configureQualcomm410Bearer(ctx context.Context, state connectionStateStore, modemID string, bearer *mmodem.Bearer, prefs Preferences) (trackedConnection, error) {
	var tracked trackedConnection
	interfaceName, err := bearer.Interface(ctx)
	if err != nil {
		return tracked, fmt.Errorf("read bearer interface: %w", err)
	}
	ip4, err := bearer.IP4Config(ctx)
	if err != nil {
		return tracked, fmt.Errorf("read ipv4 config: %w", err)
	}
	ip6, err := bearer.IP6Config(ctx)
	if err != nil {
		return tracked, fmt.Errorf("read ipv6 config: %w", err)
	}
	return configureQualcomm410BearerWithOps(ctx, state, modemID, interfaceName, ip4, ip6, prefs, systemQualcomm410NetworkOperations())
}

func configureQualcomm410BearerWithOps(ctx context.Context, state connectionStateStore, modemID, interfaceName string, ip4, ip6 mmodem.BearerIPConfig, prefs Preferences, ops qualcomm410NetworkOps) (tracked trackedConnection, err error) {
	interfaceName = strings.TrimSpace(interfaceName)
	if interfaceName != mmodem.Qualcomm410InternetInterface {
		return tracked, fmt.Errorf("unexpected Qualcomm 410 Internet bearer interface %q, want %q", interfaceName, mmodem.Qualcomm410InternetInterface)
	}

	addresses, peers, routes, mtu, err := qualcomm410BearerNetwork(interfaceName, routeMetric(prefs.DefaultRoute), ip4, ip6)
	if err != nil {
		return tracked, err
	}
	tracked = trackedConnection{
		interfaceName: interfaceName,
		prefs:         prefs,
		carrierDNS:    mergeDNS(ip4.DNS, ip6.DNS),
		routeMetric:   routeMetric(prefs.DefaultRoute),
		peers:         make(map[netip.Prefix]netip.Addr, len(peers)),
	}
	if !prefs.DefaultRoute && len(routes) > 0 {
		current, err := ops.defaultRoutes()
		if err != nil {
			return tracked, fmt.Errorf("list default routes: %w", err)
		}
		tracked.routeMetric = secondaryRouteMetricFor(routes, current)
		setRouteMetric(routes, tracked.routeMetric)
	}
	originalIPv6, err := ops.readIPv6Autoconfiguration(interfaceName)
	if err != nil {
		return tracked, fmt.Errorf("read Qualcomm 410 IPv6 autoconfiguration: %w", err)
	}
	tracked.qualcomm410InterfaceState = qualcomm410InterfaceState{
		originalIPv6: originalIPv6,
		restoreIPv6:  true,
	}

	release := false
	defer func() {
		if release {
			return
		}
		rollbackCtx, cancel := qualcomm410CleanupContext(ctx)
		defer cancel()
		rollbackErr := cleanupQualcomm410Applied(rollbackCtx, state, tracked, ops)
		if rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("roll back Qualcomm 410 bearer network: %w", rollbackErr))
		}
	}()

	if err := ops.prepareInterface(interfaceName, mtu); err != nil {
		return tracked, err
	}
	for _, prefix := range addresses {
		peer := peers[prefix]
		if err := ops.addPointToPointAddress(interfaceName, prefix.Addr(), peer); err != nil {
			return tracked, fmt.Errorf("add Qualcomm 410 bearer address %s peer %s: %w", prefix, peer, err)
		}
		tracked.addresses = append(tracked.addresses, prefix)
		tracked.peers[prefix] = peer
	}
	if prefs.DefaultRoute {
		if err := restoreStaleDefaultRouteStatesWithStore(ctx, state, routeStateRestoreTarget{
			modemID: modemID, interfaceNames: []string{interfaceName},
		}, ops.routeOps()); err != nil {
			return tracked, fmt.Errorf("restore previous default route state: %w", err)
		}
		changes, err := takeoverDefaultRoutesWithStore(ctx, state, modemID, interfaceName, routes, ops.routeOps())
		tracked.routeChanges = changes
		if err != nil {
			return tracked, fmt.Errorf("take over default route: %w", err)
		}
	}
	for _, route := range routes {
		if err := ops.addDefaultRoute(route); err != nil {
			return tracked, fmt.Errorf("add Qualcomm 410 default route: %w", err)
		}
		tracked.routes = append(tracked.routes, route)
	}

	release = true
	return tracked, nil
}

func (ops qualcomm410NetworkOps) prepareInterface(interfaceName string, mtu uint32) error {
	if err := ops.disableIPv6Autoconfiguration(interfaceName); err != nil {
		return fmt.Errorf("disable Qualcomm 410 IPv6 autoconfiguration: %w", err)
	}
	if err := errors.Join(ops.flushDefaultRoutes(interfaceName), ops.flushGlobalAddresses(interfaceName)); err != nil {
		return fmt.Errorf("reset Qualcomm 410 bearer network: %w", err)
	}
	if err := ops.setUp(interfaceName); err != nil {
		return fmt.Errorf("set Qualcomm 410 bearer interface up: %w", err)
	}
	if mtu > 0 {
		if err := ops.setMTU(interfaceName, mtu); err != nil {
			return fmt.Errorf("set Qualcomm 410 bearer MTU %d: %w", mtu, err)
		}
	}
	return nil
}

func qualcomm410BearerNetwork(interfaceName string, metric int, ip4, ip6 mmodem.BearerIPConfig) ([]netip.Prefix, map[netip.Prefix]netip.Addr, []netlink.DefaultRoute, uint32, error) {
	var addresses []netip.Prefix
	peers := make(map[netip.Prefix]netip.Addr, 2)
	var routes []netlink.DefaultRoute
	var mtu uint32

	for _, family := range []struct {
		config mmodem.BearerIPConfig
		family int
	}{
		{config: ip4, family: netlink.FamilyIPv4},
		{config: ip6, family: netlink.FamilyIPv6},
	} {
		prefix, peer, ok, err := qualcomm410AddressPair(family.config, family.family)
		if err != nil {
			return nil, nil, nil, 0, err
		}
		if !ok {
			continue
		}
		addresses = append(addresses, prefix)
		peers[prefix] = peer
		route := netlink.DefaultRoute{
			Interface: interfaceName,
			Family:    family.family,
			Source:    prefix.Addr(),
			Metric:    metric,
		}
		if family.family == netlink.FamilyIPv4 {
			route.Gateway = peer
		}
		routes = append(routes, route)
		if family.config.MTU > 0 && (mtu == 0 || family.config.MTU < mtu) {
			mtu = family.config.MTU
		}
	}
	if len(addresses) == 0 {
		return nil, nil, nil, 0, ErrUnsupportedIPMethod
	}
	return addresses, peers, routes, mtu, nil
}

func qualcomm410AddressPair(config mmodem.BearerIPConfig, family int) (netip.Prefix, netip.Addr, bool, error) {
	if !config.ConfiguredAddress() {
		return netip.Prefix{}, netip.Addr{}, false, nil
	}
	local, err := netip.ParseAddr(strings.TrimSpace(config.Address))
	if err != nil {
		return netip.Prefix{}, netip.Addr{}, false, fmt.Errorf("parse Qualcomm 410 bearer address %q: %w", config.Address, err)
	}
	peer, err := netip.ParseAddr(strings.TrimSpace(config.Gateway))
	if err != nil {
		return netip.Prefix{}, netip.Addr{}, false, fmt.Errorf("parse Qualcomm 410 bearer peer %q: %w", config.Gateway, err)
	}
	local = local.Unmap()
	peer = peer.Unmap()
	wantIPv4 := family == netlink.FamilyIPv4
	if local.Is4() != wantIPv4 || peer.Is4() != wantIPv4 || local.IsUnspecified() || peer.IsUnspecified() {
		return netip.Prefix{}, netip.Addr{}, false, fmt.Errorf("invalid Qualcomm 410 bearer address %s and peer %s for IP family", local, peer)
	}
	return netip.PrefixFrom(local, local.BitLen()), peer, true, nil
}

func cleanupQualcomm410Applied(ctx context.Context, state connectionStateStore, tracked trackedConnection, ops qualcomm410NetworkOps) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var result error
	for _, v := range slices.Backward(tracked.routes) {
		result = errors.Join(result, ops.deleteDefaultRoute(v))
	}
	result = errors.Join(result, cleanupDefaultRouteChangesWithStore(ctx, state, tracked.interfaceName, tracked.routeChanges, ops.routeOps()))
	for _, prefix := range slices.Backward(tracked.addresses) {
		result = errors.Join(result, ops.deletePointToPointAddress(tracked.interfaceName, prefix.Addr(), tracked.peers[prefix]))
	}
	if tracked.qualcomm410InterfaceState.restoreIPv6 {
		if err := ops.setIPv6Autoconfiguration(tracked.interfaceName, tracked.qualcomm410InterfaceState.originalIPv6); err != nil {
			result = errors.Join(result, fmt.Errorf("restore Qualcomm 410 IPv6 autoconfiguration: %w", err))
		}
	}
	return result
}
