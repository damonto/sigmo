package internet

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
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
	mu      sync.Mutex
	modems  map[string]*modemState
	routeMu sync.Mutex
	// Queueing an operation must not wait on state or route persistence.
	operationMu        sync.Mutex
	operations         map[string]*semaphore.Weighted
	proxy              *Proxy
	state              *storage.Store
	persistence        connectionStateStore
	networkPreferences *networkprefs.Store
	routes             defaultRouteOps
	systemDNS          systemDNSResolver
	qmap               qmapOps
	dualWake           chan struct{}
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

func NewConnector(cfg ConnectorConfig) (*Connector, error) {
	if cfg.State == nil {
		return nil, errors.New("storage is required")
	}
	connector := &Connector{
		modems:             make(map[string]*modemState),
		operations:         make(map[string]*semaphore.Weighted),
		alwaysOnRestore:    make(chan *mmodem.Modem, 16),
		proxy:              cfg.Proxy,
		state:              cfg.State,
		persistence:        dbConnectionState{store: cfg.State},
		networkPreferences: cfg.NetworkPreferences,
		routes:             defaultRouteOperations(),
		systemDNS:          resolvedDNS{},
		qmap:               defaultQMAPOps(),
		dualWake:           make(chan struct{}, 1),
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
	result := errors.Join(c.recoverECMP(ctx), c.recoverDefaultRoutes(ctx), c.recoverSystemDNS(ctx))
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
		// Live QMAP sessions already own their muxes and host state.
		if c.qmapConnection(modem) == nil {
			err = errors.Join(c.recoverDualMuxes(ctx, modem), c.recover(ctx, access))
		}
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
	result, err := c.currentModemLocked(ctx, access)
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
			staleInterfaces = append(staleInterfaces, tracked.interfaceName)
			c.deleteConnection(modemID)
		} else {
			bearer, err := modem.bearer(ctx, tracked.bearerPath)
			if err == nil {
				connected, err := bearer.Connected(ctx)
				if err == nil {
					if !connected {
						err := c.cleanupTracked(ctx, modemID, tracked)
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
					c.storeBearerAndPreferences(modemID, tracked)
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
		c.storeBearerAndPreferences(modemID, tracked)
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
	c.storeBearerAndPreferences(modemID, tracked)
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
	result, err := c.connectLocked(ctx, access, target, prefs, connectPersistent)
	c.describeDualDial(access, result)
	return result, err
}

func (c *Connector) connectLocked(ctx context.Context, access modemAccess, target mmodem.SIMIdentity, prefs Preferences, mode connectionMode) (*Connection, error) {
	if current := c.qmapConnection(access.modem); current != nil && (current.dual != nil || prefs.DualDialEnabled) {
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
	if access.modem.PrimaryPortType() == wwanmodem.PortQMI && (prefs.DualDialEnabled || c.qmapEnabledFor(access.id())) {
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
	setup.bearer = bearer
	setup.prefs = bearerPreferences(ctx, bearer, setup.prefs)
	return c.activateConnection(ctx, setup)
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
	proxyErr := c.cleanupProxy(ctx, modemID, tracked.interfaceName)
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
	// Route ownership and DNS depend on network cleanup, independently of
	// whether the proxy binding was successfully removed.
	if cleanupErr == nil {
		cleanupErr = c.syncCleanedUpDefaultRouteState(ctx, tracked)
	}
	return errors.Join(proxyErr, cleanupErr)
}

func (c *Connector) modemLock(modemID string) *semaphore.Weighted {
	modemID = strings.TrimSpace(modemID)
	c.operationMu.Lock()
	defer c.operationMu.Unlock()
	if c.operations == nil {
		c.operations = make(map[string]*semaphore.Weighted)
	}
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

func (c *Connector) proxyInstance() *Proxy {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.proxy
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
