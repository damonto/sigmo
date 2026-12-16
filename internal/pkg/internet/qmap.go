package internet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/wwan-go/qcom"
)

const (
	internetQMAPMuxID = 1
)

type qmapConnection struct {
	modem      *mmodem.Modem
	generation uint64
	sessions   []*modemlink.QMAPSession
	tracked    trackedConnection
}

type qmapSessionResult struct {
	preference qcom.WDSIPPreference
	session    *modemlink.QMAPSession
	err        error
}

type qmapOps struct {
	restoreFormat    func(context.Context, *mmodem.Modem) error
	resetModem       func(context.Context, *mmodem.Modem) error
	openSessions     func(context.Context, *mmodem.Modem, []modemlink.QMAPConfig) ([]modemlink.QMAPSessionResult, error)
	configureNetwork func(context.Context, connectionStateStore, string, Preferences, qmapLinkConfig, defaultRouteOps) (trackedConnection, error)
	removeMuxes      func(*mmodem.Modem, ...uint8) error
}

func defaultQMAPOps() qmapOps {
	return qmapOps{
		restoreFormat:    modemlink.RestoreNonQMAPDataFormat,
		resetModem:       func(ctx context.Context, modem *mmodem.Modem) error { return modem.Reset(ctx) },
		openSessions:     modemlink.OpenQMAPSessions,
		configureNetwork: configureQMAPNetwork,
		removeMuxes:      modemlink.RemoveQMAPMuxes,
	}
}

func (o qmapOps) withDefaults() qmapOps {
	defaults := defaultQMAPOps()
	if o.restoreFormat == nil {
		o.restoreFormat = defaults.restoreFormat
	}
	if o.resetModem == nil {
		o.resetModem = defaults.resetModem
	}
	if o.openSessions == nil {
		o.openSessions = defaults.openSessions
	}
	if o.configureNetwork == nil {
		o.configureNetwork = defaults.configureNetwork
	}
	if o.removeMuxes == nil {
		o.removeMuxes = defaults.removeMuxes
	}
	return o
}

func (c *Connector) qmapOperationSet() qmapOps {
	if c == nil {
		return defaultQMAPOps()
	}
	return c.qmap.withDefaults()
}

func (c *Connector) removeQMAPMuxes(modem *mmodem.Modem, muxIDs ...uint8) error {
	return c.qmapOperationSet().removeMuxes(modem, muxIDs...)
}

func (c *Connector) qmapConnection(modem *mmodem.Modem) *qmapConnection {
	if modem == nil {
		return nil
	}
	return c.qmapConnectionFor(modem.EquipmentIdentifier, modem.Generation(), modem.SIMIdentity().ICCID)
}

func (c *Connector) connectQMAPSessionLocked(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity, prefs Preferences, mode connectionMode) (*Connection, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	setup, err := c.prepareConnection(ctx, modemAccess{modem: modem}, target, prefs, mode)
	if err != nil {
		return nil, err
	}
	if err := c.disconnectQMAPLocked(ctx, modem); err != nil {
		return nil, err
	}
	preferences, err := qmapIPPreferences(setup.prefs.IPType)
	if err != nil {
		return nil, err
	}
	familyResults, err := c.openQMAPFamilySessions(ctx, modem, setup.prefs, preferences)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("open QMAP mux %d sessions: %w", internetQMAPMuxID, err),
			c.removeQMAPMuxes(modem, internetQMAPMuxID),
		)
	}
	setup.qmap = &qmapConnection{modem: modem, generation: modem.Generation()}
	var familyErr, closeErr error
	for _, result := range familyResults {
		if result.err != nil {
			familyErr = errors.Join(familyErr, fmt.Errorf("open QMAP mux %d for IP preference %d: %w", internetQMAPMuxID, result.preference, result.err))
			continue
		}
		config, err := setup.qmap.addFamily(result.preference, result.session)
		if err != nil {
			familyErr = errors.Join(familyErr, fmt.Errorf("validate QMAP mux %d for IP preference %d: %w", internetQMAPMuxID, result.preference, err))
			// The entire batch is already open. Even if a close fails, account
			// for every remaining session before tearing down the mux.
			if err := result.session.Close(); err != nil {
				closeErr = errors.Join(closeErr, fmt.Errorf("close rejected QMAP session: %w", err))
			}
			continue
		}
		setup.link = config
	}
	if closeErr != nil || len(setup.qmap.sessions) == 0 {
		if familyErr == nil {
			familyErr = errors.New("QMAP Internet has no available data family")
		}
		return nil, errors.Join(familyErr, closeErr, c.releaseQMAP(ctx, setup.qmap))
	}
	connection, err := c.activateConnection(ctx, setup)
	if err == nil && familyErr != nil {
		slog.Warn("QMAP Internet connected with unavailable IP family", "imei", modem.EquipmentIdentifier, "error", familyErr)
	}
	return connection, err
}

// addFamily takes ownership only if the new session can share the current mux.
func (c *qmapConnection) addFamily(preference qcom.WDSIPPreference, session *modemlink.QMAPSession) (qmapLinkConfig, error) {
	if err := validateQMAPSessionFamily(preference, session.Info); err != nil {
		return qmapLinkConfig{}, err
	}
	sessions := append(c.sessions, session)
	config, err := combineQMAPSessions(sessions)
	if err != nil {
		return qmapLinkConfig{}, err
	}
	c.sessions = sessions
	return config, nil
}

func (c *Connector) disconnectQMAPLocked(ctx context.Context, modem *mmodem.Modem) error {
	defer c.lockRoutes()()
	c.mu.Lock()
	state := c.modems[modem.EquipmentIdentifier]
	if state == nil || state.qmap == nil {
		c.mu.Unlock()
		return nil
	}
	connection := state.qmap
	state.qmap = nil
	c.mu.Unlock()
	return c.releaseQMAP(ctx, connection)
}

// releaseQMAP tears down a detached connection in reverse acquisition order.
// All paths, including partial setup, must release sessions before the mux.
func (c *Connector) releaseQMAP(ctx context.Context, connection *qmapConnection) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
	defer cancel()
	modem := connection.modem
	tracked := connection.tracked
	tracked.diagnostics.retire()
	var proxyErr, networkErr, muxErr error
	if modem != nil && tracked.prefs.ProxyEnabled {
		proxyErr = c.cleanupProxy(ctx, modem.EquipmentIdentifier, tracked.interfaceName)
	}
	if strings.TrimSpace(tracked.interfaceName) != "" {
		networkErr = cleanupAppliedWithRouteOps(ctx, c.persistence, tracked, c.routeOperationSet())
		if networkErr == nil {
			networkErr = c.syncCleanedUpDefaultRouteState(ctx, tracked)
		}
	}
	closeErr := connection.close()
	if modem != nil {
		muxErr = c.removeQMAPMuxes(modem, internetQMAPMuxID)
	}
	return errors.Join(proxyErr, networkErr, closeErr, muxErr)
}

func (c *Connector) openQMAPFamilySessions(
	ctx context.Context,
	modem *mmodem.Modem,
	prefs Preferences,
	preferences []qcom.WDSIPPreference,
) ([]qmapSessionResult, error) {
	authentication, err := qmapAuthentication(prefs.APNAuth)
	if err != nil {
		return nil, err
	}
	results := make([]qmapSessionResult, len(preferences))
	configs := make([]modemlink.QMAPConfig, len(preferences))
	for i, preference := range preferences {
		results[i].preference = preference
		configs[i] = modemlink.QMAPConfig{APN: prefs.APN, IPPreference: preference, MuxID: internetQMAPMuxID,
			Username: prefs.APNUsername, Password: prefs.APNPassword, Authentication: authentication,
		}
	}
	opened, err := c.qmapOperationSet().openSessions(ctx, modem, configs)
	if err != nil {
		return nil, err
	}
	if len(opened) != len(results) {
		var closeErr error
		for _, result := range opened {
			if result.Session != nil {
				closeErr = errors.Join(closeErr, result.Session.Close())
			}
		}
		return nil, errors.Join(
			fmt.Errorf("open QMAP family sessions returned %d results, want %d", len(opened), len(results)),
			closeErr,
		)
	}
	for i, result := range opened {
		switch {
		case result.Session != nil && result.Err != nil:
			results[i].err = errors.Join(
				fmt.Errorf("open QMAP family session %d returned both session and error: %w", i, result.Err),
				result.Session.Close(),
			)
		case result.Session == nil && result.Err == nil:
			results[i].err = fmt.Errorf("open QMAP family session %d returned neither session nor error", i)
		default:
			results[i].session = result.Session
			results[i].err = result.Err
		}
	}
	return results, nil
}

func (c *qmapConnection) close() error {
	var result error
	for i := len(c.sessions) - 1; i >= 0; i-- {
		result = errors.Join(result, c.sessions[i].Close())
	}
	c.sessions = nil
	return result
}

func (c *qmapConnection) response() *Connection {
	prefs := c.tracked.prefs
	ipType := qmapActualIPType(c.tracked)
	if ipType == "" {
		ipType = prefs.IPType
	}
	response := &Connection{
		Status: StatusConnected, APN: prefs.APN, IPType: ipType,
		SessionID:    c.tracked.sessionID(),
		DefaultRoute: prefs.DefaultRoute, ProxyEnabled: prefs.ProxyEnabled,
		AlwaysOn: prefs.AlwaysOn, DNS: c.tracked.connectionDNS(), CustomDNS: slices.Clone(prefs.CustomDNS),
		InterfaceName: c.tracked.interfaceName, RouteMetric: c.tracked.routeMetric,
	}
	for _, prefix := range c.tracked.addresses {
		if prefix.Addr().Is4() {
			response.IPv4Addresses = append(response.IPv4Addresses, prefix.String())
		} else {
			response.IPv6Addresses = append(response.IPv6Addresses, prefix.String())
		}
	}
	return response
}

func validateQMAPSessionFamily(preference qcom.WDSIPPreference, info qcom.PDNInfo) error {
	hasIPv4 := len(info.LocalIPv4) > 0
	hasIPv6 := len(info.LocalIPv6) > 0
	switch preference {
	case qcom.WDSIPPreferenceIPv4:
		if !hasIPv4 || hasIPv6 {
			return fmt.Errorf("IPv4 session returned IPv4=%t IPv6=%t", hasIPv4, hasIPv6)
		}
	case qcom.WDSIPPreferenceIPv6:
		if hasIPv4 || !hasIPv6 {
			return fmt.Errorf("IPv6 session returned IPv4=%t IPv6=%t", hasIPv4, hasIPv6)
		}
	default:
		return fmt.Errorf("unsupported QMAP IP preference %d", preference)
	}
	return nil
}

func qmapActualIPType(tracked trackedConnection) string {
	var ipv4, ipv6 bool
	for _, prefix := range tracked.addresses {
		ipv4 = ipv4 || prefix.Addr().Is4()
		ipv6 = ipv6 || prefix.Addr().Is6()
	}
	switch {
	case ipv4 && ipv6:
		return "ipv4v6"
	case ipv4:
		return "ipv4"
	case ipv6:
		return "ipv6"
	default:
		return ""
	}
}

type qmapLinkConfig struct {
	interfaceName string
	networks      []qmapNetwork
	dns           []string
	mtu           uint32
}

func configureQMAPNetwork(ctx context.Context, state connectionStateStore, modemID string, prefs Preferences, config qmapLinkConfig, routeOps defaultRouteOps) (tracked trackedConnection, err error) {
	routeOps = routeOps.withDefaults()
	tracked = trackedConnection{prefs: prefs, carrierDNS: slices.Clone(config.dns), routeMetric: routeMetric(prefs.DefaultRoute)}
	if strings.TrimSpace(config.interfaceName) == "" {
		return tracked, errors.New("QMAP interface is required")
	}
	if len(config.networks) == 0 {
		return tracked, errors.New("QMAP network configuration is empty")
	}
	tracked.interfaceName = config.interfaceName
	if err := netlink.DisableIPv6Autoconfiguration(tracked.interfaceName); err != nil {
		return tracked, err
	}
	if err := errors.Join(
		netlink.FlushDefaultRoutes(tracked.interfaceName),
		netlink.FlushGlobalAddresses(tracked.interfaceName),
	); err != nil {
		return tracked, err
	}
	if err := netlink.SetUp(tracked.interfaceName); err != nil {
		return tracked, err
	}
	if config.mtu > 0 {
		if err := netlink.SetMTU(tracked.interfaceName, config.mtu); err != nil {
			return tracked, err
		}
	}
	routes := make([]netlink.DefaultRoute, 0, len(config.networks))
	for _, network := range config.networks {
		route := netlink.DefaultRoute{Interface: tracked.interfaceName, Source: network.prefix.Addr(), Gateway: network.gateway, Metric: tracked.routeMetric}
		if network.prefix.Addr().Is4() {
			route.Family = netlink.FamilyIPv4
		} else {
			route.Family = netlink.FamilyIPv6
		}
		routes = append(routes, route)
	}
	if !prefs.DefaultRoute && len(routes) > 0 {
		current, err := routeOps.defaultRoutes()
		if err != nil {
			return tracked, fmt.Errorf("list default routes: %w", err)
		}
		tracked.routeMetric = secondaryRouteMetricFor(routes, current)
		setRouteMetric(routes, tracked.routeMetric)
	}

	release := false
	defer func() {
		if !release {
			err = errors.Join(err, cleanupAppliedWithRouteOps(context.WithoutCancel(ctx), state, tracked, routeOps))
		}
	}()
	for _, network := range config.networks {
		prefix := network.prefix
		if err := netlink.AddAddress(tracked.interfaceName, prefix); err != nil {
			return tracked, err
		}
		tracked.addresses = append(tracked.addresses, prefix)
	}
	if prefs.DefaultRoute {
		if err := restoreStaleDefaultRouteStatesWithStore(ctx, state, routeStateRestoreTarget{
			interfaceNames: []string{tracked.interfaceName},
		}, routeOps); err != nil {
			return tracked, fmt.Errorf("restore previous default route state: %w", err)
		}
		changes, err := takeoverDefaultRoutesWithStore(ctx, state, modemID, tracked.interfaceName, routes, routeOps)
		tracked.routeChanges = changes
		if err != nil {
			return tracked, fmt.Errorf("take over default route: %w", err)
		}
	}
	for _, route := range routes {
		if err := routeOps.addDefaultRoute(route); err != nil {
			return tracked, fmt.Errorf("add default route: %w", err)
		}
		tracked.routes = append(tracked.routes, route)
	}
	release = true
	return tracked, nil
}

type qmapNetwork struct {
	prefix  netip.Prefix
	gateway netip.Addr
}

func qmapNetworks(info qcom.PDNInfo) ([]qmapNetwork, error) {
	var networks []qmapNetwork
	if len(info.LocalIPv4) > 0 {
		raw := info.LocalIPv4.To4()
		if raw == nil {
			return nil, fmt.Errorf("IPv4 local address is invalid: %v", info.LocalIPv4)
		}
		addr, _ := netip.AddrFromSlice(raw)
		if addr.IsUnspecified() {
			return nil, errors.New("IPv4 local address is unspecified")
		}
		mask := info.IPv4SubnetMask.To4()
		if mask == nil {
			return nil, fmt.Errorf("IPv4 subnet mask is missing or invalid: %v", info.IPv4SubnetMask)
		}
		ones, bits := net.IPMask(mask).Size()
		if bits != net.IPv4len*8 {
			return nil, fmt.Errorf("IPv4 subnet mask is not contiguous: %v", info.IPv4SubnetMask)
		}
		if ones == 0 {
			return nil, errors.New("IPv4 subnet mask has zero prefix length")
		}
		rawGateway := info.IPv4Gateway.To4()
		if rawGateway == nil {
			return nil, fmt.Errorf("IPv4 gateway is missing or not IPv4: %v", info.IPv4Gateway)
		}
		gateway, _ := netip.AddrFromSlice(rawGateway)
		if gateway.IsUnspecified() {
			return nil, errors.New("IPv4 gateway is unspecified")
		}
		networks = append(networks, qmapNetwork{netip.PrefixFrom(addr, ones), gateway})
	}
	if len(info.LocalIPv6) > 0 {
		raw := info.LocalIPv6.To16()
		if raw == nil || info.LocalIPv6.To4() != nil {
			return nil, fmt.Errorf("IPv6 local address is invalid: %v", info.LocalIPv6)
		}
		if info.IPv6PrefixLength == 0 || info.IPv6PrefixLength > 128 {
			return nil, fmt.Errorf("IPv6 prefix length %d is outside range 1-128", info.IPv6PrefixLength)
		}
		rawGateway := info.IPv6Gateway.To16()
		if rawGateway == nil || info.IPv6Gateway.To4() != nil {
			return nil, fmt.Errorf("IPv6 gateway is missing or not IPv6: %v", info.IPv6Gateway)
		}
		addr, _ := netip.AddrFromSlice(raw)
		gateway, _ := netip.AddrFromSlice(rawGateway)
		if addr.IsUnspecified() {
			return nil, errors.New("IPv6 local address is unspecified")
		}
		if gateway.IsUnspecified() {
			return nil, errors.New("IPv6 gateway is unspecified")
		}
		networks = append(networks, qmapNetwork{netip.PrefixFrom(addr, int(info.IPv6PrefixLength)), gateway})
	}
	return networks, nil
}

func combineQMAPSessions(sessions []*modemlink.QMAPSession) (qmapLinkConfig, error) {
	var combined qmapLinkConfig
	for _, session := range sessions {
		if session == nil {
			return qmapLinkConfig{}, errors.New("QMAP session is required")
		}
		interfaceName := strings.TrimSpace(session.InterfaceName)
		if interfaceName == "" {
			return qmapLinkConfig{}, errors.New("QMAP session interface is required")
		}
		if combined.interfaceName == "" {
			combined.interfaceName = interfaceName
		} else if interfaceName != combined.interfaceName {
			return qmapLinkConfig{}, fmt.Errorf("QMAP sessions use different interfaces %s and %s", combined.interfaceName, interfaceName)
		}
		networks, err := qmapNetworks(session.Info)
		if err != nil {
			return qmapLinkConfig{}, fmt.Errorf("validate QMAP network on %s: %w", interfaceName, err)
		}
		if len(networks) == 0 {
			return qmapLinkConfig{}, fmt.Errorf("QMAP network configuration on %s is empty", interfaceName)
		}
		for _, network := range networks {
			if !slices.Contains(combined.networks, network) {
				combined.networks = append(combined.networks, network)
			}
		}
		for _, server := range session.Info.DNS {
			addr, ok := netip.AddrFromSlice(server)
			if !ok {
				continue
			}
			addr = addr.Unmap()
			if addr.IsUnspecified() {
				continue
			}
			value := addr.String()
			if !slices.Contains(combined.dns, value) {
				combined.dns = append(combined.dns, value)
			}
		}
		if mtu := session.Info.MTU; mtu > 0 && (combined.mtu == 0 || mtu < combined.mtu) {
			combined.mtu = mtu
		}
	}
	if len(sessions) == 0 {
		return qmapLinkConfig{}, errors.New("QMAP interface is unavailable")
	}
	if len(combined.networks) == 0 {
		return qmapLinkConfig{}, errors.New("QMAP network configuration is empty")
	}
	return combined, nil
}

func qmapIPPreferences(ipType string) ([]qcom.WDSIPPreference, error) {
	switch strings.ToLower(strings.TrimSpace(ipType)) {
	case "", "ipv4v6":
		return []qcom.WDSIPPreference{qcom.WDSIPPreferenceIPv4, qcom.WDSIPPreferenceIPv6}, nil
	case "ipv4":
		return []qcom.WDSIPPreference{qcom.WDSIPPreferenceIPv4}, nil
	case "ipv6":
		return []qcom.WDSIPPreference{qcom.WDSIPPreferenceIPv6}, nil
	default:
		return nil, fmt.Errorf("%w: %s", mmodem.ErrUnsupportedBearerIPType, ipType)
	}
}

func qmapAuthentication(auth string) (qcom.WDSAuthenticationMask, error) {
	allowed, err := mmodem.BearerAllowedAuth(auth)
	if err != nil {
		return 0, err
	}
	// BearerAllowedAuth uses the legacy public bearer bitmask, not QMI bits.
	const (
		bearerAuthPAP      = 2
		bearerAuthCHAP     = 4
		bearerAuthMSCHAPv2 = 16
	)
	var authentication qcom.WDSAuthenticationMask
	if allowed&bearerAuthPAP != 0 {
		authentication |= qcom.WDSAuthenticationPAP
	}
	// Preserve the normal QMI bearer mapping, including its MSCHAP alias.
	if allowed&(bearerAuthCHAP|bearerAuthMSCHAPv2) != 0 {
		authentication |= qcom.WDSAuthenticationCHAP
	}
	return authentication, nil
}
