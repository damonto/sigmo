package internet

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/sigmo/internal/pkg/netlink"
)

const qualcomm410CleanupTimeout = time.Minute

type qualcomm410DataFormatLease interface {
	Close() error
}

// qualcomm410State records the selected DATA5 data path and its lifecycle.
// Sigmo owns the Internet bearer through wwan-go. The lease keeps DATA5 in WDA
// raw-IP, non-QMAP mode before and throughout each bearer attempt.
type qualcomm410State struct {
	generation           uint64
	selected             bool
	lease                qualcomm410DataFormatLease
	reconnectPending     bool
	reconnectProfileID   string
	reconnectPreferences Preferences
	reloadPending        bool
}

func (s *qualcomm410State) scheduleReconnect(profileID string, prefs Preferences) {
	s.reconnectPending = true
	s.reconnectProfileID = profileID
	s.reconnectPreferences = prefs
}

func (s *qualcomm410State) clearReconnect() {
	s.reconnectPending = false
	s.reconnectProfileID = ""
	s.reconnectPreferences = Preferences{}
}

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

type qualcomm410Ops struct {
	openLease         func(context.Context) (qualcomm410DataFormatLease, error)
	validateLayout    func(*mmodem.Modem) error
	currentBearer     func(context.Context, internetModem) (bearerState, error)
	cleanupStaleState func(context.Context, *Connector, string) error
	reconnectBearer   func(context.Context, *Connector, internetModem, Preferences) error
	disconnectBearer  func(context.Context, *Connector, internetModem) error
}

func defaultQualcomm410Ops() qualcomm410Ops {
	return qualcomm410Ops{
		openLease: func(ctx context.Context) (qualcomm410DataFormatLease, error) {
			return modemlink.OpenQualcomm410RawIPLease(ctx)
		},
		validateLayout: mmodem.ValidateQualcomm410ModemLayout,
		currentBearer:  currentBearer,
		cleanupStaleState: func(ctx context.Context, connector *Connector, modemID string) error {
			defer connector.lockRoutes()()
			return connector.cleanupStaleConnectionState(ctx, modemID, mmodem.Qualcomm410InternetInterface)
		},
		reconnectBearer: func(ctx context.Context, connector *Connector, access internetModem, prefs Preferences) error {
			_, err := connector.connect(ctx, access, prefs, connectPersistent)
			return err
		},
		disconnectBearer: func(ctx context.Context, connector *Connector, access internetModem) error {
			return connector.disconnect(ctx, access, false)
		},
	}
}

func (ops qualcomm410Ops) withDefaults() qualcomm410Ops {
	defaults := defaultQualcomm410Ops()
	if ops.openLease == nil {
		ops.openLease = defaults.openLease
	}
	if ops.validateLayout == nil {
		ops.validateLayout = defaults.validateLayout
	}
	if ops.currentBearer == nil {
		ops.currentBearer = defaults.currentBearer
	}
	if ops.cleanupStaleState == nil {
		ops.cleanupStaleState = defaults.cleanupStaleState
	}
	if ops.reconnectBearer == nil {
		ops.reconnectBearer = defaults.reconnectBearer
	}
	if ops.disconnectBearer == nil {
		ops.disconnectBearer = defaults.disconnectBearer
	}
	return ops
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

func (c *Connector) qualcomm410SelectedFor(modemID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.qualcomm410States[modemID].selected
}

func (c *Connector) qualcomm410StateFor(modemID string) qualcomm410State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.qualcomm410States[modemID]
}

func (c *Connector) setQualcomm410State(modemID string, state qualcomm410State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.qualcomm410States == nil {
		c.qualcomm410States = make(map[string]qualcomm410State)
	}
	if !state.selected && state.lease == nil && !state.reconnectPending && !state.reloadPending {
		delete(c.qualcomm410States, modemID)
		return
	}
	c.qualcomm410States[modemID] = state
}

// SelectQualcomm410Mode records how the next Internet bearer must be
// configured without opening DATA5 or changing an existing bearer.
func (c *Connector) SelectQualcomm410Mode(modem *mmodem.Modem) error {
	if modem == nil {
		return ErrModemRequired
	}
	if err := c.qualcomm410OperationSet().validateLayout(modem); err != nil {
		return fmt.Errorf("validate Qualcomm 410 layout: %w", err)
	}
	modemID := modem.EquipmentIdentifier
	defer c.lockModem(modemID)()

	state := c.qualcomm410StateFor(modemID)
	state.generation = modem.Generation()
	state.selected = true
	c.setQualcomm410State(modemID, state)
	return nil
}

// SetQualcomm410Enabled switches the process-owned bearer into or out of the
// Qualcomm 410 DATA5 data-plane mode. Connect acquires the WDA data-format
// lease before creating the WDS bearer.
func (c *Connector) SetQualcomm410Enabled(ctx context.Context, modem *mmodem.Modem, enabled bool) error {
	if modem == nil {
		return ErrModemRequired
	}
	modemID := modem.EquipmentIdentifier
	unlock, lockErr := c.acquireModem(ctx, modemID)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()

	if err := c.bindQualcomm410Generation(modemID, modem.Generation()); err != nil {
		return err
	}
	state := c.qualcomm410StateFor(modemID)
	access := modemAccess{modem: modem}
	if state.reconnectPending && state.reconnectProfileID != access.profileID() {
		state.clearReconnect()
		c.setQualcomm410State(modemID, state)
	}
	if !enabled && !state.selected && state.lease == nil && !state.reconnectPending {
		return nil
	}

	if enabled {
		if err := c.qualcomm410OperationSet().validateLayout(modem); err != nil {
			return fmt.Errorf("validate Qualcomm 410 layout: %w", err)
		}
		if state.selected && state.lease != nil {
			if state.reloadPending {
				return c.resumeQualcomm410AfterReloadLocked(ctx, access)
			}
			if state.reconnectPending {
				if err := c.retryQualcomm410ReconnectLocked(ctx, access, state); err != nil {
					return fmt.Errorf("reconnect Internet bearer for Qualcomm 410: %w", err)
				}
				return nil
			}
			return c.ensureQualcomm410BearerLocked(ctx, access)
		}
		return c.enableQualcomm410Locked(ctx, access, state)
	}
	return c.disableQualcomm410Locked(ctx, access, state)
}

// InvalidateQualcomm410 drops the WDA lease when the registry removes or
// replaces a modem. QMI clients cannot survive that device generation; the
// next enable restores an active bearer or waits for the next connection.
func (c *Connector) InvalidateQualcomm410(modemID string) error {
	modemID = strings.TrimSpace(modemID)
	if modemID == "" {
		return nil
	}
	defer c.lockModem(modemID)()

	state := c.qualcomm410StateFor(modemID)
	if !state.selected && state.lease == nil {
		return nil
	}
	if tracked, ok := c.connection(modemID); ok && !state.reconnectPending {
		state.scheduleReconnect(tracked.profileID, tracked.prefs)
	}
	state.reloadPending = true
	var err error
	if state.lease != nil {
		err = state.lease.Close()
	}
	state.lease = nil
	c.setQualcomm410State(modemID, state)
	if err != nil {
		return fmt.Errorf("release invalidated Qualcomm 410 Internet WDA lease: %w", err)
	}
	return nil
}

func (c *Connector) bindQualcomm410Generation(modemID string, generation uint64) error {
	state := c.qualcomm410StateFor(modemID)
	if generation == 0 || state.generation == generation {
		return nil
	}
	var closeErr error
	if state.generation != 0 && state.lease != nil {
		closeErr = state.lease.Close()
		state.lease = nil
		state.reloadPending = true
	}
	state.generation = generation
	c.setQualcomm410State(modemID, state)
	if closeErr != nil {
		return fmt.Errorf("release stale Qualcomm 410 Internet WDA lease: %w", closeErr)
	}
	return nil
}

func (c *Connector) enableQualcomm410Locked(ctx context.Context, access internetModem, previous qualcomm410State) error {
	state := previous
	var err error
	if state.reloadPending {
		state, err = c.prepareQualcomm410AfterReloadLocked(ctx, access, state)
		if err != nil {
			return err
		}
	}
	if state.reconnectPending && !state.selected {
		// A failed switch back to the normal bearer leaves reconnect pending.
		// Re-enabling means that retry must use the Qualcomm 410 path.
		state.selected = true
		c.setQualcomm410State(access.id(), state)
	}
	if !state.reconnectPending {
		current, currentErr := c.qualcomm410OperationSet().currentBearer(ctx, access)
		if currentErr != nil {
			return fmt.Errorf("read Internet bearer before acquiring Qualcomm 410 WDA lease: %w", currentErr)
		}
		if !current.connected {
			// The mode is selected now; Connect acquires the WDA lease immediately
			// before it creates the next WDS bearer.
			state.selected = true
			c.setQualcomm410State(access.id(), state)
			return nil
		}
		state.scheduleReconnect(access.profileID(), c.qmapMigrationPreferences(ctx, access, current.bearer))
		if err := c.qualcomm410OperationSet().disconnectBearer(ctx, c, access); err != nil {
			return fmt.Errorf("disconnect Internet bearer before acquiring Qualcomm 410 WDA lease: %w", err)
		}
		state.selected = true
		c.setQualcomm410State(access.id(), state)
	}

	if err := c.prepareQualcomm410DataPathLocked(ctx, access.id()); err != nil {
		return err
	}
	state = c.qualcomm410StateFor(access.id())

	if state.reconnectPending {
		if err := c.retryQualcomm410ReconnectLocked(ctx, access, state); err != nil {
			return fmt.Errorf("reconnect Internet bearer for Qualcomm 410: %w", err)
		}
		return nil
	}
	return c.ensureQualcomm410BearerLocked(ctx, access)
}

// prepareQualcomm410DataPathLocked acquires the mode-scoped WDA lease before
// any WDS bearer attempt. A failed bearer intentionally leaves the lease held
// so a retry in the same selected mode starts from the required data format.
func (c *Connector) prepareQualcomm410DataPathLocked(ctx context.Context, modemID string) error {
	state := c.qualcomm410StateFor(modemID)
	if !state.selected || state.lease != nil {
		return nil
	}
	lease, err := c.qualcomm410OperationSet().openLease(ctx)
	if err != nil {
		return fmt.Errorf("acquire Qualcomm 410 Internet WDA lease: %w", err)
	}
	state.lease = lease
	c.setQualcomm410State(modemID, state)
	return nil
}

// completeQualcomm410ConnectLocked commits a successful bearer attempt. The
// modem operation lock must be held by the caller.
func (c *Connector) completeQualcomm410ConnectLocked(modemID string) {
	state := c.qualcomm410StateFor(modemID)
	if !state.selected {
		return
	}
	state.clearReconnect()
	state.reloadPending = false
	c.setQualcomm410State(modemID, state)
}

func (c *Connector) ensureQualcomm410BearerLocked(ctx context.Context, access internetModem) error {
	current, err := c.qualcomm410OperationSet().currentBearer(ctx, access)
	if err != nil {
		return fmt.Errorf("read Internet bearer before enabling Qualcomm 410: %w", err)
	}
	if !current.connected {
		return nil
	}
	if tracked, ok := c.connection(access.id()); ok && tracked.bearerPath == current.bearer.Path() && len(tracked.peers) > 0 {
		return nil
	}
	prefs := c.qmapMigrationPreferences(ctx, access, current.bearer)
	if err := c.qualcomm410OperationSet().disconnectBearer(ctx, c, access); err != nil {
		return fmt.Errorf("disconnect Internet bearer before enabling Qualcomm 410: %w", err)
	}
	state := c.qualcomm410StateFor(access.id())
	state.scheduleReconnect(access.profileID(), prefs)
	c.setQualcomm410State(access.id(), state)
	if err := c.retryQualcomm410ReconnectLocked(ctx, access, state); err != nil {
		return fmt.Errorf("reconnect Internet bearer for Qualcomm 410: %w", err)
	}
	return nil
}

func (c *Connector) disableQualcomm410Locked(ctx context.Context, access internetModem, state qualcomm410State) error {
	if !state.selected && state.lease == nil {
		if state.reconnectPending {
			if err := c.retryQualcomm410ReconnectLocked(ctx, access, state); err != nil {
				return fmt.Errorf("restore normal Internet bearer: %w", err)
			}
		}
		return nil
	}

	current, err := c.qualcomm410OperationSet().currentBearer(ctx, access)
	if err != nil {
		return fmt.Errorf("read Internet bearer before disabling Qualcomm 410: %w", err)
	}
	reconnect := current.connected || state.reconnectPending
	prefs := state.reconnectPreferences
	if current.connected {
		prefs = c.qmapMigrationPreferences(ctx, access, current.bearer)
	}
	_, tracked := c.connection(access.id())
	if !tracked && current.bearer == nil {
		if err := c.qualcomm410OperationSet().cleanupStaleState(ctx, c, access.id()); err != nil {
			return fmt.Errorf("clean stale Qualcomm 410 Internet network: %w", err)
		}
	} else if err := c.qualcomm410OperationSet().disconnectBearer(ctx, c, access); err != nil {
		return fmt.Errorf("disconnect Qualcomm 410 Internet bearer: %w", err)
	}

	var closeErr error
	if state.lease != nil {
		closeErr = state.lease.Close()
	}
	next := qualcomm410State{}
	if reconnect {
		next.scheduleReconnect(access.profileID(), prefs)
	}
	c.setQualcomm410State(access.id(), next)
	if !reconnect {
		if closeErr != nil {
			return fmt.Errorf("release Qualcomm 410 Internet WDA lease: %w", closeErr)
		}
		return nil
	}

	connectErr := c.retryQualcomm410ReconnectLocked(ctx, access, next)
	if connectErr != nil {
		connectErr = fmt.Errorf("restore normal Internet bearer: %w", connectErr)
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("release Qualcomm 410 Internet WDA lease: %w", closeErr)
	}
	return errors.Join(closeErr, connectErr)
}

func (c *Connector) retryQualcomm410ReconnectLocked(ctx context.Context, access internetModem, state qualcomm410State) error {
	if !state.reconnectPending {
		return nil
	}
	if err := c.qualcomm410OperationSet().reconnectBearer(ctx, c, access, state.reconnectPreferences); err != nil {
		return err
	}
	state = c.qualcomm410StateFor(access.id())
	state.clearReconnect()
	c.setQualcomm410State(access.id(), state)
	return nil
}

func (c *Connector) resumeQualcomm410AfterReloadLocked(ctx context.Context, access internetModem) error {
	state := c.qualcomm410StateFor(access.id())
	var closeErr error
	if state.lease != nil {
		closeErr = state.lease.Close()
		state.lease = nil
		c.setQualcomm410State(access.id(), state)
	}
	enableErr := c.enableQualcomm410Locked(ctx, access, state)
	if closeErr != nil {
		closeErr = fmt.Errorf("release invalidated Qualcomm 410 Internet WDA lease before reopening: %w", closeErr)
	}
	return errors.Join(closeErr, enableErr)
}

func (c *Connector) prepareQualcomm410AfterReloadLocked(ctx context.Context, access internetModem, state qualcomm410State) (qualcomm410State, error) {
	current, err := c.qualcomm410OperationSet().currentBearer(ctx, access)
	if err != nil {
		return state, fmt.Errorf("read Internet bearer after Qualcomm 410 reload: %w", err)
	}

	unlockRoutes := c.lockRoutes()
	if tracked, ok := c.connection(access.id()); ok {
		if !state.reconnectPending && tracked.profileID == access.profileID() {
			state.scheduleReconnect(tracked.profileID, tracked.prefs)
			c.setQualcomm410State(access.id(), state)
		}
		cleanupErr := c.cleanupTracked(ctx, access.id(), tracked)
		if cleanupErr == nil {
			cleanupErr = c.syncCleanedUpDefaultRouteState(ctx, tracked)
		}
		cleanupErr = errors.Join(cleanupErr, restoreStaleDefaultRouteStatesWithStore(ctx, c.persistence, routeStateRestoreTarget{modemID: access.id()}, c.routeOperationSet()))
		if cleanupErr != nil {
			unlockRoutes()
			return state, fmt.Errorf("clean invalidated Qualcomm 410 bearer network: %w", cleanupErr)
		}
		c.deleteConnection(access.id())
		unlockRoutes()
	} else {
		unlockRoutes()
		if err := c.qualcomm410OperationSet().cleanupStaleState(ctx, c, access.id()); err != nil {
			return state, fmt.Errorf("clean stale Qualcomm 410 Internet network after reload: %w", err)
		}
	}

	if current.connected {
		state = c.qualcomm410StateFor(access.id())
		state.scheduleReconnect(access.profileID(), c.qmapMigrationPreferences(ctx, access, current.bearer))
		c.setQualcomm410State(access.id(), state)
		if err := current.bearer.Disconnect(ctx); err != nil {
			return state, fmt.Errorf("disconnect invalidated Qualcomm 410 Internet bearer: %w", err)
		}
	}

	state.reloadPending = false
	c.setQualcomm410State(access.id(), state)
	return state, nil
}

func (c *Connector) configureConnectedBearer(ctx context.Context, modemID string, bearer *mmodem.Bearer, prefs Preferences) (trackedConnection, error) {
	if c.qualcomm410SelectedFor(modemID) {
		return configureQualcomm410Bearer(ctx, c.persistence, modemID, bearer, prefs)
	}
	return configureBearer(ctx, c.persistence, modemID, bearer, prefs, c.routeOperationSet())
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

	if err := ops.disableIPv6Autoconfiguration(interfaceName); err != nil {
		return tracked, fmt.Errorf("disable Qualcomm 410 IPv6 autoconfiguration: %w", err)
	}
	if err := errors.Join(ops.flushDefaultRoutes(interfaceName), ops.flushGlobalAddresses(interfaceName)); err != nil {
		return tracked, fmt.Errorf("reset Qualcomm 410 bearer network: %w", err)
	}
	if err := ops.setUp(interfaceName); err != nil {
		return tracked, fmt.Errorf("set Qualcomm 410 bearer interface up: %w", err)
	}
	if mtu > 0 {
		if err := ops.setMTU(interfaceName, mtu); err != nil {
			return tracked, fmt.Errorf("set Qualcomm 410 bearer MTU %d: %w", mtu, err)
		}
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

func qualcomm410CleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), qualcomm410CleanupTimeout)
}

func (c *Connector) recoverConnectedBearer(ctx context.Context, modem internetModem, bearer *mmodem.Bearer, fallback Preferences) (trackedConnection, int, bool, error) {
	var (
		tracked trackedConnection
		metric  int
		ok      bool
		err     error
	)
	ops := c.routeOperationSet()
	ops.skipRecoveryTakeover = c.systemDNS != nil
	if !c.qualcomm410SelectedFor(modem.id()) {
		tracked, metric, ok, err = recoverTrackedConnection(ctx, c.persistence, modem.id(), bearer, fallback, ops)
	} else {
		tracked, metric, ok, err = recoverQualcomm410TrackedConnection(ctx, c.persistence, modem.id(), bearer, fallback, ops)
	}
	if ok {
		tracked.modemGeneration = modem.generation()
		previous, exists := c.connection(modem.id())
		if exists && previous.modemGeneration == tracked.modemGeneration &&
			previous.bearerPath == tracked.bearerPath && previous.interfaceName == tracked.interfaceName &&
			previous.profileID == modem.profileID() && previous.traffic != nil {
			tracked.traffic = previous.traffic
			tracked.diagnostics = previous.diagnostics
		} else {
			c.startConnectionMonitoring(&tracked)
		}
	}
	return tracked, metric, ok, err
}

func recoverQualcomm410TrackedConnection(ctx context.Context, stateStore connectionStateStore, modemID string, bearer *mmodem.Bearer, fallback Preferences, routeOps defaultRouteOps) (trackedConnection, int, bool, error) {
	prefs := recoverPreferences(ctx, bearer, fallback)
	routeOps = routeOps.withDefaults()
	interfaceName, err := bearer.Interface(ctx)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("read bearer interface: %w", err)
	}
	ip4, err := bearer.IP4Config(ctx)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("read ipv4 config: %w", err)
	}
	ip6, err := bearer.IP6Config(ctx)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("read ipv6 config: %w", err)
	}

	routeState := routeStateForInterface(interfaceName)
	metric := routeState.Metric
	includeRoutes := routeState.Found
	if routeState.Found {
		prefs.DefaultRoute = routeState.DefaultRoute
	}
	proxyEnabled, proxyStateFound, err := stateStore.loadProxyStateForModem(ctx, modemID, interfaceName)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("load proxy state: %w", err)
	}
	if proxyStateFound {
		prefs.ProxyEnabled = proxyEnabled
	}

	addresses, peers, routes, _, err := qualcomm410BearerNetwork(interfaceName, metric, ip4, ip6)
	if errors.Is(err, ErrUnsupportedIPMethod) {
		return trackedConnection{}, metric, false, nil
	}
	if err != nil {
		return trackedConnection{}, 0, false, err
	}
	if !includeRoutes {
		routes = nil
	}
	routeChanges, routeStateFound, err := stateStore.loadRouteStateForModem(ctx, modemID, interfaceName)
	if err != nil {
		return trackedConnection{}, 0, false, fmt.Errorf("load default route state: %w", err)
	}
	if prefs.DefaultRoute && !routeStateFound && !routeOps.skipRecoveryTakeover {
		routeChanges, err = takeoverDefaultRoutesWithStore(ctx, stateStore, modemID, interfaceName, routes, routeOps)
		if err != nil {
			return trackedConnection{}, 0, false, fmt.Errorf("take over recovered default route: %w", err)
		}
	}
	return trackedConnection{
		bearerPath: bearer.Path(), interfaceName: interfaceName, prefs: prefs,
		carrierDNS: mergeDNS(ip4.DNS, ip6.DNS), routeMetric: metric,
		addresses: addresses, peers: peers, routes: routes,
		routeChanges: routeChanges,
	}, metric, true, nil
}

func (c *Connector) cleanupConnectedBearer(ctx context.Context, modem internetModem, bearer *mmodem.Bearer, prefs Preferences) error {
	if !c.qualcomm410SelectedFor(modem.id()) {
		return cleanupBearer(ctx, c.persistence, modem.id(), bearer, prefs, c.routeOperationSet())
	}
	interfaceName, err := bearer.Interface(ctx)
	if err != nil {
		return fmt.Errorf("read bearer interface: %w", err)
	}
	ip4, err := bearer.IP4Config(ctx)
	if err != nil {
		return fmt.Errorf("read ipv4 config: %w", err)
	}
	ip6, err := bearer.IP6Config(ctx)
	if err != nil {
		return fmt.Errorf("read ipv6 config: %w", err)
	}
	routeState := routeStateForInterface(interfaceName)
	metric := routeMetric(prefs.DefaultRoute)
	if routeState.Found {
		metric = routeState.Metric
	}
	addresses, peers, routes, _, err := qualcomm410BearerNetwork(interfaceName, metric, ip4, ip6)
	if errors.Is(err, ErrUnsupportedIPMethod) {
		return nil
	}
	if err != nil {
		return err
	}
	if !routeState.Found {
		routes = nil
	}
	routeChanges, _, err := c.persistence.loadRouteStateForModem(ctx, modem.id(), interfaceName)
	if err != nil {
		return fmt.Errorf("load default route state: %w", err)
	}
	return cleanupAppliedWithRouteOps(ctx, c.persistence, trackedConnection{
		interfaceName: interfaceName, addresses: addresses, peers: peers,
		routes: routes, routeChanges: routeChanges,
	}, c.routeOperationSet())
}
