package ims

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	imsgo "github.com/damonto/ims-go"
	"github.com/damonto/ims-go/ims/registration"
	"github.com/damonto/ims-go/lte"
	"github.com/damonto/ims-go/wfcsetup"
	pinternet "github.com/damonto/sigmo/internal/pkg/internet"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	wwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
)

var retryDelays = []time.Duration{
	30 * time.Second,
	60 * time.Second,
	120 * time.Second,
	240 * time.Second,
	300 * time.Second,
	600 * time.Second,
}

const (
	terminalVendor          = "Google"
	terminalModel           = "Pixel 8 Pro"
	terminalSoftwareVersion = "15/AP3A.240905.015"
	voLTERestoreTimeout     = 5 * time.Second
	imsConnectTimeout       = 2 * time.Minute
)

var (
	voLTEResetDelay           = time.Second
	packetServicePollInterval = time.Second
	packetServiceWaitTimeout  = time.Minute
	internetRestoreInterval   = 2 * time.Second
	internetRestoreTimeout    = time.Minute
)

type managedVoLTEDevice interface {
	Close() error
	VoLTEStatus(ctx context.Context) (wwan.VoLTEStatus, error)
	PacketServiceStatus(ctx context.Context) (wwan.PacketServiceStatus, error)
	IMSProfile(ctx context.Context) (wwan.IMSProfile, error)
	IMSSTestMode(ctx context.Context) (bool, error)
	SetIMSSTestMode(ctx context.Context, enabled bool) error
	SetAirplaneMode(ctx context.Context, enabled bool) error
}

type voLTEDevice struct {
	mmodem.Device
	modem *mmodem.Modem
}

func (d *voLTEDevice) Close() error {
	// The modem generation owns the shared control session. Managed VoLTE
	// operations only borrow it, so their local cleanup must not tear it down.
	return nil
}

func (d *voLTEDevice) SetAirplaneMode(ctx context.Context, enabled bool) error {
	return d.modem.SetAirplaneMode(ctx, enabled)
}

type internetRestorer interface {
	Current(ctx context.Context, modem *mmodem.Modem) (*pinternet.Connection, error)
	ConnectForSIM(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity, prefs pinternet.Preferences) (*pinternet.Connection, error)
	Restore(ctx context.Context, modem *mmodem.Modem) error
	SetQMAPEnabled(ctx context.Context, modem *mmodem.Modem, enabled bool) error
	SelectQualcomm410Mode(modem *mmodem.Modem) error
	SetQualcomm410Enabled(ctx context.Context, modem *mmodem.Modem, enabled bool) error
	InvalidateModem(ctx context.Context, modem *mmodem.Modem) error
}

type connectAttempt struct {
	sessionID         uint64
	target            mmodem.SIMIdentity
	imsProfile        wwan.IMSProfile
	registrationGroup *registration.Group
	wfcRecheck        bool
}

type managedVoLTEOps struct {
	onPacketServiceWait func()
	openDevice          func(*mmodem.Modem) (managedVoLTEDevice, error)
}

func defaultManagedVoLTEOps() managedVoLTEOps {
	return managedVoLTEOps{openDevice: openManagedVoLTEDevice}
}

func (ops managedVoLTEOps) withDefaults() managedVoLTEOps {
	if ops.openDevice == nil {
		ops.openDevice = openManagedVoLTEDevice
	}
	return ops
}

func openManagedVoLTEDevice(modem *mmodem.Modem) (managedVoLTEDevice, error) {
	device, err := mmodem.OpenVoLTEDevice(modem)
	if err != nil {
		return nil, err
	}
	return &voLTEDevice{Device: device, modem: modem}, nil
}

func (c *coordinator) startEnabled(ctx context.Context, registry *mmodem.Registry) error {
	modems, err := registry.Modems(ctx)
	if err != nil {
		return fmt.Errorf("list modems: %w", err)
	}
	for _, modem := range modems {
		c.startIfEnabled(ctx, modem)
	}
	return nil
}

func (c *coordinator) startIfEnabled(ctx context.Context, modem *mmodem.Modem) {
	target := modem.SIMIdentity()
	if target.ICCID == "" {
		return
	}
	profileID := target.ICCID
	if c.access == AccessWiFiCalling {
		settings, err := c.wifiCallingSettingsForProfile(ctx, modem, profileID)
		if err != nil {
			slog.Warn("read Wi-Fi Calling settings", "imei", modem.EquipmentIdentifier, "error", err)
			return
		}
		if !settings.Enabled {
			return
		}
		c.start(ctx, modem, profileID)
		return
	}
	airplaneMode, err := c.airplaneModeEnabled(ctx, modem)
	if err != nil {
		slog.Warn("read airplane mode before VoLTE start", "imei", modem.EquipmentIdentifier, "error", err)
		return
	}
	if airplaneMode {
		slog.Debug("skip VoLTE start in airplane mode", "imei", modem.EquipmentIdentifier)
		return
	}

	settings, err := c.voLTESettingsForProfile(ctx, modem, profileID)
	if err != nil {
		slog.Warn("read VoLTE settings", "imei", modem.EquipmentIdentifier, "error", err)
		return
	}
	if !modem.MatchesSIMActivation(target) {
		return
	}
	if c.internet != nil && settings.DataPath != DataPathMBIM {
		// The outgoing profile can leave a modem-wide Internet data path active.
		// Release paths the incoming profile does not use.
		if !settings.Enabled || settings.DataPath != DataPathQMAP {
			if err := c.internet.SetQMAPEnabled(ctx, modem, false); err != nil {
				slog.Warn("restore non-QMAP Internet mode", "imei", modem.EquipmentIdentifier, "error", err)
			}
		}
		if !settings.Enabled || settings.DataPath != DataPathQualcomm410 {
			if err := c.internet.SetQualcomm410Enabled(ctx, modem, false); err != nil {
				slog.Warn("restore normal Internet mode after Qualcomm 410", "imei", modem.EquipmentIdentifier, "error", err)
			}
		}
	}
	if settings.Enabled {
		c.start(ctx, modem, profileID)
		return
	}
	if err := c.restoreLegacyInternet(ctx, modem); err != nil {
		slog.Warn("restore suspended Internet", "imei", modem.EquipmentIdentifier, "error", err)
	}
}

func (c *coordinator) airplaneModeEnabled(ctx context.Context, modem *mmodem.Modem) (bool, error) {
	if modem == nil {
		return false, nil
	}
	if c.networkPreferences != nil {
		enabled, ok, err := c.networkPreferences.SavedAirplaneMode(ctx, modem.EquipmentIdentifier)
		if err != nil {
			return false, fmt.Errorf("read saved airplane mode: %w", err)
		}
		if ok && enabled {
			return true, nil
		}
	}
	snapshot := modem.Snapshot()
	if snapshot.StatusKnown {
		return snapshot.AirplaneMode(), nil
	}
	enabled, err := modem.AirplaneMode(ctx)
	if errors.Is(err, wwanmodem.ErrNotSupported) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read modem airplane mode: %w", err)
	}
	return enabled, nil
}

func (c *coordinator) start(ctx context.Context, modem *mmodem.Modem, profileID string) {
	if modem == nil || strings.TrimSpace(modem.EquipmentIdentifier) == "" {
		return
	}
	modemID := modem.EquipmentIdentifier
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return
	}
	if c.airplaneSuspended[modemID] {
		if c.deferredStarts == nil {
			c.deferredStarts = make(map[string]deferredSessionStart)
		}
		c.deferredStarts[modemID] = deferredSessionStart{modem: modem, profileID: profileID}
		c.mu.Unlock()
		return
	}
	delete(c.deferredStarts, modemID)
	if current := c.sessions[modemID]; current != nil {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	c.nextSessionID++
	sessionID := c.nextSessionID
	session := &sessionState{
		id:           sessionID,
		modem:        modem,
		cancel:       cancel,
		done:         done,
		reconnect:    make(chan struct{}, 1),
		phase:        sessionPhaseConnecting,
		deviceKey:    modem.Path(),
		generation:   modem.Generation(),
		profileID:    profileID,
		numberTarget: modem.Snapshot().SIMIdentity,
		calls:        make(map[string]*voiceCallState),
	}
	c.sessions[modemID] = session
	c.mu.Unlock()
	go func() {
		defer close(done)
		session.closeErr = c.connectLoop(ctx, session)
	}()
}

func (c *coordinator) beginAirplaneModeChange(modemID string, shouldSuspend bool) {
	modemID = strings.TrimSpace(modemID)
	if modemID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !shouldSuspend && !c.airplaneSuspended[modemID] {
		return
	}
	if c.airplaneSuspended == nil {
		c.airplaneSuspended = make(map[string]bool)
	}
	c.airplaneSuspended[modemID] = true
	// A new transition supersedes a start deferred by an older modem generation.
	delete(c.deferredStarts, modemID)
}

func (c *coordinator) endAirplaneModeChange(ctx context.Context, modemID string) {
	modemID = strings.TrimSpace(modemID)
	if modemID == "" {
		return
	}
	c.mu.Lock()
	delete(c.airplaneSuspended, modemID)
	deferred := c.deferredStarts[modemID]
	delete(c.deferredStarts, modemID)
	c.mu.Unlock()
	if deferred.modem != nil {
		c.start(ctx, deferred.modem, deferred.profileID)
	}
}

func (c *coordinator) connectLoop(ctx context.Context, session *sessionState) error {
	modem, sessionID := session.modem, session.id
	modemID := modem.EquipmentIdentifier
	target := session.numberTarget
	if target.ICCID != "" && (target.ICCID != session.profileID || !modem.MatchesSIMActivation(target)) {
		c.markDisconnected(modemID, sessionID, nil)
		return nil
	}
	c.beginProgress(modemID, sessionID)
	var imsProfile wwan.IMSProfile
	if c.access == AccessVoLTE {
		var err error
		ops := c.managedVoLTEOperations()
		ops.onPacketServiceWait = func() {
			c.enterProgress(modemID, sessionID, progressPacket, imsgo.ProgressRunning, 0)
		}
		imsProfile, err = ops.prepare(ctx, modem, c.internet)
		if err != nil {
			c.failProgress(modemID, sessionID, err)
			slog.Warn("prepare VoLTE startup", "imei", modem.EquipmentIdentifier, "error", err)
			c.markDisconnected(modem.EquipmentIdentifier, sessionID, nil)
			return nil
		}
	}
	attempt := connectAttempt{
		sessionID:  sessionID,
		target:     target,
		imsProfile: imsProfile,
	}
	if c.registrationGroups != nil {
		attempt.registrationGroup = c.registrationGroups.Group(modem.EquipmentIdentifier, session.profileID)
	}
	for {
		c.markConnecting(modem.EquipmentIdentifier, sessionID)
		client, err := c.connectWithRetry(ctx, modem, attempt)
		if err != nil {
			c.markDisconnected(modem.EquipmentIdentifier, sessionID, nil)
			return nil
		}
		c.markConnected(modemID, sessionID, client)
		closeErr := c.runClient(ctx, session, client)
		c.finishProgressClient(modemID, sessionID, client)
		if ctx.Err() != nil {
			return closeErr
		}
		if closeErr != nil {
			slog.Warn("close disconnected IMS client", "imei", modem.EquipmentIdentifier, "access", c.access, "error", closeErr)
		}
		c.markConnecting(modem.EquipmentIdentifier, sessionID)
		delay := retryDelays[0]
		c.enterProgress(modemID, sessionID, progressRetry, imsgo.ProgressWaiting, delay)
		slog.Warn("IMS access disconnected", "imei", modem.EquipmentIdentifier, "access", c.routeName(), "retryIn", delay)
		if err := sleep(ctx, delay); err != nil {
			return nil
		}
		c.beginProgress(modemID, sessionID)
	}
}

func (c *coordinator) connectWithRetry(ctx context.Context, modem *mmodem.Modem, attempt connectAttempt) (*imsgo.Client, error) {
	modemID := modem.EquipmentIdentifier
	retry := 0
	for {
		client, err := c.connectOnce(ctx, modem, attempt)
		if err == nil {
			return client, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, mmodem.ErrSIMActivationChanged) || errors.Is(err, mmodem.ErrSIMChanged) {
			return nil, err
		}
		c.recordSessionError(modemID, attempt.sessionID, err)
		c.failProgress(modemID, attempt.sessionID, err)
		if errors.Is(err, ErrUnavailable) {
			slog.Warn("IMS access unavailable", "imei", modem.EquipmentIdentifier, "access", c.routeName(), "error", err)
			return nil, err
		}
		if errors.Is(err, ErrWiFiCallingUnderlayUnavailable) {
			c.markWaitingForUplink(modem.EquipmentIdentifier, attempt.sessionID)
			delay := retryDelays[0]
			c.enterProgress(modemID, attempt.sessionID, progressUplinkWait, imsgo.ProgressWaiting, delay)
			slog.Info("Wi-Fi Calling waiting for uplink", "imei", modem.EquipmentIdentifier, "retryIn", delay, "error", err)
			if err := sleep(ctx, delay); err != nil {
				return nil, err
			}
			c.markConnecting(modemID, attempt.sessionID)
			c.beginProgress(modemID, attempt.sessionID)
			retry = 0
			continue
		}
		setupErr, setupFailed := errors.AsType[*wfcsetup.Error](err)
		if errors.Is(err, wfcsetup.ErrDenied) || (attempt.wfcRecheck && setupFailed) {
			c.updateProgress(modemID, attempt.sessionID, func(p *ConnectionProgress) { p.recordFailure(err) })
			return nil, err
		}
		if errors.Is(err, wfcsetup.ErrUserActionRequired) {
			slog.Warn("Wi-Fi Calling requires carrier websheet", "imei", modem.EquipmentIdentifier, "error", err)
			if err := c.waitForWebsheet(ctx, modem.EquipmentIdentifier, attempt.sessionID); err != nil {
				if errors.Is(err, ErrWebsheetDismissed) {
					slog.Info("Wi-Fi Calling carrier websheet dismissed", "imei", modem.EquipmentIdentifier)
					c.stopAsyncSession(ctx, modem.EquipmentIdentifier, attempt.sessionID)
				}
				return nil, err
			}
			attempt.wfcRecheck = true
			c.beginProgress(modemID, attempt.sessionID)
			retry = 0
			continue
		}
		if retry >= len(retryDelays) {
			if errors.Is(err, wfcsetup.ErrPending) {
				c.updateProgress(modemID, attempt.sessionID, func(p *ConnectionProgress) { p.recordFailure(err) })
			}
			slog.Warn("IMS access connection attempts exhausted", "imei", modem.EquipmentIdentifier, "access", c.routeName(), "error", err)
			return nil, err
		}
		delay := retryDelays[retry]
		if setupFailed && errors.Is(setupErr, wfcsetup.ErrPending) {
			delay = max(delay, setupErr.Result.RetryAfter)
		}
		retry++
		c.enterProgress(modemID, attempt.sessionID, progressRetry, imsgo.ProgressWaiting, delay)
		slog.Warn("IMS access connect", "imei", modem.EquipmentIdentifier, "access", c.routeName(), "retryIn", delay, "error", err)
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
		c.beginProgress(modemID, attempt.sessionID)
	}
}

func (c *coordinator) connectOnce(ctx context.Context, modem *mmodem.Modem, attempt connectAttempt) (*imsgo.Client, error) {
	target := attempt.target
	if target.ICCID == "" {
		target = modem.SIMIdentity()
	}
	if target.ICCID != "" && !modem.MatchesSIMActivation(target) {
		return nil, mmodem.ErrSIMActivationChanged
	}
	modemID := modem.EquipmentIdentifier
	var dataPath DataPath
	wwanConfig := WWANConfig{Access: c.access}
	if c.access == AccessVoLTE {
		c.enterProgress(modemID, attempt.sessionID, progressVoLTEData, imsgo.ProgressRunning, 0)
		port, err := voLTEPort(modem)
		if err != nil {
			return nil, err
		}
		if port.PortType == wwanmodem.PortQMI {
			wwanConfig.QMIProfileIndex = attempt.imsProfile.Index
			settings, err := c.voLTESettingsForProfile(ctx, modem, target.ICCID)
			if err != nil {
				return nil, fmt.Errorf("read VoLTE data path: %w", err)
			}
			dataPath = settings.DataPath
			switch dataPath {
			case DataPathQMAP:
				if c.internet != nil {
					if err := c.internet.SetQMAPEnabled(ctx, modem, true); err != nil {
						return nil, fmt.Errorf("enable QMAP Internet for VoLTE: %w", err)
					}
				}
			case DataPathLegacyBAMDMUX:
				if c.internet != nil {
					if err := c.internet.SetQMAPEnabled(ctx, modem, false); err != nil {
						return nil, fmt.Errorf("restore non-QMAP data format for legacy BAM-DMUX: %w", err)
					}
				}
			case DataPathQualcomm410:
				if c.internet != nil {
					if err := c.internet.SetQualcomm410Enabled(ctx, modem, true); err != nil {
						return nil, fmt.Errorf("enable Qualcomm 410 Internet: %w", err)
					}
				}
			default:
				return nil, fmt.Errorf("unsupported VoLTE data path %q", dataPath)
			}
		}
		if port.PortType == wwanmodem.PortQMI {
			switch dataPath {
			case DataPathQMAP:
				preparedQMAP, err := modemlink.PrepareQMAP(ctx, modem, 2)
				if err != nil {
					return nil, fmt.Errorf("prepare IMS QMAP mux 2: %w", err)
				}
				wwanConfig.MuxDataPort = preparedQMAP.MuxDataPort
				wwanConfig.InterfaceName = preparedQMAP.InterfaceName
			case DataPathLegacyBAMDMUX:
				if err := c.suspendLegacyInternet(ctx, modem, target); err != nil {
					return nil, err
				}
				wwanConfig.LegacyMuxDataPort = qcom.WDSSIOPortA2MuxRMNET0
				wwanConfig.InterfaceName = "wwan0"
			case DataPathQualcomm410:
				wwanConfig.QMIControlPort = mmodem.Qualcomm410IMSQMI
				wwanConfig.InterfaceName = mmodem.Qualcomm410IMSInterface
			}
		}
	}
	if c.access == AccessWiFiCalling {
		c.enterProgress(modemID, attempt.sessionID, progressUplink, imsgo.ProgressRunning, 0)
	}
	cfg, err := c.modemClientConfig(ctx, modem)
	if err != nil {
		return nil, err
	}
	configureQualcomm410IMSPDNType(cfg, dataPath, attempt.imsProfile.PDNType)
	cfg.IMS.RegistrationGroup = attempt.registrationGroup
	for try := 0; try < 2; try++ {
		c.enterProgress(modemID, attempt.sessionID, progressSIM, imsgo.ProgressRunning, 0)
		reader, pdn, err := OpenWWAN(ctx, modem, wwanConfig)
		if err != nil {
			return nil, err
		}
		if cfg.Access.VoLTE != nil {
			cfg.Access.VoLTE.PDN = pdn
		}
		client, err := imsgo.New(reader, cfg)
		if err != nil {
			return nil, err
		}
		c.bindProgressClient(modemID, attempt.sessionID, client)
		// Bound the complete attempt, including registration-group and AKA waits
		// that happen outside SIP transaction timers. The active client owns its
		// own lifetime once Connect returns.
		connectCtx, cancelConnect := context.WithTimeout(ctx, imsConnectTimeout)
		if attempt.wfcRecheck {
			err = client.ConnectAfterWFCActivation(connectCtx)
		} else {
			err = client.Connect(connectCtx)
		}
		cancelConnect()
		if err != nil {
			c.finishProgressClient(modemID, attempt.sessionID, client)
			if closeErr := client.Close(); closeErr != nil {
				slog.Warn("close failed IMS connection", "imei", modem.EquipmentIdentifier, "error", closeErr)
			}
			if c.access == AccessVoLTE && try == 0 && isIMSCallAlreadyPresent(err) {
				c.failProgress(modemID, attempt.sessionID, err)
				c.beginProgress(modemID, attempt.sessionID)
				ops := c.managedVoLTEOperations()
				ops.onPacketServiceWait = func() {
					c.enterProgress(modemID, attempt.sessionID, progressPacket, imsgo.ProgressRunning, 0)
				}
				if resetErr := ops.resetOccupied(ctx, modem, c.internet); resetErr != nil {
					return nil, errors.Join(err, fmt.Errorf("reset occupied IMS PDN: %w", resetErr))
				}
				continue
			}
			if req, ok := c.wfcWebsheetRequest(err); ok && !attempt.wfcRecheck {
				if cfg.Access.VoWiFi != nil {
					req = wifiCallingWebsheetRequest(req, cfg.Access.VoWiFi.Underlay)
				}
				session, serr := c.websheets.Create(ctx, req)
				if serr != nil {
					return nil, errors.Join(err, serr)
				}
				c.attachWebsheet(modem.EquipmentIdentifier, attempt.sessionID, session)
			}
			return nil, err
		}
		return client, nil
	}
	return nil, errors.New("connect IMS after modem reset")
}

func configureQualcomm410IMSPDNType(cfg *imsgo.Config, dataPath DataPath, profilePDNType string) {
	if dataPath != DataPathQualcomm410 || cfg == nil || cfg.Access.VoLTE == nil {
		return
	}
	// A dedicated 410 QMI channel is not moved with BindDataPort. Its WDS client
	// therefore has to select the same family as the carrier-provisioned IMS
	// profile so packets land on the matching rmnet state.
	if pdnType := strings.TrimSpace(profilePDNType); pdnType != "" {
		cfg.Access.VoLTE.PDNType = pdnType
		return
	}
	if strings.TrimSpace(cfg.Access.VoLTE.PDNType) == "" {
		cfg.Access.VoLTE.PDNType = lte.DefaultPDNType
	}
}

func (c *coordinator) suspendLegacyInternet(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity) error {
	if c.internet == nil {
		return nil
	}
	profileID := target.ICCID
	if profileID == "" {
		return mmodem.ErrProfileIDMissing
	}
	connection, err := c.internet.Current(ctx, modem)
	if err != nil {
		return fmt.Errorf("read Internet before legacy BAM-DMUX VoLTE: %w", err)
	}
	if !modem.MatchesSIMActivation(target) {
		return mmodem.ErrSIMActivationChanged
	}
	_, suspended, err := c.volteStore().SuspendedInternet(ctx, profileID)
	if err != nil {
		return err
	}
	if !suspended && connection != nil && connection.Status == pinternet.StatusConnected {
		if err := c.volteStore().PutSuspendedInternet(ctx, profileID, pinternet.Preferences{
			APN:          connection.APN,
			IPType:       connection.IPType,
			APNUsername:  connection.APNUsername,
			APNPassword:  connection.APNPassword,
			APNAuth:      connection.APNAuth,
			CustomDNS:    connection.CustomDNS,
			DefaultRoute: connection.DefaultRoute,
			ProxyEnabled: connection.ProxyEnabled,
			AlwaysOn:     connection.AlwaysOn,
		}); err != nil {
			return err
		}
	}
	if err := c.internet.Restore(ctx, modem); err != nil {
		return fmt.Errorf("disconnect Internet before legacy BAM-DMUX VoLTE: %w", err)
	}
	return nil
}

func (c *coordinator) modemClientConfig(ctx context.Context, modem *mmodem.Modem) (*imsgo.Config, error) {
	imei, err := modem.ThreeGPP().IMEI(ctx)
	if err != nil {
		return nil, fmt.Errorf("read modem IMEI: %w", err)
	}
	cfg := modemClientConfigForIMEI(imei, c.access)
	if c.carrierConfig != nil {
		catalogs, err := c.carrierConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("load carrier configuration: %w", err)
		}
		cfg.Carriers, cfg.WFC = catalogs.IMS, catalogs.WFC
	}
	if c.access == AccessWiFiCalling {
		settings, err := c.WiFiCallingSettings(ctx, modem)
		if err != nil {
			return nil, fmt.Errorf("read Wi-Fi Calling settings: %w", err)
		}
		underlay, err := c.wifiCallingUnderlay(ctx, modem, settings)
		if err != nil {
			return nil, err
		}
		cfg.Access.VoWiFi.Underlay = underlay
	}
	if c.access == AccessVoLTE {
		cell, err := modem.ServingLTECell(ctx)
		if err != nil {
			return nil, fmt.Errorf("read serving LTE cell: %w", err)
		}
		accessNetworkInfo, err := lteAccessNetworkInfo(cell)
		if err != nil {
			return nil, fmt.Errorf("build LTE access network info: %w", err)
		}
		cfg.Access.VoLTE.AccessNetworkInfo = accessNetworkInfo
	}
	return cfg, nil
}

func modemClientConfigForIMEI(imei string, access Access) *imsgo.Config {
	accessConfig := imsgo.VoWiFi(imsgo.VoWiFiConfig{})
	if access == AccessVoLTE {
		accessConfig = imsgo.VoLTE(lte.Config{APN: lte.DefaultAPN})
	}
	return &imsgo.Config{
		Logger:   mmodem.LoggerForIMEI(imei).With("access", access),
		Terminal: terminalInfo(imei),
		Access:   accessConfig,
		IMS: imsgo.ServiceConfig{
			SMSDeliveryReportTimeout: smsDeliveryReportTimeout(),
			Voice:                    imsVoiceConfig(),
		},
	}
}

func (ops managedVoLTEOps) prepare(ctx context.Context, modem *mmodem.Modem, internet internetRestorer) (profile wwan.IMSProfile, err error) {
	device, err := ops.withDefaults().openDevice(modem)
	if errors.Is(err, wwan.ErrUnsupported) {
		return wwan.IMSProfile{}, ErrUnavailable
	}
	if err != nil {
		return wwan.IMSProfile{}, fmt.Errorf("open device: %w", err)
	}
	defer func() {
		err = errors.Join(err, device.Close())
	}()
	status, err := managedVoLTEStatus(ctx, device)
	if err != nil {
		return wwan.IMSProfile{}, fmt.Errorf("read volte status: %w", err)
	}
	profile, err = device.IMSProfile(ctx)
	if err != nil {
		return wwan.IMSProfile{}, fmt.Errorf("find IMS profile: %w", err)
	}
	packetServiceReady := false
	if status.Occupied {
		testMode, err := device.IMSSTestMode(ctx)
		if err != nil {
			return wwan.IMSProfile{}, fmt.Errorf("read IMSS test mode: %w", err)
		}
		if !testMode {
			if err := device.SetIMSSTestMode(ctx, true); err != nil {
				return wwan.IMSProfile{}, fmt.Errorf("enable IMSS test mode: %w", err)
			}
			if err := resetManagedVoLTE(ctx, modem, device, internet, ops.onPacketServiceWait); err != nil {
				return wwan.IMSProfile{}, err
			}
			packetServiceReady = true
		}
	}
	if !packetServiceReady {
		if ops.onPacketServiceWait != nil {
			ops.onPacketServiceWait()
		}
		waitCtx, cancel := context.WithTimeout(ctx, packetServiceWaitTimeout)
		err := waitForPacketService(waitCtx, device)
		cancel()
		if err != nil {
			return wwan.IMSProfile{}, err
		}
	}
	return profile, nil
}

func (ops managedVoLTEOps) release(ctx context.Context, modem *mmodem.Modem, internet internetRestorer) (err error) {
	device, err := ops.withDefaults().openDevice(modem)
	if errors.Is(err, wwan.ErrUnsupported) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open device: %w", err)
	}
	defer func() {
		err = errors.Join(err, device.Close())
	}()
	testMode, err := device.IMSSTestMode(ctx)
	if errors.Is(err, wwan.ErrUnsupported) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read IMSS test mode: %w", err)
	}
	if !testMode {
		return nil
	}
	if err := device.SetIMSSTestMode(ctx, false); err != nil {
		return fmt.Errorf("disable IMSS test mode: %w", err)
	}
	return resetManagedVoLTE(ctx, modem, device, internet, nil)
}

func resetManagedVoLTE(ctx context.Context, modem *mmodem.Modem, device managedVoLTEDevice, internet internetRestorer, onPacketServiceWait func()) error {
	before := modem.SIMIdentity()
	prefs, reconnect, err := internetBeforeVoLTEReset(ctx, modem, internet)
	if err != nil {
		return err
	}
	if err := cycleVoLTEAirplaneMode(ctx, device); err != nil {
		return err
	}
	if onPacketServiceWait != nil {
		onPacketServiceWait()
	}
	waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), packetServiceWaitTimeout)
	waitErr := waitForPacketService(waitCtx, device)
	cancel()
	var internetErr error
	if reconnect {
		// The radio cycle can create a new activation of the same card.
		after := modem.SIMIdentity()
		if after.ICCID != before.ICCID || after.Slot != before.Slot {
			return errors.Join(waitErr, mmodem.ErrSIMActivationChanged)
		}
		internetErr = restoreInternet(context.WithoutCancel(ctx), modem, after, internet, prefs)
	}
	return errors.Join(waitErr, internetErr)
}

func (ops managedVoLTEOps) resetOccupied(ctx context.Context, modem *mmodem.Modem, internet internetRestorer) (err error) {
	device, err := ops.withDefaults().openDevice(modem)
	if err != nil {
		return fmt.Errorf("open device: %w", err)
	}
	defer func() {
		err = errors.Join(err, device.Close())
	}()
	return resetManagedVoLTE(ctx, modem, device, internet, ops.onPacketServiceWait)
}

func restoreInternet(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity, internet internetRestorer, prefs pinternet.Preferences) error {
	restoreCtx, cancel := context.WithTimeout(ctx, internetRestoreTimeout)
	defer cancel()
	ticker := time.NewTicker(internetRestoreInterval)
	defer ticker.Stop()

	var lastErr error
	for {
		_, err := internet.ConnectForSIM(restoreCtx, modem, target, prefs)
		if err == nil || errors.Is(err, mmodem.ErrSIMChanged) {
			return err
		}
		lastErr = err

		select {
		case <-restoreCtx.Done():
			return errors.Join(fmt.Errorf("restore Internet: %w", lastErr), restoreCtx.Err())
		case <-ticker.C:
		}
	}
}

func internetBeforeVoLTEReset(ctx context.Context, modem *mmodem.Modem, internet internetRestorer) (pinternet.Preferences, bool, error) {
	if internet == nil {
		return pinternet.Preferences{}, false, nil
	}
	connection, err := internet.Current(ctx, modem)
	if err != nil {
		return pinternet.Preferences{}, false, fmt.Errorf("read internet before IMS reset: %w", err)
	}
	if connection == nil || connection.Status != pinternet.StatusConnected {
		return pinternet.Preferences{}, false, nil
	}
	return pinternet.Preferences{
		APN:          connection.APN,
		IPType:       connection.IPType,
		APNUsername:  connection.APNUsername,
		APNPassword:  connection.APNPassword,
		APNAuth:      connection.APNAuth,
		CustomDNS:    connection.CustomDNS,
		DefaultRoute: connection.DefaultRoute,
		ProxyEnabled: connection.ProxyEnabled,
		AlwaysOn:     connection.AlwaysOn,
	}, true, nil
}

func cycleVoLTEAirplaneMode(ctx context.Context, device managedVoLTEDevice) error {
	if err := device.SetAirplaneMode(ctx, true); err != nil {
		return fmt.Errorf("enable airplane mode: %w", err)
	}
	if err := sleep(ctx, voLTEResetDelay); err != nil {
		return errors.Join(fmt.Errorf("wait for IMS reset: %w", err), restoreVoLTEOnline(ctx, device))
	}
	if err := restoreVoLTEOnline(ctx, device); err != nil {
		return err
	}
	return nil
}

func waitForPacketService(ctx context.Context, device managedVoLTEDevice) error {
	ticker := time.NewTicker(packetServicePollInterval)
	defer ticker.Stop()

	for {
		status, err := device.PacketServiceStatus(ctx)
		if err == nil && status.Registered && status.PSAttached && status.LTE {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("packet service unavailable: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func restoreVoLTEOnline(ctx context.Context, device managedVoLTEDevice) error {
	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), voLTERestoreTimeout)
	defer cancel()
	if err := device.SetAirplaneMode(restoreCtx, false); err != nil {
		return fmt.Errorf("disable airplane mode: %w", err)
	}
	return nil
}

func terminalInfo(imei string) imsgo.TerminalInfo {
	return imsgo.TerminalInfo{
		ID:              imei,
		Vendor:          terminalVendor,
		Model:           terminalModel,
		SoftwareVersion: terminalSoftwareVersion,
	}
}

// The connection loop owns its client until local cleanup finishes. A caller
// timing out while waiting for the session cannot transfer that ownership.
func (c *coordinator) runClient(ctx context.Context, session *sessionState, client *imsgo.Client) error {
	c.watchClient(ctx, session, client)
	if err := client.Close(); err != nil {
		return fmt.Errorf("close IMS client: %w", err)
	}
	return nil
}

func (c *coordinator) watchClient(ctx context.Context, session *sessionState, client *imsgo.Client) {
	modem, profileID, sessionID := session.modem, session.profileID, session.id
	events := client.Events()
	defer events.Close()
	c.syncRegistration(modem.EquipmentIdentifier, sessionID, client)
	smsEvents := client.SMS().Events()
	defer smsEvents.Close()
	voiceEvents := client.Voice().Events()
	defer voiceEvents.Close()
	reconnect := c.reconnectChannel(modem.EquipmentIdentifier, sessionID, client)
	for {
		select {
		case _, ok := <-events.RegistrationChanged:
			if !ok {
				c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
				return
			}
			c.syncRegistration(modem.EquipmentIdentifier, sessionID, client)
		case msg, ok := <-smsEvents.Incoming:
			if !ok {
				c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
				return
			}
			c.forwardIncoming(ctx, modem, profileID, msg)
		case report, ok := <-smsEvents.Reports:
			if !ok {
				c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
				return
			}
			c.forwardSMSReport(modem.EquipmentIdentifier, profileID, report)
		case incoming, ok := <-voiceEvents.Incoming:
			if !ok {
				c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
				return
			}
			c.forwardIncomingCall(modem, profileID, sessionID, incoming)
		case event, ok := <-voiceEvents.Events:
			if !ok {
				c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
				return
			}
			c.forwardCallEvent(modem.EquipmentIdentifier, sessionID, event)
		case event, ok := <-voiceEvents.DTMF:
			if !ok {
				c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
				return
			}
			c.forwardDTMFEvent(modem.EquipmentIdentifier, sessionID, event)
		case state, ok := <-events.State:
			if !ok {
				c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
				return
			}
			c.recordSessionError(modem.EquipmentIdentifier, sessionID, state.LastError)
			switch state.Status {
			case imsgo.StatusRegistered:
				c.markConnected(modem.EquipmentIdentifier, sessionID, client)
			case imsgo.StatusReconnecting:
				c.markClientReconnecting(modem.EquipmentIdentifier, sessionID, client)
			case imsgo.StatusFailed, imsgo.StatusClosed:
				c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
				return
			}
		case <-ctx.Done():
			c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
			return
		case <-reconnect:
			return
		}
	}
}

func (c *coordinator) reconnectChannel(modemID string, sessionID uint64, client *imsgo.Client) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if session == nil || session.id != sessionID || session.client != client {
		return nil
	}
	return session.reconnect
}

func (c *coordinator) connectedClient(modemID string, profileID string) (*imsgo.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if session == nil || !session.connected || session.client == nil || session.profileID != profileID {
		return nil, ErrNotConnected
	}
	return session.client, nil
}

func (c *coordinator) markConnected(modemID string, sessionID uint64, client *imsgo.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session != nil && session.id == sessionID {
		session.client = client
		session.connected = true
		session.connectedAt = time.Now()
		session.lastError = ""
		session.phase = sessionPhaseConnected
		session.websheet = nil
		if client != nil {
			c.publishRegistrationLocked(session, client.Registration())
		}
	}
}

func (c *coordinator) markClientReconnecting(modemID string, sessionID uint64, client *imsgo.Client) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session != nil && session.id == sessionID && session.client == client {
		c.publishRegistrationLocked(session, client.Registration())
		session.connected = false
		session.connectedAt = time.Time{}
		session.phase = sessionPhaseConnecting
	}
}

func (c *coordinator) markConnecting(modemID string, sessionID uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session != nil && session.id == sessionID {
		c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
		session.client = nil
		session.connected = false
		session.connectedAt = time.Time{}
		session.phase = sessionPhaseConnecting
	}
}

func (c *coordinator) markWaitingForUplink(modemID string, sessionID uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session != nil && session.id == sessionID {
		c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
		session.client = nil
		session.connected = false
		session.connectedAt = time.Time{}
		session.phase = sessionPhaseWaitingForUplink
	}
}

func (c *coordinator) markDisconnected(modemID string, sessionID uint64, client *imsgo.Client) {
	c.mu.Lock()
	session := c.sessions[modemID]
	if session == nil || session.id != sessionID || session.client != client {
		c.mu.Unlock()
		return
	}
	c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
	session.client = nil
	session.connected = false
	session.connectedAt = time.Time{}
	session.phase = sessionPhaseDisconnected
	events := c.disconnectedCallEvents(session)
	c.mu.Unlock()

	for _, call := range events {
		c.publishCallUpdate(call)
	}
}

func (c *coordinator) handleClientDisconnected(modemID string, client *imsgo.Client, err error) error {
	if !errors.Is(err, imsgo.ErrClientNotConnected) {
		return err
	}
	if client != nil {
		c.requestReconnect(modemID, client)
	}
	return ErrNotConnected
}

func (c *coordinator) requestReconnect(modemID string, client *imsgo.Client) {
	c.mu.Lock()
	session := c.sessions[modemID]
	if session == nil || session.client != client {
		c.mu.Unlock()
		return
	}
	ch := session.reconnect
	c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
	session.client = nil
	session.connected = false
	session.connectedAt = time.Time{}
	session.phase = sessionPhaseDisconnected
	events := c.disconnectedCallEvents(session)
	c.mu.Unlock()

	for _, call := range events {
		c.publishCallUpdate(call)
	}
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (c *coordinator) disconnectedCallEvents(session *sessionState) []VoiceCall {
	if session == nil || len(session.calls) == 0 {
		return nil
	}
	now := time.Now()
	events := make([]VoiceCall, 0, len(session.calls))
	for _, state := range session.calls {
		if state == nil || state.info.ID == "" || isTerminalVoiceCallState(state.info.State) {
			continue
		}
		state.info, _ = failVoiceCall(state.info, c.disconnectedReason(), now)
		state.updatedAt = now
		events = append(events, state.info)
	}
	return events
}

func (c *coordinator) disconnectedReason() string {
	if c.access == AccessVoLTE {
		return "volte disconnected"
	}
	return "wifi calling disconnected"
}

func (c *coordinator) stop(ctx context.Context, modemID string) {
	c.stopSession(ctx, modemID)
}

func (c *coordinator) stopAsync(ctx context.Context, modemID string) {
	session, events, tracked := c.detachSession(modemID)
	c.closeDetachedSessionAsync(ctx, session, events, tracked)
}

func (c *coordinator) stopAsyncSession(ctx context.Context, modemID string, sessionID uint64) {
	session, events, tracked := c.detachSessionByID(modemID, sessionID)
	c.closeDetachedSessionAsync(ctx, session, events, tracked)
}

func (c *coordinator) restart(ctx context.Context, modem *mmodem.Modem, profileID string) {
	if modem == nil || strings.TrimSpace(modem.EquipmentIdentifier) == "" {
		return
	}
	session, events, tracked := c.detachSession(modem.EquipmentIdentifier)
	c.finishDetachedSession(ctx, session, events, tracked)
	c.start(ctx, modem, profileID)
}

func (c *coordinator) stopSession(ctx context.Context, modemID string) {
	session, events, tracked := c.detachSession(modemID)
	c.finishDetachedSession(ctx, session, events, tracked)
}

func (c *coordinator) closeDetachedSession(ctx context.Context, session *sessionState, events []VoiceCall) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imsSessionCleanupTimeout)
	defer cancel()
	return c.closeDetachedSessionContext(ctx, session, events)
}

func (c *coordinator) closeDetachedSessionContext(ctx context.Context, session *sessionState, events []VoiceCall) error {
	if session == nil {
		return nil
	}
	c.deleteSessionWebsheet(session)
	err := closeSessionContext(ctx, session)
	for _, call := range events {
		c.publishCallUpdate(call)
	}
	return err
}

func (c *coordinator) finishDetachedSession(ctx context.Context, session *sessionState, events []VoiceCall, tracked bool) {
	err := c.closeDetachedSession(ctx, session, events)
	c.completeDetachedSession(err, tracked)
}

func (c *coordinator) completeDetachedSession(err error, tracked bool) {
	if err != nil {
		slog.Warn("close IMS session", "error", err)
	}
	if !tracked {
		return
	}
	c.mu.Lock()
	c.cleanupErr = errors.Join(c.cleanupErr, err)
	c.mu.Unlock()
	c.cleanupWG.Done()
}

func (c *coordinator) closeDetachedSessionAsync(ctx context.Context, session *sessionState, events []VoiceCall, tracked bool) {
	if session == nil {
		return
	}
	c.deleteSessionWebsheet(session)
	if session.cancel != nil {
		session.cancel()
	}
	if tracked {
		go func() {
			c.completeDetachedSession(waitSession(ctx, session), true)
		}()
	} else {
		c.completeDetachedSession(waitSession(ctx, session), false)
	}
	for _, call := range events {
		c.publishCallUpdate(call)
	}
}

func (c *coordinator) deleteSessionWebsheet(session *sessionState) {
	if session == nil || session.websheet == nil || c.websheets == nil {
		return
	}
	c.websheets.Delete(session.websheet.Info().ID)
	session.websheet = nil
}

func (c *coordinator) detachSession(modemID string) (*sessionState, []VoiceCall, bool) {
	c.mu.Lock()
	session := c.sessions[modemID]
	c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
	delete(c.sessions, modemID)
	events := c.disconnectedCallEvents(session)
	// Register before unlocking so stopAll cannot miss this detached session.
	tracked := session != nil && !c.closing
	if tracked {
		c.cleanupWG.Add(1)
	}
	c.mu.Unlock()
	return session, events, tracked
}

func (c *coordinator) detachSessionByID(modemID string, sessionID uint64) (*sessionState, []VoiceCall, bool) {
	c.mu.Lock()
	session := c.sessions[modemID]
	if session == nil || session.id != sessionID {
		c.mu.Unlock()
		return nil, nil, false
	}
	c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
	delete(c.sessions, modemID)
	events := c.disconnectedCallEvents(session)
	tracked := !c.closing
	if tracked {
		c.cleanupWG.Add(1)
	}
	c.mu.Unlock()
	return session, events, tracked
}

func waitSession(ctx context.Context, session *sessionState) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imsSessionCleanupTimeout)
	defer cancel()
	return waitSessionContext(ctx, session)
}

func closeSessionContext(ctx context.Context, session *sessionState) error {
	if session == nil {
		return nil
	}
	if session.cancel != nil {
		session.cancel()
	}
	return waitSessionContext(ctx, session)
}

func waitSessionContext(ctx context.Context, session *sessionState) error {
	var err error
	if session.done != nil {
		select {
		case <-session.done:
			err = session.closeErr
		case <-ctx.Done():
			// If both are ready, report the completed cleanup result instead
			// of allowing select to turn a successful close into a timeout.
			select {
			case <-session.done:
				err = session.closeErr
			default:
				err = fmt.Errorf("wait for IMS session: %w", ctx.Err())
			}
		}
	}
	if err == nil {
		return nil
	}
	imei := ""
	if session.modem != nil {
		imei = session.modem.EquipmentIdentifier
	}
	return fmt.Errorf("close IMS session (imei=%s, generation=%d, session=%d): %w", imei, session.generation, session.id, err)
}

func (c *coordinator) stopAll(ctx context.Context) ([]*mmodem.Modem, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imsSessionCleanupTimeout)
	defer cancel()
	return c.stopAllContext(ctx)
}

func (c *coordinator) stopAllContext(ctx context.Context) ([]*mmodem.Modem, error) {
	c.mu.Lock()
	c.closing = true
	// Completed detachments have already been logged. Only errors from cleanup
	// still in flight when shutdown begins belong to this shutdown result.
	c.cleanupErr = nil
	// Detach the complete session set under the lock; new async stops then see
	// an empty map and cannot create work after the shutdown wait begins.
	sessions := slices.Collect(maps.Values(c.sessions))
	events := make([][]VoiceCall, len(sessions))
	modems := make([]*mmodem.Modem, 0, len(sessions))
	for i, session := range sessions {
		c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
		events[i] = c.disconnectedCallEvents(session)
		if session != nil && session.modem != nil {
			modems = append(modems, session.modem)
		}
	}
	clear(c.sessions)
	clear(c.airplaneSuspended)
	clear(c.deferredStarts)
	c.mu.Unlock()
	// Cancel every owner before waiting. The connection loops close their clients
	// concurrently; shutdown needs no additional goroutine per session.
	for _, session := range sessions {
		if session == nil {
			continue
		}
		c.deleteSessionWebsheet(session)
		if session.cancel != nil {
			session.cancel()
		}
	}
	var result error
	for i, session := range sessions {
		if session == nil {
			continue
		}
		result = errors.Join(result, waitSessionContext(ctx, session))
		for _, call := range events[i] {
			c.publishCallUpdate(call)
		}
	}
	cleanupDone := make(chan struct{})
	go func() {
		c.cleanupWG.Wait()
		close(cleanupDone)
	}()
	select {
	case <-cleanupDone:
	case <-ctx.Done():
		result = errors.Join(result, fmt.Errorf("wait for IMS session cleanup: %w", ctx.Err()))
	}
	c.mu.Lock()
	result = errors.Join(result, c.cleanupErr)
	c.cleanupErr = nil
	c.mu.Unlock()
	return modems, result
}

func (c *coordinator) stopByDevice(ctx context.Context, deviceKey string, generation uint64) {
	if deviceKey == "" {
		return
	}
	c.mu.Lock()
	var modemIDs []string
	for modemID, session := range c.sessions {
		if session != nil && session.deviceKey == deviceKey && (generation == 0 || session.generation == generation) {
			modemIDs = append(modemIDs, modemID)
		}
	}
	for modemID, deferred := range c.deferredStarts {
		if deferred.modem == nil || deferred.modem.Path() != deviceKey {
			continue
		}
		if generation == 0 || deferred.modem.Generation() == generation {
			delete(c.deferredStarts, modemID)
		}
	}
	c.mu.Unlock()
	for _, modemID := range modemIDs {
		c.stop(ctx, modemID)
	}
}

func (c *coordinator) recordSessionError(modemID string, sessionID uint64, err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session != nil && session.id == sessionID {
		session.lastError = err.Error()
	}
}
