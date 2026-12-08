package internet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/sigmo/internal/pkg/networkprefs"
	"github.com/damonto/sigmo/internal/pkg/storage"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
	"golang.org/x/sync/semaphore"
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
	APN          string
	IPType       string
	APNUsername  string
	APNPassword  string
	APNAuth      string
	CustomDNS    []string `json:"customDNS,omitzero"`
	DefaultRoute bool
	ProxyEnabled bool
	AlwaysOn     bool
}

type Connection struct {
	Status          string
	SessionID       string
	APN             string
	IPType          string
	APNUsername     string
	APNPassword     string
	APNAuth         string
	DefaultRoute    bool
	ProxyEnabled    bool
	AlwaysOn        bool
	Proxy           ProxyStatus
	InterfaceName   string
	Bearer          uint64
	IPv4Addresses   []string
	IPv6Addresses   []string
	DNS             []string
	CustomDNS       []string
	DurationSeconds uint32
	TXBytes         uint64
	RXBytes         uint64
	RouteMetric     int
}

type Connector struct {
	mu                 sync.Mutex
	routeMu            sync.Mutex
	operationMu        sync.Mutex
	connections        map[string]trackedConnection
	preferenceProfiles map[string]string
	preferences        map[string]Preferences
	operations         map[string]*semaphore.Weighted
	proxy              *Proxy
	state              *storage.Store
	persistence        connectionStateStore
	networkPreferences *networkprefs.Store
	routes             defaultRouteOps
	systemDNS          systemDNSResolver
	qmap               qmapOps
	qmapConnections    map[string]*qmapConnection
	qmapEnabled        map[string]bool
	qmapPendingNormal  map[string]pendingInternet
	qualcomm410States  map[string]qualcomm410State
	airplaneModeStates map[string]bool
	alwaysOnRestore    chan *mmodem.Modem
	reloadModem        func(context.Context, *mmodem.Modem) (*mmodem.Modem, error)
	qualcomm410        qualcomm410Ops
	readLinkBytes      func(string) (netlink.LinkBytes, error)
	speedTests         map[string]struct{}
}

type ConnectorConfig struct {
	Proxy              *Proxy
	State              *storage.Store
	NetworkPreferences *networkprefs.Store
	Registry           *mmodem.Registry
}

type internetModem interface {
	id() string
	generation() uint64
	operatorIdentifier() string
	gid1() string
	spn() string
	profileID() string
	iccid() string
	imsi() string
	prepareBearerDataFormat(context.Context) error
	bearer(context.Context, uint64) (*mmodem.Bearer, error)
	bearers(context.Context) ([]*mmodem.Bearer, error)
	connectBearer(context.Context, mmodem.BearerProperties) (*mmodem.Bearer, error)
	disconnectBearer(context.Context, uint64) error
	deleteBearer(context.Context, uint64) error
}

type modemAccess struct {
	modem *mmodem.Modem
}

func (m modemAccess) id() string {
	if m.modem == nil {
		return ""
	}
	return m.modem.EquipmentIdentifier
}

func (m modemAccess) generation() uint64 {
	if m.modem == nil {
		return 0
	}
	return m.modem.Generation()
}

func (m modemAccess) operatorIdentifier() string {
	if m.modem == nil {
		return ""
	}
	sim := m.modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.OperatorIdentifier)
}

func (m modemAccess) gid1() string {
	if m.modem == nil {
		return ""
	}
	sim := m.modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.GID1)
}

func (m modemAccess) spn() string {
	if m.modem == nil {
		return ""
	}
	sim := m.modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.SPN)
}

func (m modemAccess) profileID() string {
	return m.iccid()
}

func (m modemAccess) iccid() string {
	return m.modem.SIMIdentity().ICCID
}

func (m modemAccess) imsi() string {
	if m.modem == nil {
		return ""
	}
	sim := m.modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.IMSI)
}

func (m modemAccess) prepareBearerDataFormat(ctx context.Context) error {
	if m.modem == nil {
		return ErrModemRequired
	}
	if m.modem.PrimaryPortType() != wwanmodem.PortQMI {
		return nil
	}
	return modemlink.RestoreNonQMAPDataFormat(ctx, m.modem)
}

func (m modemAccess) bearer(ctx context.Context, path uint64) (*mmodem.Bearer, error) {
	if m.modem == nil {
		return nil, ErrModemRequired
	}
	bearer, ok := m.modem.Bearer(ctx, path)
	if !ok {
		return nil, fmt.Errorf("bearer %d: %w", path, mmodem.ErrNotFound)
	}
	return bearer, nil
}

func (m modemAccess) bearers(ctx context.Context) ([]*mmodem.Bearer, error) {
	if m.modem == nil {
		return nil, ErrModemRequired
	}
	return m.modem.Bearers(ctx)
}

func (m modemAccess) connectBearer(ctx context.Context, properties mmodem.BearerProperties) (*mmodem.Bearer, error) {
	if m.modem == nil {
		return nil, ErrModemRequired
	}
	return m.modem.ConnectBearer(ctx, properties)
}

func (m modemAccess) disconnectBearer(ctx context.Context, path uint64) error {
	if m.modem == nil {
		return ErrModemRequired
	}
	return m.modem.DisconnectBearer(ctx, path)
}

func (m modemAccess) deleteBearer(ctx context.Context, path uint64) error {
	if m.modem == nil {
		return ErrModemRequired
	}
	return m.modem.DeleteBearer(ctx, path)
}

func NewConnector(cfg ConnectorConfig) (*Connector, error) {
	if cfg.State == nil {
		return nil, errors.New("storage is required")
	}
	connector := &Connector{
		connections:        make(map[string]trackedConnection),
		preferences:        make(map[string]Preferences),
		operations:         make(map[string]*semaphore.Weighted),
		qmapConnections:    make(map[string]*qmapConnection),
		qmapEnabled:        make(map[string]bool),
		qmapPendingNormal:  make(map[string]pendingInternet),
		qualcomm410States:  make(map[string]qualcomm410State),
		airplaneModeStates: make(map[string]bool),
		alwaysOnRestore:    make(chan *mmodem.Modem, 16),
		proxy:              cfg.Proxy,
		state:              cfg.State,
		persistence:        dbConnectionState{store: cfg.State},
		networkPreferences: cfg.NetworkPreferences,
		routes:             defaultRouteOperations(),
		systemDNS:          resolvedDNS{},
		qmap:               defaultQMAPOps(),
		qualcomm410:        defaultQualcomm410Ops(),
	}
	if cfg.Registry != nil {
		connector.reloadModem = cfg.Registry.Reload
	}
	return connector, nil
}

func (c *Connector) routeOperationSet() defaultRouteOps {
	if c == nil {
		return defaultRouteOperations()
	}
	return c.routes.withDefaults()
}

func (c *Connector) qualcomm410OperationSet() qualcomm410Ops {
	if c == nil {
		return defaultQualcomm410Ops()
	}
	return c.qualcomm410.withDefaults()
}

func (c *Connector) UpdateProxyConfig(cfg ProxyConfig) error {
	c.mu.Lock()
	if c.proxy == nil {
		c.proxy = NewProxy(cfg)
		c.mu.Unlock()
		return nil
	}
	proxy := c.proxy
	c.mu.Unlock()
	return proxy.UpdateConfig(cfg)
}

func (c *Connector) Recover(ctx context.Context, modems []*mmodem.Modem) error {
	result := errors.Join(c.recoverDefaultRoutes(ctx), c.recoverSystemDNS(ctx))
	for _, modem := range modems {
		if modem == nil {
			continue
		}
		airplaneMode, err := c.savedAirplaneMode(ctx, modem)
		if err != nil {
			result = errors.Join(result, fmt.Errorf("read airplane mode preference for modem %s: %w", modem.EquipmentIdentifier, err))
			continue
		}
		if airplaneMode {
			continue
		}
		access := modemAccess{modem: modem}
		unlock, lockErr := c.acquireModem(ctx, access.id())
		if lockErr != nil {
			return errors.Join(result, lockErr)
		}
		err = c.recover(ctx, access)
		unlock()
		if err != nil {
			result = errors.Join(result, fmt.Errorf("recover internet connection for modem %s: %w", access.id(), err))
		}
	}
	return result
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

// Current holds the modem operation lock while building the response. QMAP
// response data is updated in place during cleanup and preference changes, so
// returning a response outside that lock can race.
func (c *Connector) Current(ctx context.Context, modem *mmodem.Modem) (*Connection, error) {
	if modem == nil {
		return nil, ErrModemRequired
	}
	access := modemAccess{modem: modem}
	lock := c.modemLock(access.id())
	if !lock.TryAcquire(1) {
		return nil, ErrOperationInProgress
	}
	defer lock.Release(1)
	return c.currentModemLocked(ctx, access)
}

func (c *Connector) currentModemLocked(ctx context.Context, access modemAccess) (*Connection, error) {
	airplaneMode, err := c.airplaneModeEnabled(ctx, access.modem)
	if err != nil {
		return nil, err
	}
	if airplaneMode {
		return disconnectedConnection(c.savedPreference(ctx, access)), nil
	}
	if connection := c.qmapConnection(access.modem); connection != nil {
		return c.qmapConnectionResponse(access.id(), connection), nil
	}
	return c.currentLocked(ctx, access)
}

func (c *Connector) current(ctx context.Context, modem internetModem) (*Connection, error) {
	modemID := modem.id()
	unlock, lockErr := c.acquireModem(ctx, modemID)
	if lockErr != nil {
		return nil, lockErr
	}
	defer unlock()
	return c.currentLocked(ctx, modem)
}

func (c *Connector) currentLocked(ctx context.Context, modem internetModem) (*Connection, error) {
	defer c.lockRoutes()()
	modemID := modem.id()
	prefs := c.savedPreference(ctx, modem)
	var staleInterfaces []string
	if tracked, ok := c.connection(modemID); ok {
		if tracked.modemGeneration != modem.generation() || tracked.profileID != modem.profileID() {
			if err := c.cleanupTracked(ctx, modemID, tracked); err != nil {
				return nil, fmt.Errorf("cleanup stale modem generation: %w", err)
			}
			if err := c.syncCleanedUpDefaultRouteState(ctx, tracked); err != nil {
				return nil, fmt.Errorf("restore stale modem generation routes: %w", err)
			}
			staleInterfaces = append(staleInterfaces, tracked.interfaceName)
			c.deleteConnection(modemID)
		} else {
			bearer, err := modem.bearer(ctx, tracked.bearerPath)
			if err == nil {
				connected, err := bearer.Connected(ctx)
				if err == nil {
					if !connected {
						err := c.cleanupTracked(ctx, modemID, tracked)
						if err == nil {
							err = c.syncCleanedUpDefaultRouteState(ctx, tracked)
						}
						err = errors.Join(err, restoreStaleDefaultRouteStatesWithStore(ctx, c.persistence, routeStateRestoreTarget{modemID: modemID}, c.routeOperationSet()))
						if err != nil {
							return nil, fmt.Errorf("cleanup disconnected bearer: %w", err)
						}
						c.deleteConnection(modemID)
						prefs := preferencesWithSelectedAPN(modem, tracked.prefs)
						return disconnectedConnection(prefs), nil
					}
					prefs := preferencesWithDefaultAPNCredentials(modem, tracked.prefs)
					tracked.prefs = prefs
					c.setConnectionAndPreference(modemID, tracked, prefs)
					connection, err := c.connectionFromBearer(ctx, modemID, bearer, prefs, tracked.routeMetric, tracked.sessionID())
					if err == nil {
						return connection, nil
					}
				}
			}
			staleInterfaces = append(staleInterfaces, tracked.interfaceName)
			c.deleteConnection(modemID)
			prefs = tracked.prefs
		}
	}

	current, err := currentBearer(ctx, modem)
	if err != nil {
		return nil, err
	}
	if current.bearer == nil {
		if err := c.cleanupStaleConnectionState(ctx, modemID, staleInterfaces...); err != nil {
			return nil, err
		}
		prefs = preferencesWithSelectedAPN(modem, prefs)
		return disconnectedConnection(prefs), nil
	}
	if !current.connected {
		if interfaceName, err := current.bearer.Interface(ctx); err == nil {
			staleInterfaces = append(staleInterfaces, interfaceName)
		}
		if err := c.cleanupStaleConnectionState(ctx, modemID, staleInterfaces...); err != nil {
			return nil, err
		}
		prefs = preferencesWithSelectedAPN(modem, prefs)
		return disconnectedConnection(prefs), nil
	}
	bearer := current.bearer
	tracked, metric, ok, err := c.recoverConnectedBearer(ctx, modem, bearer, prefs)
	if err != nil {
		return nil, err
	}
	if ok {
		tracked.prefs = preferencesWithDefaultAPNCredentials(modem, tracked.prefs)
		tracked.profileID = modem.profileID()
		c.setConnectionAndPreference(modemID, tracked, tracked.prefs)
		return c.connectionFromBearer(ctx, modemID, bearer, tracked.prefs, metric, tracked.sessionID())
	}
	return nil, ErrUnsupportedIPMethod
}

func (c *Connector) recover(ctx context.Context, modem internetModem) error {
	defer c.lockRoutes()()
	modemID := modem.id()
	profileID := modem.profileID()
	prefs := c.savedPreference(ctx, modem)
	current, err := currentBearer(ctx, modem)
	if err != nil {
		return err
	}
	if current.bearer == nil {
		return c.cleanupStaleConnectionState(ctx, modemID)
	}
	if !current.connected {
		var staleInterfaces []string
		if interfaceName, err := current.bearer.Interface(ctx); err == nil {
			staleInterfaces = append(staleInterfaces, interfaceName)
		}
		if err := c.cleanupStaleConnectionState(ctx, modemID, staleInterfaces...); err != nil {
			return err
		}
		return nil
	}

	tracked, _, ok, err := c.recoverConnectedBearer(ctx, modem, current.bearer, prefs)
	if err != nil {
		return err
	}
	if !ok {
		return ErrUnsupportedIPMethod
	}
	tracked.prefs = preferencesWithDefaultAPNCredentials(modem, tracked.prefs)
	tracked.profileID = profileID
	if err := c.syncProxyPreference(ctx, modemID, tracked.interfaceName, tracked.connectionDNS(), tracked.prefs); err != nil {
		return err
	}
	c.adoptSystemDNS(ctx, modemID, tracked)
	c.setConnectionAndPreference(modemID, tracked, tracked.prefs)
	return nil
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
	lock := c.modemLock(access.id())
	if err := lock.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer lock.Release(1)
	if target != modem.SIMIdentity() || target.ICCID != "" && !modem.MatchesSIMActivation(target) {
		return nil, mmodem.ErrSIMChanged
	}
	if err := c.rejectAirplaneMode(ctx, modem); err != nil {
		return nil, err
	}
	if modem.PrimaryPortType() == wwanmodem.PortQMI && c.qmapEnabledFor(modem.EquipmentIdentifier) {
		return c.connectQMAPLocked(ctx, modem, prefs)
	}
	return c.connect(ctx, access, prefs, connectPersistent)
}

type connectionMode uint8

const (
	connectPersistent connectionMode = iota
	connectTemporary
)

func (c *Connector) connect(ctx context.Context, modem internetModem, prefs Preferences, mode connectionMode) (result *Connection, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	prefs, err := validatedPreferences(prefs)
	if err != nil {
		return nil, err
	}
	profileID := modem.profileID()
	prefs = c.connectionPreferences(ctx, modem, profileID, prefs)
	if profileID == "" && prefs.requiresProfile() {
		return nil, ErrProfileIDRequired
	}
	modemID := modem.id()
	if err := c.bindQualcomm410Generation(modemID, modem.generation()); err != nil {
		return nil, err
	}
	if err := c.disconnect(ctx, modem, false); err != nil {
		return nil, fmt.Errorf("disconnect previous bearer: %w", err)
	}
	if c.qualcomm410SelectedFor(modemID) {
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
	prefs = bearerPreferences(ctx, bearer, prefs)

	defer c.lockRoutes()()
	var tracked trackedConnection
	networkConfigured := false
	defer func() {
		if resultErr == nil {
			return
		}
		// The bearer belongs to this operation even if setup timed out.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
		defer cancel()
		if networkConfigured {
			cleanupErr := c.cleanupTracked(cleanupCtx, modemID, tracked)
			if cleanupErr == nil {
				cleanupErr = c.syncCleanedUpDefaultRouteState(cleanupCtx, tracked)
			}
			resultErr = errors.Join(resultErr, cleanupErr)
		}
		resultErr = errors.Join(resultErr, bearer.Disconnect(cleanupCtx))
	}()
	networkPrefs := prefs
	networkPrefs.DefaultRoute = false
	tracked, err = c.configureConnectedBearer(ctx, modemID, bearer, networkPrefs)
	if err != nil {
		return nil, err
	}
	networkConfigured = true
	tracked.bearerPath = bearer.Path()
	tracked.modemGeneration = modem.generation()
	tracked.profileID = profileID
	tracked.prefs = networkPrefs
	c.startConnectionMonitoring(&tracked)
	if prefs.DefaultRoute {
		tracked, err = c.updateTrackedDefaultRoute(ctx, modemID, tracked, true)
		if err != nil {
			return nil, err
		}
	}

	if err := c.syncProxyPreference(ctx, modemID, tracked.interfaceName, tracked.connectionDNS(), prefs); err != nil {
		return nil, err
	}
	if prefs.ProxyEnabled {
		if err := c.persistence.saveProxyStateForModem(ctx, modemID, tracked.interfaceName); err != nil {
			return nil, fmt.Errorf("save proxy state: %w", err)
		}
	}

	connection, err := c.connectionFromBearer(ctx, modemID, bearer, prefs, tracked.routeMetric, tracked.sessionID())
	if err != nil {
		return nil, err
	}
	if modem.profileID() != profileID {
		return nil, mmodem.ErrSIMChanged
	}
	if mode != connectTemporary {
		if err := c.saveInternetPreferences(ctx, profileID, prefs); err != nil {
			return nil, fmt.Errorf("save internet preferences: %w", err)
		}
	}
	if mode == connectTemporary {
		c.mu.Lock()
		c.connections[modemID] = tracked
		c.mu.Unlock()
	} else {
		c.setConnectionAndPreference(modemID, tracked, prefs)
	}
	c.completeQualcomm410ConnectLocked(modemID)
	if prefs.DefaultRoute {
		c.configureDefaultRouteDNS(ctx, modemID, tracked)
	}

	return connection, nil
}

func (c *Connector) Disconnect(ctx context.Context, modem *mmodem.Modem) error {
	if modem == nil {
		return ErrModemRequired
	}
	access := modemAccess{modem: modem}
	unlock, lockErr := c.acquireModem(ctx, access.id())
	if lockErr != nil {
		return lockErr
	}
	defer unlock()

	airplaneMode, err := c.airplaneModeEnabled(ctx, modem)
	if err != nil {
		return err
	}
	if airplaneMode {
		return c.clearAlwaysOnState(ctx, access)
	}
	if c.qmapConnectionFor(access.id(), access.generation(), access.profileID()) != nil {
		return errors.Join(c.clearAlwaysOnState(ctx, access), c.disconnectQMAPLocked(ctx, modem))
	}
	return c.disconnect(ctx, access, true)
}

func (c *Connector) Restore(ctx context.Context, modem *mmodem.Modem) error {
	access := modemAccess{modem: modem}
	unlock, lockErr := c.acquireModem(ctx, access.id())
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	var err error
	if c.qmapConnection(modem) != nil {
		err = c.disconnectQMAPLocked(ctx, modem)
	} else {
		err = c.disconnect(ctx, access, false)
	}
	c.deleteConnectionAndPreference(access.id())
	return err
}

func (c *Connector) disconnect(ctx context.Context, modem internetModem, clearAlwaysOn bool) error {
	defer c.lockRoutes()()
	modemID := modem.id()
	var result error
	if clearAlwaysOn {
		result = errors.Join(result, c.clearAlwaysOnState(ctx, modem))
	}

	if tracked, ok := c.connection(modemID); ok {
		err := c.cleanupTracked(ctx, modemID, tracked)
		if err == nil {
			err = c.syncCleanedUpDefaultRouteState(ctx, tracked)
		}
		if tracked.modemGeneration == modem.generation() {
			err = errors.Join(err, modem.disconnectBearer(ctx, tracked.bearerPath))
		}
		err = errors.Join(err, restoreStaleDefaultRouteStatesWithStore(ctx, c.persistence, routeStateRestoreTarget{modemID: modemID}, c.routeOperationSet()))
		c.deleteConnection(modemID)
		err = errors.Join(result, err)
		if err != nil {
			return fmt.Errorf("disconnect bearer: %w", err)
		}
		return nil
	}

	current, err := currentBearer(ctx, modem)
	if err != nil {
		err = errors.Join(result, err)
		return fmt.Errorf("disconnect bearer: %w", err)
	}
	if !current.connected {
		if current.bearer == nil {
			err := errors.Join(result, c.cleanupStaleConnectionState(ctx, modemID))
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
		err = errors.Join(result, c.cleanupStaleConnectionState(ctx, modemID, interfaceName))
		if err != nil {
			return fmt.Errorf("disconnect bearer: %w", err)
		}
		return nil
	}
	bearer := current.bearer
	prefs := recoverPreferences(ctx, bearer, c.savedPreference(ctx, modem))
	interfaceName, interfaceErr := bearer.Interface(ctx)
	err = c.cleanupConnectedBearer(ctx, modem, bearer, prefs)
	if err == nil && interfaceErr == nil {
		err = c.persistence.deleteRouteState(ctx, interfaceName)
	}
	if interfaceErr == nil {
		err = errors.Join(err, c.cleanupProxy(ctx, modemID, interfaceName))
	} else {
		err = errors.Join(err, c.cleanupProxyForModem(ctx, modemID))
	}
	err = errors.Join(err, bearer.Disconnect(ctx))
	err = errors.Join(err, restoreStaleDefaultRouteStatesWithStore(ctx, c.persistence, routeStateRestoreTarget{modemID: modemID}, c.routeOperationSet()))
	err = errors.Join(result, err)
	if err != nil {
		return fmt.Errorf("disconnect bearer: %w", err)
	}
	return nil
}

func (c *Connector) cleanupTracked(ctx context.Context, modemID string, tracked trackedConnection) error {
	tracked.diagnostics.retire()
	err := c.cleanupProxy(ctx, modemID, tracked.interfaceName)
	cleanup := tracked
	if !tracked.prefs.DefaultRoute {
		cleanup.routeChanges = nil
	}
	var cleanupErr error
	if cleanup.qualcomm410InterfaceState.restoreIPv6 {
		cleanupErr = cleanupQualcomm410Applied(ctx, c.persistence, cleanup, systemQualcomm410NetworkOperations())
	} else {
		cleanupErr = cleanupAppliedWithRouteOps(ctx, c.persistence, cleanup, c.routeOperationSet())
	}
	if cleanupErr == nil {
		cleanupErr = c.persistence.deleteRouteState(ctx, tracked.interfaceName)
	}
	err = errors.Join(err, cleanupErr)
	return err
}

func (c *Connector) syncDefaultRouteTakeover(ctx context.Context, modemID string, tracked *trackedConnection) error {
	if tracked == nil || len(tracked.routeChanges) == 0 {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	affected := make(map[string]struct{})
	owners := c.routeOwnersLocked()

	for _, change := range tracked.routeChanges {
		ownerID, owner, ok := routeChangeOwner(owners, change)
		if !ok {
			continue
		}
		updated := demoteTrackedRoute(&owner, change)
		if !updated {
			continue
		}
		owners[ownerID] = owner
		affected[ownerID] = struct{}{}
	}
	if len(affected) == 0 {
		return nil
	}

	if err := c.persistence.putRouteStateForModem(ctx, modemID, tracked.interfaceName, tracked.routes, tracked.routeChanges); err != nil {
		return fmt.Errorf("save takeover route state: %w", err)
	}
	for ownerID := range affected {
		owner := owners[ownerID]
		if err := c.saveInternetPreferences(ctx, owner.profileID, owner.prefs); err != nil {
			return fmt.Errorf("save demoted internet preferences for %s: %w", ownerID, err)
		}
	}

	for ownerID := range affected {
		owner := owners[ownerID]
		c.setRouteOwnerLocked(ownerID, owner)
		c.preferences[ownerID] = owner.prefs
	}
	return nil
}

func (c *Connector) syncDefaultRouteRestore(ctx context.Context, changes []defaultRouteChange) error {
	if len(changes) == 0 {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	affected := make(map[string]trackedConnection)
	owners := c.routeOwnersLocked()

	for i := len(changes) - 1; i >= 0; i-- {
		change := changes[i]
		ownerID, owner, ok := restoredRouteOwner(owners, change)
		if !ok {
			continue
		}
		updated := restoreTrackedRoute(&owner, change)
		if !updated {
			continue
		}
		owners[ownerID] = owner
		affected[ownerID] = owner
	}
	if len(affected) == 0 {
		return nil
	}

	var result error
	for ownerID, owner := range affected {
		c.setRouteOwnerLocked(ownerID, owner)
		c.preferences[ownerID] = owner.prefs
		result = errors.Join(result, c.saveInternetPreferences(ctx, owner.profileID, owner.prefs))
	}
	return result
}

func (c *Connector) syncCleanedUpDefaultRouteState(ctx context.Context, tracked trackedConnection) error {
	var err error
	if tracked.prefs.DefaultRoute {
		err = c.syncDefaultRouteRestore(ctx, tracked.routeChanges)
	} else {
		err = c.syncDefaultRouteRemoval(ctx, tracked)
	}
	if err == nil {
		c.releaseSystemDNS(ctx, tracked.interfaceName)
	}
	return err
}

func (c *Connector) syncDefaultRouteRemoval(ctx context.Context, removed trackedConnection) error {
	if len(removed.routes) == 0 {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	affected := make(map[string]trackedConnection)
	for ownerID, owner := range c.routeOwnersLocked() {
		if owner.interfaceName == removed.interfaceName {
			continue
		}
		nextChanges, changed := defaultRouteChangesAfterRemoval(owner.routeChanges, removed)
		if !changed {
			continue
		}
		owner.routeChanges = nextChanges
		affected[ownerID] = owner
	}
	if len(affected) == 0 {
		return nil
	}

	for ownerID, owner := range affected {
		if len(owner.routeChanges) > 0 {
			if err := c.persistence.putRouteStateForModem(ctx, ownerID, owner.interfaceName, owner.routes, owner.routeChanges); err != nil {
				return fmt.Errorf("save inherited route state for %s: %w", owner.interfaceName, err)
			}
		} else if err := c.persistence.deleteRouteState(ctx, owner.interfaceName); err != nil {
			return fmt.Errorf("delete empty route state for %s: %w", owner.interfaceName, err)
		}
	}
	for ownerID, owner := range affected {
		c.setRouteOwnerLocked(ownerID, owner)
	}
	return nil
}

func (c *Connector) routeOwnersLocked() map[string]trackedConnection {
	owners := make(map[string]trackedConnection, len(c.connections)+len(c.qmapConnections))
	for modemID, tracked := range c.connections {
		owners[modemID] = cloneTrackedConnection(tracked)
	}
	for modemID, connection := range c.qmapConnections {
		if connection == nil {
			continue
		}
		if _, exists := owners[modemID]; exists {
			continue
		}
		owners[modemID] = cloneTrackedConnection(connection.tracked)
	}
	return owners
}

func (c *Connector) setRouteOwnerLocked(modemID string, tracked trackedConnection) {
	if _, exists := c.connections[modemID]; exists {
		c.connections[modemID] = tracked
		return
	}
	connection := c.qmapConnections[modemID]
	if connection == nil {
		return
	}
	updated := cloneQMAPConnection(connection)
	updated.tracked = tracked
	c.qmapConnections[modemID] = updated
}

func defaultRouteChangesAfterRemoval(changes []defaultRouteChange, removed trackedConnection) ([]defaultRouteChange, bool) {
	var next []defaultRouteChange
	changed := false
	inherited := false
	for _, change := range changes {
		if routeRemoved(change.Replacement, removed.routes) {
			changed = true
			if !inherited {
				next = append(next, removed.routeChanges...)
				inherited = true
			}
			continue
		}
		next = append(next, change)
	}
	return next, changed
}

func routeRemoved(route netlink.DefaultRoute, removed []netlink.DefaultRoute) bool {
	return slices.ContainsFunc(removed, func(candidate netlink.DefaultRoute) bool {
		return sameDefaultRoute(route, candidate)
	})
}

func routeChangeOwner(connections map[string]trackedConnection, change defaultRouteChange) (string, trackedConnection, bool) {
	for modemID, tracked := range connections {
		for _, route := range tracked.routes {
			if sameDefaultRoute(route, change.Original) {
				return modemID, tracked, true
			}
		}
	}
	return "", trackedConnection{}, false
}

func restoredRouteOwner(connections map[string]trackedConnection, change defaultRouteChange) (string, trackedConnection, bool) {
	for modemID, tracked := range connections {
		for _, route := range tracked.routes {
			if sameDefaultRoute(route, change.Replacement) {
				return modemID, tracked, true
			}
		}
	}
	return "", trackedConnection{}, false
}

func demoteTrackedRoute(tracked *trackedConnection, change defaultRouteChange) bool {
	updated := false
	for i, route := range tracked.routes {
		if !sameDefaultRoute(route, change.Original) {
			continue
		}
		tracked.routes[i] = change.Replacement
		updated = true
	}
	if !updated {
		return false
	}
	state := routeStateFromRoutes(tracked.routes, tracked.interfaceName)
	tracked.routeMetric = state.Metric
	tracked.prefs.DefaultRoute = state.DefaultRoute
	return true
}

func restoreTrackedRoute(tracked *trackedConnection, change defaultRouteChange) bool {
	updated := false
	for i, route := range tracked.routes {
		if !sameDefaultRoute(route, change.Replacement) {
			continue
		}
		tracked.routes[i] = change.Original
		updated = true
	}
	if !updated {
		return false
	}
	state := routeStateFromRoutes(tracked.routes, tracked.interfaceName)
	tracked.routeMetric = state.Metric
	tracked.prefs.DefaultRoute = state.DefaultRoute
	return true
}

func (c *Connector) preference(modemID string) Preferences {
	c.mu.Lock()
	defer c.mu.Unlock()

	if prefs, ok := c.preferences[modemID]; ok {
		return normalizePreferences(prefs)
	}
	return Preferences{}
}

func (c *Connector) savedPreference(ctx context.Context, modem internetModem) Preferences {
	return c.preferenceForProfile(ctx, modem.id(), modem.profileID())
}

func (c *Connector) preferenceForProfile(ctx context.Context, modemID, profileID string) Preferences {
	c.mu.Lock()
	prefs := normalizePreferences(c.preferences[modemID])
	owner, known := c.preferenceProfiles[modemID]
	c.mu.Unlock()
	if known && owner != profileID {
		prefs = Preferences{}
	}
	if profileID == "" {
		return prefs
	}
	saved, ok, err := c.loadInternetPreferences(ctx, profileID)
	if err != nil || !ok {
		return prefs
	}
	return saved
}

func (c *Connector) clearAlwaysOnState(ctx context.Context, modem internetModem) error {
	modemID := modem.id()
	profileID := modem.profileID()
	prefs := c.preferenceForProfile(ctx, modemID, profileID)
	prefs.AlwaysOn = false
	if err := c.saveInternetPreferences(ctx, profileID, prefs); err != nil {
		return fmt.Errorf("clear always on state: %w", err)
	}
	c.setAlwaysOnPreferenceInMemory(modemID, profileID, prefs)
	return nil
}

func (c *Connector) setAlwaysOnPreferenceInMemory(modemID, profileID string, prefs Preferences) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if tracked, ok := c.connections[modemID]; ok && tracked.profileID == profileID {
		tracked.prefs.AlwaysOn = false
		c.connections[modemID] = tracked
	}
	if connection := c.qmapConnections[modemID]; connection != nil && connection.tracked.profileID == profileID {
		updated := cloneQMAPConnection(connection)
		updated.tracked.prefs.AlwaysOn = false
		c.qmapConnections[modemID] = updated
	}
	if hasInternetPreference(prefs) {
		if c.preferences == nil {
			c.preferences = make(map[string]Preferences)
		}
		if c.preferenceProfiles == nil {
			c.preferenceProfiles = make(map[string]string)
		}
		c.preferenceProfiles[modemID] = profileID
		c.preferences[modemID] = normalizePreferences(prefs)
	} else {
		delete(c.preferences, modemID)
		delete(c.preferenceProfiles, modemID)
	}
}

func (c *Connector) modemLock(modemID string) *semaphore.Weighted {
	modemID = strings.TrimSpace(modemID)
	c.operationMu.Lock()
	defer c.operationMu.Unlock()
	lock := c.operations[modemID]
	if lock == nil {
		lock = semaphore.NewWeighted(1)
		c.operations[modemID] = lock
	}
	return lock
}

// acquireModem lets canceled requests leave the operation queue without
// starting hardware work or spawning a goroutine solely to wait for a lock.
func (c *Connector) acquireModem(ctx context.Context, modemID string) (func(), error) {
	lock := c.modemLock(modemID)
	if err := lock.Acquire(ctx, 1); err != nil {
		return nil, fmt.Errorf("wait for modem operation: %w", err)
	}
	return func() { lock.Release(1) }, nil
}

func (c *Connector) lockModem(modemID string) func() {
	lock := c.modemLock(modemID)
	// Background acquisition cannot be canceled.
	_ = lock.Acquire(context.Background(), 1)
	return func() { lock.Release(1) }
}

// lockRoutes protects host-wide route changes and their tracked ownership.
// Callers acquire the modem lock first and never hold this lock across PDN setup.
func (c *Connector) lockRoutes() func() {
	c.routeMu.Lock()
	return c.routeMu.Unlock
}

func (c *Connector) connection(modemID string) (trackedConnection, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	tracked, ok := c.connections[modemID]
	return tracked, ok
}

func (c *Connector) setConnectionAndPreference(modemID string, tracked trackedConnection, prefs Preferences) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if previous := c.connections[modemID]; previous.diagnostics != tracked.diagnostics {
		previous.diagnostics.retire()
	}
	c.connections[modemID] = tracked
	if c.preferenceProfiles == nil {
		c.preferenceProfiles = make(map[string]string)
	}
	c.preferenceProfiles[modemID] = tracked.profileID
	c.preferences[modemID] = normalizePreferences(prefs)
}

func (c *Connector) deleteConnection(modemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.connections[modemID].diagnostics.retire()
	delete(c.connections, modemID)
}

func (c *Connector) setPreference(modemID string, prefs Preferences) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.preferences[modemID] = normalizePreferences(prefs)
}

func (c *Connector) deleteConnectionAndPreference(modemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.connections[modemID].diagnostics.retire()
	delete(c.connections, modemID)
	delete(c.preferences, modemID)
	delete(c.preferenceProfiles, modemID)
}

func (c *Connector) proxyInstance() *Proxy {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.proxy
}

func normalizePreferences(prefs Preferences) Preferences {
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
	return p.AlwaysOn || len(p.CustomDNS) > 0
}

func hasInternetPreference(prefs Preferences) bool {
	prefs = normalizePreferences(prefs)
	return prefs.APN != "" ||
		(prefs.IPType != "" && prefs.IPType != "ipv4v6") ||
		prefs.APNUsername != "" ||
		prefs.APNPassword != "" ||
		prefs.APNAuth != "" ||
		len(prefs.CustomDNS) != 0 ||
		prefs.DefaultRoute ||
		prefs.ProxyEnabled
}

func (c *Connector) connectionFromBearer(ctx context.Context, modemID string, bearer *mmodem.Bearer, prefs Preferences, metric int, sessionID string) (*Connection, error) {
	connection, err := connectionFromBearer(ctx, bearer, prefs, metric)
	if err != nil {
		return nil, err
	}
	if connection.Status == StatusConnected {
		connection.SessionID = sessionID
	}
	if proxy := c.proxyInstance(); proxy != nil && strings.TrimSpace(connection.InterfaceName) != "" {
		connection.Proxy = proxy.Status(modemID)
	}
	return connection, nil
}

func (c *Connector) syncProxyPreference(ctx context.Context, modemID string, interfaceName string, dns []string, prefs Preferences) error {
	proxy := c.proxyInstance()
	if proxy == nil {
		if prefs.ProxyEnabled {
			return ErrProxyNotConfigured
		}
		return nil
	}
	if !prefs.ProxyEnabled {
		return c.cleanupProxy(ctx, modemID, interfaceName)
	}
	_, err := proxy.Register(ProxyBinding{Username: modemID, InterfaceName: interfaceName, DNS: dns})
	return err
}

func (c *Connector) cleanupProxy(ctx context.Context, modemID string, interfaceName string) error {
	err := c.persistence.deleteProxyState(ctx, interfaceName)
	if proxy := c.proxyInstance(); proxy != nil {
		err = errors.Join(err, proxy.Unregister(modemID))
	}
	return err
}

func (c *Connector) cleanupProxyInterfaces(ctx context.Context, modemID string, interfaceNames []string) error {
	var result error
	for _, interfaceName := range interfaceNames {
		result = errors.Join(result, c.cleanupProxy(ctx, modemID, interfaceName))
	}
	return result
}

func (c *Connector) cleanupProxyForModem(ctx context.Context, modemID string) error {
	interfaceNames, err := c.persistence.proxyInterfacesForModem(ctx, modemID)
	if err != nil {
		return err
	}
	err = c.cleanupProxyInterfaces(ctx, modemID, interfaceNames)
	if proxy := c.proxyInstance(); proxy != nil {
		err = errors.Join(err, proxy.Unregister(modemID))
	}
	return err
}

func (c *Connector) cleanupStaleConnectionState(ctx context.Context, modemID string, interfaceNames ...string) error {
	err := c.cleanupProxyInterfaces(ctx, modemID, interfaceNames)
	err = errors.Join(err, c.cleanupProxyForModem(ctx, modemID))
	routeErr := restoreStaleDefaultRouteStatesWithStore(ctx, c.persistence, routeStateRestoreTarget{modemID: modemID, interfaceNames: interfaceNames}, c.routeOperationSet())
	if routeErr == nil {
		c.releaseModemSystemDNS(ctx, modemID)
	}
	err = errors.Join(err, routeErr)
	for _, interfaceName := range interfaceNames {
		if strings.TrimSpace(interfaceName) == "" {
			continue
		}
		err = errors.Join(err, netlink.FlushAddresses(interfaceName))
	}
	return err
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
	if c.qualcomm410SelectedFor(modem.id()) {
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
	defer c.lockRoutes()()
	interfaceNames, err := c.deleteDisconnectedBearers(ctx, modem)
	err = errors.Join(err, c.cleanupStaleConnectionState(ctx, modem.id(), interfaceNames...))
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

// connectionPreferences uses only the current profile's successful preferences
// before falling back to the APN database, on both normal and QMAP data paths.
func (c *Connector) connectionPreferences(ctx context.Context, modem internetModem, profileID string, prefs Preferences) Preferences {
	if prefs.APN == "" || prefs.CustomDNS == nil {
		remembered := c.preferenceForProfile(ctx, modem.id(), profileID)
		if prefs.APN == "" {
			prefs.APN = apnForModem(modem, "", "", remembered.APN)
			if remembered.APN != "" && prefs.APNUsername == "" && prefs.APNPassword == "" && prefs.APNAuth == "" {
				prefs.APNUsername = remembered.APNUsername
				prefs.APNPassword = remembered.APNPassword
				prefs.APNAuth = remembered.APNAuth
			}
		}
		if prefs.CustomDNS == nil {
			prefs.CustomDNS = remembered.CustomDNS
		}
	}
	return preferencesWithDefaultAPNCredentials(modem, prefs)
}
