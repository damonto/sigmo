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
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

const (
	internetQMAPMuxID = 1
)

type qmapConnection struct {
	modem      *mmodem.Modem
	generation uint64
	primary    qmapPDN
	dual       *dualConnection
}

func (c *qmapConnection) usesInterface(name string) bool {
	return name != "" && (c.primary.tracked.interfaceName == name ||
		c.dual != nil && c.dual.secondary.tracked.interfaceName == name)
}

// A PDN owns the WDS sessions for one mux. Preference updates copy the
// host configuration, but share the running monitor and the same sessions.
type qmapPDN struct {
	sessions []*modemlink.QMAPSession
	link     qmapLinkConfig
	tracked  trackedConnection
	monitor  *pdnMonitor
}

type qmapSessionResult struct {
	preference wds.IPFamilyPreference
	session    *modemlink.QMAPSession
	err        error
}

type qmapOps struct {
	parent           func(*mmodem.Modem) (string, error)
	muxName          func(*mmodem.Modem, uint8) (string, error)
	readParent       func(context.Context, *mmodem.Modem, string) (modemlink.QMAPParentState, error)
	restoreParent    func(context.Context, *mmodem.Modem, modemlink.QMAPParentState) error
	restoreFormat    func(context.Context, *mmodem.Modem) error
	resetModem       func(context.Context, *mmodem.Modem) error
	openSessions     func(context.Context, *mmodem.Modem, []modemlink.QMAPConfig) ([]modemlink.QMAPSessionResult, error)
	configureNetwork func(context.Context, connectionStateStore, string, Preferences, qmapLinkConfig, defaultRouteOps) (trackedConnection, error)
	removeMuxes      func(*mmodem.Modem, ...uint8) error
}

func defaultQMAPOps() qmapOps {
	return qmapOps{
		parent:           modemlink.QMAPParent,
		muxName:          modemlink.QMAPMuxName,
		readParent:       modemlink.ReadQMAPParentState,
		restoreParent:    modemlink.RestoreUnusedQMAP,
		restoreFormat:    modemlink.RestoreNonQMAPDataFormat,
		resetModem:       func(ctx context.Context, modem *mmodem.Modem) error { return modem.Reset(ctx) },
		openSessions:     modemlink.OpenQMAPSessions,
		configureNetwork: configureQMAPNetwork,
		removeMuxes:      modemlink.RemoveQMAPMuxes,
	}
}

func (o qmapOps) withDefaults() qmapOps {
	defaults := defaultQMAPOps()
	if o.parent == nil {
		o.parent = defaults.parent
	}
	if o.muxName == nil {
		o.muxName = defaults.muxName
	}
	if o.readParent == nil {
		o.readParent = defaults.readParent
	}
	if o.restoreParent == nil {
		o.restoreParent = defaults.restoreParent
	}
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

func (c *modemSessions) qmapConnection(modem *mmodem.Modem) *qmapConnection {
	if modem == nil {
		return nil
	}
	return c.qmapConnectionFor(modem.EquipmentIdentifier, modem.Generation(), modem.SIMIdentity())
}

func (c *Connector) connectQMAPSessionLocked(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity, prefs Preferences, mode connectionMode) (*Connection, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	setup, err := c.prepareConnection(ctx, modemAccess{modem: modem}, target, prefs, mode)
	if err != nil {
		return nil, err
	}
	preferences, err := qmapIPPreferences(setup.prefs.IPType)
	if err != nil {
		return nil, err
	}
	if err := c.disconnectQMAPLocked(ctx, modem); err != nil {
		return nil, err
	}
	if setup.prefs.DualDialEnabled {
		if err := c.reserveDualMuxes(ctx, modem); err != nil {
			return nil, err
		}
	}
	familyResults, err := c.openMux(ctx, modem, setup.prefs, preferences, internetQMAPMuxID)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("QMAP mux %d: %w", internetQMAPMuxID, err),
			c.releaseInternetMux(ctx, modem, setup.prefs.DualDialEnabled),
		)
	}
	setup.qmap = &qmapConnection{modem: modem, generation: modem.Generation()}
	if setup.prefs.DualDialEnabled {
		setup.qmap.dual = &dualConnection{apn: setup.prefs.SecondaryAPN}
	}
	primary := &setup.qmap.primary
	var familyErr, closeErr error
	for _, result := range familyResults {
		if result.err != nil {
			familyErr = errors.Join(familyErr, fmt.Errorf("%s: %w", result.preference, result.err))
			continue
		}
		if err := primary.addFamily(result); err != nil {
			familyErr = errors.Join(familyErr, fmt.Errorf("%s: %w", result.preference, err))
			// The entire batch is already open. Even if a close fails, account
			// for every remaining session before tearing down the mux.
			if err := result.session.Close(); err != nil {
				closeErr = errors.Join(closeErr, fmt.Errorf("close rejected QMAP session: %w", err))
			}
		}
	}
	if familyErr != nil {
		familyErr = fmt.Errorf("QMAP mux %d: %w", internetQMAPMuxID, familyErr)
	}
	if closeErr != nil || len(primary.sessions) == 0 {
		if familyErr == nil {
			familyErr = errors.New("QMAP Internet has no available data family")
		}
		return nil, errors.Join(familyErr, closeErr, c.releaseQMAP(ctx, setup.qmap, nil))
	}
	if dual := setup.qmap.dual; dual != nil {
		dual.openSecond(ctx, c, setup.qmap, setup.prefs)
	}
	connection, err := c.activateConnection(ctx, setup)
	if err == nil && familyErr != nil {
		slog.Warn("QMAP Internet connected with unavailable IP family", "imei", modem.EquipmentIdentifier, "error", familyErr)
	}
	return connection, err
}

// addFamily takes ownership only if the new session can share the current mux.
func (p *qmapPDN) addFamily(result qmapSessionResult) error {
	if err := validateQMAPSessionFamily(result.preference, result.session.Info); err != nil {
		return err
	}
	sessions := append(p.sessions, result.session)
	config, err := combineQMAPSessions(sessions)
	if err != nil {
		return err
	}
	p.sessions, p.link = sessions, config
	return nil
}

func (p *qmapPDN) configure(ctx context.Context, c *Connector, modemID string, prefs Preferences) error {
	tracked, err := c.qmapOperationSet().configureNetwork(ctx, c.host.persistence, modemID, prefs, p.link, c.host.routeOperationSet())
	if err != nil {
		return err
	}
	p.tracked = tracked
	return nil
}

func (c *Connector) disconnectQMAPLocked(ctx context.Context, modem *mmodem.Modem) error {
	defer c.host.lockRoutes()()
	c.sessions.mu.Lock()
	state := c.sessions.modems[modem.EquipmentIdentifier]
	if state == nil || state.qmap == nil {
		c.sessions.mu.Unlock()
		return nil
	}
	connection := state.qmap
	state.qmap = nil
	c.sessions.mu.Unlock()
	return c.releaseQMAP(ctx, connection, nil)
}

// releaseQMAP tears down a detached connection in reverse acquisition order.
// A replacement bearer may already own the proxy, interface and parent.
func (c *Connector) releaseQMAP(ctx context.Context, connection *qmapConnection, retained *trackedConnection) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
	defer cancel()
	modem := connection.modem
	tracked := connection.primary.tracked
	tracked.diagnostics.retire()
	var keepInterface string
	if retained != nil {
		keepInterface = retained.interfaceName
	}
	var dualErr, proxyErr, muxErr error
	if connection.dual != nil {
		dualErr = connection.dual.release(ctx, c, keepInterface)
	}
	if modem != nil && retained == nil && tracked.prefs.ProxyEnabled {
		proxyErr = c.host.cleanupProxy(ctx, modem.EquipmentIdentifier, tracked.interfaceName)
	}
	primaryErr := connection.primary.close(ctx, c, keepInterface)
	if modem != nil {
		switch {
		case retained != nil && connection.dual != nil:
			muxErr = c.releaseDualMuxes(ctx, modem, retained)
		case keepInterface == "" || tracked.interfaceName != keepInterface:
			muxErr = c.releaseInternetMux(ctx, modem, connection.dual != nil)
		}
	}
	return errors.Join(dualErr, proxyErr, primaryErr, muxErr)
}

func (c *Connector) openMux(ctx context.Context, modem *mmodem.Modem, prefs Preferences, preferences []wds.IPFamilyPreference, mux uint8) ([]qmapSessionResult, error) {
	authentication, err := qmapAuthentication(prefs.APNAuth)
	if err != nil {
		return nil, err
	}
	results := make([]qmapSessionResult, len(preferences))
	configs := make([]modemlink.QMAPConfig, len(preferences))
	for i, preference := range preferences {
		results[i].preference = preference
		configs[i] = modemlink.QMAPConfig{APN: prefs.APN, IPPreference: preference, MuxID: mux,
			Username: prefs.APNUsername, Password: prefs.APNPassword, Authentication: authentication,
		}
	}
	if prefs.DualDialEnabled && len(configs) > 0 {
		configs[0].OnMuxCreated = func(name string) error {
			return c.recordDualMux(ctx, modem, mux, name)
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

// close joins the WDS readers before releasing the network and sessions.
// Only the primary PDN participates in default route and DNS ownership.
func (p *qmapPDN) close(ctx context.Context, c *Connector, keepInterface string) error {
	p.monitor.stop()
	var result error
	if name := strings.TrimSpace(p.tracked.interfaceName); name != "" && name != keepInterface {
		result = cleanupAppliedWithRouteOps(ctx, c.host.persistence, p.tracked, c.host.routeOperationSet())
		if result == nil && !p.link.secondary {
			result = c.syncCleanedUpDefaultRouteState(ctx, p.tracked)
		}
	}
	for _, session := range slices.Backward(p.sessions) {
		result = errors.Join(result, session.Close())
	}
	*p = qmapPDN{}
	return result
}

func (c *qmapConnection) response() *Connection {
	tracked := c.primary.tracked
	prefs := tracked.prefs
	ipType := qmapActualIPType(tracked)
	if ipType == "" {
		ipType = prefs.IPType
	}
	response := &Connection{
		DualDialEnabled:   prefs.DualDialEnabled,
		SecondaryAPN:      prefs.SecondaryAPN,
		SecondaryProfile:  prefs.SecondaryProfile.clone(),
		DualDialSupported: c.dual != nil,
		requestedIPType:   prefs.IPType,
		APNUsername:       prefs.APNUsername,
		APNPassword:       prefs.APNPassword,
		APNAuth:           prefs.APNAuth,
		Status:            StatusConnected, APN: prefs.APN, IPType: ipType,
		SessionID:    tracked.sessionID(),
		DefaultRoute: prefs.DefaultRoute, ProxyEnabled: prefs.ProxyEnabled,
		AlwaysOn: prefs.AlwaysOn, DNS: tracked.connectionDNS(), CustomDNS: slices.Clone(prefs.CustomDNS),
		InterfaceName: tracked.interfaceName, RouteMetric: tracked.routeMetric,
	}
	for _, prefix := range tracked.addresses {
		if prefix.Addr().Is4() {
			response.IPv4Addresses = append(response.IPv4Addresses, prefix.String())
		} else {
			response.IPv6Addresses = append(response.IPv6Addresses, prefix.String())
		}
	}
	if c.dual != nil {
		response.dialRevision = c.dual.revision
	}
	return response
}

func validateQMAPSessionFamily(preference wds.IPFamilyPreference, info qcom.PDNInfo) error {
	hasIPv4 := len(info.LocalIPv4) > 0
	hasIPv6 := len(info.LocalIPv6) > 0
	switch preference {
	case wds.IPFamilyPrefIPv4:
		if !hasIPv4 || hasIPv6 {
			return fmt.Errorf("IPv4 session returned IPv4=%t IPv6=%t", hasIPv4, hasIPv6)
		}
	case wds.IPFamilyPrefIPv6:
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
	secondary     bool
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
	if !config.secondary && !prefs.DefaultRoute && len(routes) > 0 {
		current, err := routeOps.defaultRoutes()
		if err != nil {
			return tracked, fmt.Errorf("list default routes: %w", err)
		}
		tracked.routeMetric = fallbackDialMetric(prefs.DualDialEnabled, routes, current)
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
		// Secondary PDNs must not add a competing connected prefix to main.
		if config.secondary {
			prefix = netip.PrefixFrom(prefix.Addr(), prefix.Addr().BitLen())
		}
		if err := netlink.AddAddress(tracked.interfaceName, prefix); err != nil {
			return tracked, err
		}
		tracked.addresses = append(tracked.addresses, prefix)
	}
	if config.secondary {
		release = true
		return tracked, nil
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

func qmapIPPreferences(ipType string) ([]wds.IPFamilyPreference, error) {
	switch strings.ToLower(strings.TrimSpace(ipType)) {
	case "", "ipv4v6":
		return []wds.IPFamilyPreference{wds.IPFamilyPrefIPv4, wds.IPFamilyPrefIPv6}, nil
	case "ipv4":
		return []wds.IPFamilyPreference{wds.IPFamilyPrefIPv4}, nil
	case "ipv6":
		return []wds.IPFamilyPreference{wds.IPFamilyPrefIPv6}, nil
	default:
		return nil, fmt.Errorf("%w: %s", mmodem.ErrUnsupportedBearerIPType, ipType)
	}
}

func qmapAuthentication(auth string) (uint8, error) {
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
	var authentication uint8
	if allowed&bearerAuthPAP != 0 {
		authentication |= wds.MaskAuthPrefPAP
	}
	// Preserve the normal QMI bearer mapping, including its MSCHAP alias.
	if allowed&(bearerAuthCHAP|bearerAuthMSCHAPv2) != 0 {
		authentication |= wds.MaskAuthPrefChap
	}
	return authentication, nil
}
