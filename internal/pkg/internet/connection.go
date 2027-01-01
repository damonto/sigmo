package internet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/networkprefs"
	"github.com/damonto/sigmo/internal/pkg/storage"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
)

const (
	StatusConnected    = "connected"
	StatusDisconnected = "disconnected"
)

var (
	ErrModemRequired = errors.New("modem is required")
	// ErrOperationInProgress means a modem operation currently owns the connection state.
	ErrOperationInProgress = errors.New("internet operation is in progress")
	ErrNotConnected        = errors.New("internet connection is not connected")
	ErrProfileIDRequired   = errors.New("profile id is required")
	ErrUnsupportedIPMethod = errors.New("only static bearer IP configuration is supported")
)

type Preferences struct {
	DualDialEnabled  bool                 `json:"dualDialEnabled,omitempty"`
	SecondaryAPN     string               `json:"secondaryAPN,omitempty"`
	SecondaryProfile *SecondaryAPNProfile `json:"secondaryProfile,omitempty"`
	APN              string
	IPType           string
	APNUsername      string
	APNPassword      string
	APNAuth          string
	CustomDNS        []string `json:"customDNS,omitzero"`
	DefaultRoute     bool
	ProxyEnabled     bool
	AlwaysOn         bool
}

type Connection struct {
	requestedIPType   string
	dialRevision      uint64
	DualDialSupported bool
	DualDialEnabled   bool
	SecondaryAPN      string
	SecondaryProfile  *SecondaryAPNProfile
	DualDial          *DualDialStatus
	Status            string
	SessionID         string
	APN               string
	IPType            string
	APNUsername       string
	APNPassword       string
	APNAuth           string
	DefaultRoute      bool
	ProxyEnabled      bool
	AlwaysOn          bool
	Proxy             ProxyStatus
	InterfaceName     string
	Bearer            uint64
	IPv4Addresses     []string
	IPv6Addresses     []string
	DNS               []string
	CustomDNS         []string
	DurationSeconds   uint32
	TXBytes           uint64
	RXBytes           uint64
	RouteMetric       int
}

// ReconnectPreferences carries the requested families and the manual APN
// override through a temporary interruption. A partial dial must not change
// the user's selection on the next activation.
func (c *Connection) ReconnectPreferences() Preferences {
	ipType := c.requestedIPType
	if ipType == "" {
		ipType = c.IPType
	}
	return Preferences{
		APN: c.APN, IPType: ipType, APNUsername: c.APNUsername, APNPassword: c.APNPassword, APNAuth: c.APNAuth,
		DefaultRoute: c.DefaultRoute, ProxyEnabled: c.ProxyEnabled, AlwaysOn: c.AlwaysOn, CustomDNS: slices.Clone(c.CustomDNS),
		DualDialEnabled: c.DualDialEnabled, SecondaryAPN: c.SecondaryAPN, SecondaryProfile: c.SecondaryProfile.clone(),
	}
}

// Connector manages cellular data paths and host-wide network resources.
type Connector struct {
	sessions           modemSessions
	host               hostNetwork
	diagnostics        diagnosticMonitor
	recovery           connectionRecovery
	state              *storage.Store
	networkPreferences *networkprefs.Store
	qmap               qmapOps
	reloadModem        func(context.Context, *mmodem.Modem) (*mmodem.Modem, error)
	qualcomm410        qualcomm410Ops
}

type ConnectorConfig struct {
	Proxy              *Proxy
	State              *storage.Store
	NetworkPreferences *networkprefs.Store
	Registry           *mmodem.Registry
}

func NewConnector(cfg ConnectorConfig) (*Connector, error) {
	if cfg.State == nil {
		return nil, errors.New("storage is required")
	}
	connector := &Connector{
		sessions: modemSessions{modems: make(map[string]*modemState)},
		host: hostNetwork{
			state:       cfg.State,
			persistence: dbConnectionState{store: cfg.State},
			routes:      defaultRouteOperations(),
			systemDNS:   resolvedDNS{},
			proxy:       cfg.Proxy,
		},
		recovery: connectionRecovery{
			alwaysOnRestore: make(chan *mmodem.Modem, 16),
			dualWake:        make(chan struct{}, 1),
		},
		state:              cfg.State,
		networkPreferences: cfg.NetworkPreferences,
		qmap:               defaultQMAPOps(),
		qualcomm410:        defaultQualcomm410Ops(),
	}
	if cfg.Registry != nil {
		connector.reloadModem = cfg.Registry.Reload
	}
	return connector, nil
}

func (c *Connector) qualcomm410OperationSet() qualcomm410Ops {
	if c == nil {
		return defaultQualcomm410Ops()
	}
	return c.qualcomm410.withDefaults()
}

// UpdateProxyConfig applies host proxy settings without reserving any modem.
func (c *Connector) UpdateProxyConfig(cfg ProxyConfig) error {
	return c.host.updateProxyConfig(cfg)
}

func (c *Connector) savedAirplaneMode(ctx context.Context, modem *mmodem.Modem) (bool, error) {
	if c.networkPreferences == nil || modem == nil {
		return false, nil
	}
	enabled, ok, err := c.networkPreferences.SavedAirplaneMode(ctx, modem.EquipmentIdentifier)
	if err != nil || !ok {
		return false, err
	}
	return enabled, nil
}

// ConnectedSnapshot reports the last published Internet session for this
// activation. It never waits for a modem operation or reads host networking.
func (c *Connector) ConnectedSnapshot(m *mmodem.Modem) bool {
	if c == nil || m == nil || m.Retired() || m.SIMReloadPending() {
		return false
	}
	snapshot := m.Snapshot()
	if snapshot.AirplaneMode() || snapshot.Locked() {
		return false
	}
	c.sessions.mu.Lock()
	defer c.sessions.mu.Unlock()
	state := c.sessions.modems[m.EquipmentIdentifier]
	if state == nil || state.airplaneMode != nil && *state.airplaneMode {
		return false
	}
	if q := state.qmap; q != nil {
		return q.modem == m && q.generation == m.Generation() &&
			q.primary.tracked.activation == snapshot.SIMIdentity &&
			(q.primary.monitor == nil || q.primary.monitor.connected())
	}
	return state.bearer != nil && state.bearer.modemGeneration == m.Generation() &&
		state.bearer.activation == snapshot.SIMIdentity
}

// Current reads a live connection without reconciling host resources. The
// per-modem lock also protects QMAP traffic counters while building the response.
func (c *Connector) Current(ctx context.Context, modem *mmodem.Modem) (*Connection, error) {
	if modem == nil {
		return nil, ErrModemRequired
	}
	access := modemAccess{modem: modem}
	lock := c.sessions.modemLock(access.id())
	if !lock.TryAcquire(1) {
		return nil, ErrOperationInProgress
	}
	defer lock.Release(1)
	target := access.simIdentity()
	result, err := c.currentModemLocked(ctx, access)
	if !access.matches(target) {
		return nil, mmodem.ErrSIMChanged
	}
	c.describeDualDial(access, result)
	return result, err
}

func (c *Connector) currentModemLocked(ctx context.Context, access modemAccess) (*Connection, error) {
	airplaneMode, err := c.airplaneModeEnabled(ctx, access.modem)
	if err != nil {
		return nil, err
	}
	if airplaneMode {
		return disconnectedConnection(c.savedPreference(ctx, access)), nil
	}
	if connection := c.sessions.qmapConnection(access.modem); connection != nil {
		return c.qmapConnectionResponse(access.id(), connection), nil
	}
	return c.currentLocked(ctx, access)
}

func (c *Connector) current(ctx context.Context, modem internetModem) (*Connection, error) {
	modemID := modem.id()
	unlock, lockErr := c.sessions.acquireModem(ctx, modemID)
	if lockErr != nil {
		return nil, lockErr
	}
	defer unlock()
	return c.currentLocked(ctx, modem)
}

func (c *Connector) currentLocked(ctx context.Context, modem internetModem) (*Connection, error) {
	target := modem.simIdentity()
	modemID := modem.id()
	tracked, found := c.sessions.connection(modemID)
	if found && (tracked.modemGeneration != modem.generation() || tracked.activation != target) {
		// Lifecycle cleanup can be waiting for the operation lock. A read on
		// the previous activation must never retire or expose its replacement.
		return nil, mmodem.ErrSIMChanged
	}
	if found {
		bearer, err := modem.bearer(ctx, tracked.bearerPath)
		if err == nil {
			prefs := preferencesWithDefaultAPNCredentials(modem, tracked.prefs)
			return c.connectionFromBearer(ctx, modemID, bearer, prefs, tracked.routeMetric, tracked.sessionID())
		}
		if !errors.Is(err, mmodem.ErrNotFound) {
			return nil, err
		}
	}
	current, err := currentBearer(ctx, modem)
	if err != nil {
		return nil, err
	}
	prefs := c.preferenceForProfile(ctx, modemID, target.ICCID)
	if !current.connected {
		return disconnectedConnection(preferencesWithSelectedAPN(modem, prefs)), nil
	}

	// A newly observed bearer has no owned session until recovery adopts it.
	// Only report what we can observe; never install routes from this path.
	name, err := current.bearer.Interface(ctx)
	if err != nil {
		return nil, fmt.Errorf("read bearer interface: %w", err)
	}
	routes, err := c.host.routeOperationSet().defaultRoutes()
	if err != nil {
		return nil, fmt.Errorf("list default routes: %w", err)
	}
	route := routeStateFromRoutes(routes, name)
	prefs.DefaultRoute = route.DefaultRoute
	enabled, ok, err := c.host.persistence.loadProxyStateForModem(ctx, modemID, name)
	if err != nil {
		return nil, fmt.Errorf("load proxy state: %w", err)
	}
	if ok {
		prefs.ProxyEnabled = enabled
	}
	prefs = preferencesWithDefaultAPNCredentials(modem, prefs)
	return c.connectionFromBearer(ctx, modemID, current.bearer, prefs, route.Metric, "")
}

func (c *Connector) Connect(ctx context.Context, modem *mmodem.Modem, prefs Preferences) (*Connection, error) {
	return c.ConnectForSIM(ctx, modem, modem.SIMIdentity(), prefs)
}

// ConnectForSIM connects the expected SIM activation. A queued recovery must
// revalidate its target after acquiring the modem operation lock.
func (c *Connector) ConnectForSIM(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity, prefs Preferences) (*Connection, error) {
	if modem == nil {
		return nil, ErrModemRequired
	}
	if err := ValidatePreferences(prefs); err != nil {
		return nil, err
	}
	access := modemAccess{modem: modem}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	lock := c.sessions.modemLock(access.id())
	if err := lock.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer lock.Release(1)
	if !access.matches(target) {
		return nil, mmodem.ErrSIMChanged
	}
	if err := c.rejectAirplaneMode(ctx, modem); err != nil {
		return nil, err
	}
	result, err := c.connectLocked(ctx, access, target, prefs, connectPersistent)
	c.describeDualDial(access, result)
	return result, err
}

func (c *Connector) connectLocked(ctx context.Context, access modemAccess, target mmodem.SIMIdentity, prefs Preferences, mode connectionMode) (*Connection, error) {
	if current := c.sessions.qmapConnection(access.modem); current != nil && (current.dual != nil || prefs.DualDialEnabled) {
		return nil, ErrDualDialOnline
	}
	if prefs.DualDialEnabled {
		if !c.supportsDual(access.modem) {
			return nil, ErrDualDialUnsupported
		}
		current, err := currentBearer(ctx, access)
		if err != nil {
			return nil, err
		}
		if current.connected {
			return nil, ErrDualDialOnline
		}
	}
	if access.modem.PrimaryPortType() == wwanmodem.PortQMI && (prefs.DualDialEnabled || c.sessions.qmapEnabledFor(access.id())) {
		return c.connectQMAPSessionLocked(ctx, access.modem, target, prefs, mode)
	}
	return c.connectBearerLocked(ctx, access, target, prefs, mode)
}

func (c *Connector) connectBearerLocked(ctx context.Context, modem internetModem, target mmodem.SIMIdentity, prefs Preferences, mode connectionMode) (*Connection, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	setup, err := c.prepareConnection(ctx, modem, target, prefs, mode)
	if err != nil {
		return nil, err
	}
	prefs = setup.prefs
	modemID := modem.id()
	if err := c.bindQualcomm410Generation(modemID, modem.generation()); err != nil {
		return nil, err
	}
	if err := c.disconnect(ctx, modem, false); err != nil {
		return nil, err
	}
	if c.sessions.qualcomm410SelectedFor(modemID) {
		if err := c.prepareQualcomm410DataPathLocked(ctx, modemID); err != nil {
			return nil, fmt.Errorf("prepare Qualcomm 410 data path: %w", err)
		}
	} else {
		if err := modem.prepareBearerDataFormat(ctx); err != nil {
			return nil, fmt.Errorf("prepare bearer data format: %w", err)
		}
	}

	bearer, err := modem.connectBearer(ctx, bearerPropertiesFromPreferences(prefs))
	if err != nil && mode == connectTemporary {
		// Scheduled transfers own a scoped session, so leave other bearers alone.
		return nil, fmt.Errorf("connect temporary bearer: %w", err)
	}
	if err != nil {
		bearer, err = c.connectBearerAfterRecovery(ctx, modem, prefs, err)
		if err != nil {
			return nil, err
		}
	}
	setup.bearer = bearer
	setup.prefs = bearerPreferences(ctx, bearer, setup.prefs)
	connection, err := c.activateConnection(ctx, setup)
	if err != nil {
		return nil, err
	}
	connection.readBearerStats(ctx, bearer)
	return connection, nil
}

func (c *Connector) Disconnect(ctx context.Context, modem *mmodem.Modem) error {
	if modem == nil {
		return ErrModemRequired
	}
	access := modemAccess{modem: modem}
	target := access.simIdentity()
	unlock, lockErr := c.sessions.acquireModem(ctx, access.id())
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	if !access.matches(target) {
		return mmodem.ErrSIMChanged
	}

	airplaneMode, err := c.airplaneModeEnabled(ctx, modem)
	if err != nil {
		return err
	}
	if airplaneMode {
		return c.clearAlwaysOnState(ctx, access)
	}
	if c.sessions.qmapConnectionFor(access.id(), access.generation(), target) != nil {
		return errors.Join(c.clearAlwaysOnState(ctx, access), c.disconnectQMAPLocked(ctx, modem))
	}
	return c.disconnect(ctx, access, true)
}

func (c *Connector) Restore(ctx context.Context, modem *mmodem.Modem) error {
	access := modemAccess{modem: modem}
	unlock, lockErr := c.sessions.acquireModem(ctx, access.id())
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	var err error
	if c.sessions.qmapConnection(modem) != nil {
		err = c.disconnectQMAPLocked(ctx, modem)
	} else {
		err = c.disconnect(ctx, access, false)
	}
	c.sessions.deleteConnectionAndPreference(access.id())
	return err
}

func (c *Connector) disconnect(ctx context.Context, modem internetModem, clearAlwaysOn bool) error {
	modemID := modem.id()
	var result error
	if clearAlwaysOn {
		result = errors.Join(result, c.clearAlwaysOnState(ctx, modem))
	}

	unlockRoutes := c.host.lockRoutes()
	if tracked, ok := c.sessions.connection(modemID); ok {
		err := c.cleanupTracked(ctx, modemID, tracked)
		err = errors.Join(err, restoreStaleDefaultRouteStatesWithStore(ctx, c.host.persistence, routeStateRestoreTarget{modemID: modemID}, c.host.routeOperationSet()))
		c.sessions.deleteConnection(modemID)
		unlockRoutes()
		if tracked.modemGeneration == modem.generation() {
			err = errors.Join(err, modem.disconnectBearer(ctx, tracked.bearerPath))
		}
		err = errors.Join(result, err)
		if err != nil {
			return fmt.Errorf("disconnect bearer: %w", err)
		}
		return nil
	}
	unlockRoutes()

	current, err := currentBearer(ctx, modem)
	if err != nil {
		err = errors.Join(result, err)
		return fmt.Errorf("disconnect bearer: %w", err)
	}
	if !current.connected {
		defer c.host.lockRoutes()()
		if current.bearer == nil {
			err := errors.Join(result, c.host.cleanupStaleConnectionState(ctx, modemID))
			if err != nil {
				return fmt.Errorf("disconnect bearer: %w", err)
			}
			return nil
		}
		interfaceName, err := current.bearer.Interface(ctx)
		if err != nil {
			err = errors.Join(result, fmt.Errorf("read bearer interface: %w", err))
			return fmt.Errorf("disconnect bearer: %w", err)
		}
		err = errors.Join(result, c.host.cleanupStaleConnectionState(ctx, modemID, interfaceName))
		if err != nil {
			return fmt.Errorf("disconnect bearer: %w", err)
		}
		return nil
	}
	bearer := current.bearer
	prefs := recoverPreferences(ctx, bearer, c.savedPreference(ctx, modem))
	interfaceName, interfaceErr := bearer.Interface(ctx)
	unlockRoutes = c.host.lockRoutes()
	err = c.cleanupConnectedBearer(ctx, modem, bearer, prefs)
	if err == nil && interfaceErr == nil {
		err = c.host.persistence.deleteRouteState(ctx, interfaceName)
	}
	if interfaceErr == nil {
		err = errors.Join(err, c.host.cleanupProxy(ctx, modemID, interfaceName))
	} else {
		err = errors.Join(err, c.host.cleanupProxyForModem(ctx, modemID))
	}
	err = errors.Join(err, restoreStaleDefaultRouteStatesWithStore(ctx, c.host.persistence, routeStateRestoreTarget{modemID: modemID}, c.host.routeOperationSet()))
	unlockRoutes()
	err = errors.Join(err, bearer.Disconnect(ctx))
	err = errors.Join(result, err)
	if err != nil {
		return fmt.Errorf("disconnect bearer: %w", err)
	}
	return nil
}

func (c *Connector) cleanupTracked(ctx context.Context, modemID string, tracked trackedConnection) error {
	tracked.diagnostics.retire()
	return errors.Join(c.host.cleanupProxy(ctx, modemID, tracked.interfaceName), c.cleanupBearerNetwork(ctx, tracked))
}

func (c *Connector) cleanupBearerNetwork(ctx context.Context, tracked trackedConnection) error {
	cleanup := tracked
	if !tracked.prefs.DefaultRoute {
		cleanup.routeChanges = nil
	}
	var cleanupErr error
	if cleanup.qualcomm410InterfaceState.restoreIPv6 {
		cleanupErr = cleanupQualcomm410Applied(ctx, c.host.persistence, cleanup, systemQualcomm410NetworkOperations())
	} else {
		cleanupErr = cleanupAppliedWithRouteOps(ctx, c.host.persistence, cleanup, c.host.routeOperationSet())
	}
	if cleanupErr != nil {
		return cleanupErr
	}
	if err := c.host.persistence.deleteRouteState(ctx, tracked.interfaceName); err != nil {
		return err
	}
	return c.syncCleanedUpDefaultRouteState(ctx, tracked)
}

func normalizePreferences(prefs Preferences) Preferences {
	prefs.SecondaryAPN = strings.TrimSpace(prefs.SecondaryAPN)
	if profile := prefs.SecondaryProfile.clone(); profile != nil {
		profile.IPType = strings.ToLower(strings.TrimSpace(profile.IPType))
		profile.APNAuth = strings.ToLower(strings.TrimSpace(profile.APNAuth))
		profile.APNUsername = strings.TrimSpace(profile.APNUsername)
		prefs.SecondaryProfile = profile
	}
	prefs.APN = strings.TrimSpace(prefs.APN)
	prefs.IPType = strings.ToLower(strings.TrimSpace(prefs.IPType))
	prefs.APNUsername = strings.TrimSpace(prefs.APNUsername)
	prefs.APNAuth = strings.ToLower(strings.TrimSpace(prefs.APNAuth))
	return prefs
}

// ValidatePreferences checks the submitted Internet settings before a connection is opened.
func ValidatePreferences(prefs Preferences) error {
	_, err := validatedPreferences(prefs)
	return err
}

func validatedPreferences(prefs Preferences) (Preferences, error) {
	prefs = normalizePreferences(prefs)
	if prefs.DualDialEnabled && !validAPN(prefs.SecondaryAPN) {
		return Preferences{}, ErrSecondaryAPN
	}
	if profile := prefs.SecondaryProfile; profile != nil {
		if utf8.RuneCountInString(profile.APNUsername) > 100 || utf8.RuneCountInString(profile.APNPassword) > 100 {
			return Preferences{}, ErrSecondaryCredentials
		}
		if _, err := qmapIPPreferences(profile.IPType); err != nil {
			return Preferences{}, fmt.Errorf("secondary profile: %w", err)
		}
		if _, err := mmodem.BearerAllowedAuth(profile.APNAuth); err != nil {
			return Preferences{}, fmt.Errorf("secondary profile: %w", err)
		}
	}
	if _, err := mmodem.BearerAllowedAuth(prefs.APNAuth); err != nil {
		return Preferences{}, err
	}
	if _, err := mmodem.BearerIPFamily(prefs.IPType); err != nil {
		return Preferences{}, err
	}
	servers, err := NormalizeCustomDNS(prefs.CustomDNS)
	if err != nil {
		return Preferences{}, err
	}
	prefs.CustomDNS = servers
	return prefs, nil
}

func (p Preferences) requiresProfile() bool {
	return p.DualDialEnabled || p.SecondaryAPN != "" || p.SecondaryProfile != nil || p.AlwaysOn || len(p.CustomDNS) > 0
}

func hasInternetPreference(prefs Preferences) bool {
	prefs = normalizePreferences(prefs)
	return prefs.DualDialEnabled || prefs.SecondaryAPN != "" || prefs.SecondaryProfile != nil || prefs.APN != "" ||
		(prefs.IPType != "" && prefs.IPType != "ipv4v6") ||
		prefs.APNUsername != "" ||
		prefs.APNPassword != "" ||
		prefs.APNAuth != "" ||
		len(prefs.CustomDNS) != 0 ||
		prefs.DefaultRoute ||
		prefs.ProxyEnabled
}

func (c *Connector) connectionFromBearer(ctx context.Context, modemID string, bearer *mmodem.Bearer, prefs Preferences, metric int, sessionID string) (*Connection, error) {
	connection, err := c.bearerResponse(ctx, modemID, bearer, prefs, metric, sessionID)
	if err != nil {
		return nil, err
	}
	connection.readBearerStats(ctx, bearer)
	return connection, nil
}

func (c *Connector) bearerResponse(ctx context.Context, modemID string, bearer *mmodem.Bearer, prefs Preferences, metric int, sessionID string) (*Connection, error) {
	connection, err := connectionFromBearer(ctx, bearer, prefs, metric)
	if err != nil {
		return nil, err
	}
	if connection.Status == StatusConnected {
		connection.SessionID = sessionID
	}
	if proxy := c.host.proxyInstance(); proxy != nil && strings.TrimSpace(connection.InterfaceName) != "" {
		connection.Proxy = proxy.Status(modemID)
	}
	return connection, nil
}

func (c *Connector) connectBearerAfterRecovery(ctx context.Context, modem internetModem, prefs Preferences, connectErr error) (*mmodem.Bearer, error) {
	// A network rejection is not a broken host data path. Resetting the modem
	// cannot fix APN or subscription policy and may disrupt its voice session.
	var rejected *qcom.WDSStartNetworkError
	if (errors.As(connectErr, &rejected) && errors.Is(rejected, qcom.QMIErrorCallFailed)) || ctx.Err() != nil {
		return nil, errors.Join(fmt.Errorf("connect bearer: %w", connectErr), c.cleanupConnectFailure(ctx, modem))
	}
	recoverErr := c.cleanupConnectFailure(ctx, modem)
	if recoverErr != nil {
		return nil, errors.Join(fmt.Errorf("connect bearer: %w", connectErr), recoverErr)
	}
	bearer, err := modem.connectBearer(ctx, bearerPropertiesFromPreferences(prefs))
	if err == nil {
		return bearer, nil
	}
	if c.sessions.qualcomm410SelectedFor(modem.id()) {
		return nil, fmt.Errorf("connect bearer: %w", err)
	}

	resetErr := c.resetConnectFailure(ctx, modem)
	if resetErr == nil {
		bearer, err = modem.connectBearer(ctx, bearerPropertiesFromPreferences(prefs))
		if err == nil {
			return bearer, nil
		}
	}
	return nil, errors.Join(fmt.Errorf("connect bearer: %w", err), resetErr)
}

func bearerPropertiesFromPreferences(prefs Preferences) mmodem.BearerProperties {
	return mmodem.BearerProperties{
		APN:         prefs.APN,
		IPType:      prefs.IPType,
		Username:    prefs.APNUsername,
		Password:    prefs.APNPassword,
		AllowedAuth: prefs.APNAuth,
	}
}

func (c *Connector) cleanupConnectFailure(ctx context.Context, modem internetModem) error {
	interfaceNames, err := c.deleteDisconnectedBearers(ctx, modem)
	defer c.host.lockRoutes()()
	err = errors.Join(err, c.host.cleanupStaleConnectionState(ctx, modem.id(), interfaceNames...))
	return err
}

func (c *Connector) resetConnectFailure(ctx context.Context, modem internetModem) error {
	err := c.cleanupConnectFailure(ctx, modem)
	if err != nil {
		return err
	}
	return c.cleanupConnectFailure(ctx, modem)
}

func (c *Connector) deleteDisconnectedBearers(ctx context.Context, modem internetModem) ([]string, error) {
	bearers, err := modem.bearers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list bearers: %w", err)
	}
	var result error
	var interfaceNames []string
	for _, bearer := range bearers {
		connected, err := bearer.Connected(ctx)
		if err != nil {
			result = errors.Join(result, fmt.Errorf("read bearer state: %w", err))
			continue
		}
		if connected {
			continue
		}
		if interfaceName, err := bearer.Interface(ctx); err == nil && strings.TrimSpace(interfaceName) != "" {
			interfaceName = strings.TrimSpace(interfaceName)
			if !slices.Contains(interfaceNames, interfaceName) {
				interfaceNames = append(interfaceNames, interfaceName)
			}
		}
		if err := modem.deleteBearer(ctx, bearer.Path()); err != nil {
			result = errors.Join(result, fmt.Errorf("delete bearer %d: %w", bearer.Path(), err))
		}
	}
	return interfaceNames, result
}
