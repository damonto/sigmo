package esimtransfer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/ts43-go"
	"github.com/gorilla/websocket"

	"github.com/damonto/sigmo/internal/app/websheet"
	"github.com/damonto/sigmo/internal/pkg/carrierconfig"
	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

const (
	stagePreparing   = "preparing"
	stageCarrier     = "carrier"
	stageWebsheet    = "websheet"
	stageDownloading = "downloading"
	stageEnabling    = "enabling"
	stageCompleting  = "completing"
	stageDeleting    = "deleting"
)

const (
	ts43DeviceVendor          = "Google"
	ts43DeviceModel           = "Pixel 8 Pro"
	ts43DeviceSoftwareVersion = "15/AP3A.240905.015"
)

var (
	errWebsheetUnavailable    = errors.New("carrier websheet service is unavailable")
	errCarrierDismissed       = errors.New("carrier dismissed transfer")
	errSourceDeletionDeclined = errors.New("carrier requires source profile deletion")
	errPhysicalSourceDeletion = errors.New("carrier requested physical SIM deletion")
)

type transferRunner struct {
	carrierConfig func(context.Context) (*carrierconfig.Config, error)
	// remote belongs to one connection; shared HTTP runners never have one.
	remote        *remoteCard
	peer          *peerClient
	peers         *peerBroker
	store         *settings.Store
	records       *storage.Store
	registry      *mmodem.Registry
	lpaClients    *ilpa.Pool
	enableProfile func(context.Context, *mmodem.Modem, string, sgp22.ICCID) error
	deleteProfile func(context.Context, *mmodem.Modem, string, sgp22.ICCID) error
	websheets     *websheet.Broker
}

func newTransferRunner(opts Config, peers *peerBroker) *transferRunner {
	return &transferRunner{
		store:         opts.Store,
		records:       opts.Storage,
		carrierConfig: opts.CarrierConfig,
		registry:      opts.Registry,
		lpaClients:    opts.LPA,
		enableProfile: opts.EnableProfile,
		deleteProfile: opts.DeleteProfile,
		websheets:     opts.Websheets,
		peers:         peers,
	}
}

type startRequest struct {
	sourceCard ilpa.CardIdentity
	SEID       string
	SourceType SourceType
	SourceID   string
	ProfileID  string
	SourceIMEI string
}

type sourceConnection struct {
	channel ts43.Channel
	release func()
	device  ts43.Device
	simType ts43.SIMType
}

func (s *sourceConnection) Close() {
	if s == nil || s.release == nil {
		return
	}
	s.release()
	s.release = nil
}

type transferState struct {
	sourceCard      ilpa.CardIdentity
	targetCard      ilpa.CardIdentity
	deletionStarted bool
	settings        *settings.Settings
	source          *sourceConnection
	target          *mmodem.Modem
	targetSEID      string
	openTarget      func(context.Context) (targetProfileClient, error)
	targetChannel   *activationChannel
	ts43Client      *ts43.Client
	logger          *slog.Logger
	downloadStarted bool
}

func (t *transferState) Close() {
	if t == nil {
		return
	}
	if t.targetChannel != nil {
		t.targetChannel.Close()
	}
	t.source.Close()
	if t.ts43Client != nil {
		t.ts43Client.CloseIdleConnections()
	}
}

func (t *transferState) Logger() *slog.Logger {
	return t.logger
}

func (s *transferRunner) Sources(ctx context.Context, target *mmodem.Modem) (SourcesResponse, error) {
	modems, err := s.registry.Modems(ctx)
	if err != nil {
		return SourcesResponse{}, fmt.Errorf("list modems: %w", err)
	}
	currentSettings := s.settingsSnapshot()
	response := make([]SourceResponse, 0, len(modems))
	for _, modem := range modems {
		if modem.EquipmentIdentifier == "" || (target != nil && modem.EquipmentIdentifier == target.EquipmentIdentifier) {
			continue
		}
		response = append(response, SourceResponse{
			Type:   SourceModem,
			ID:     modem.EquipmentIdentifier,
			Name:   modemName(currentSettings, modem),
			Detail: modem.EquipmentIdentifier,
		})
	}
	readers, ccidErr := listCCIDReaders(ctx)
	for _, reader := range readers {
		response = append(response, SourceResponse{
			Type:               SourceCCID,
			ID:                 reader,
			Name:               reader,
			RequiresSourceIMEI: true,
		})
	}
	out := SourcesResponse{Sources: response}
	if ccidErr != nil {
		out.CCIDError = ccidErr.Error()
	}
	return out, nil
}

func (s *transferRunner) Profiles(ctx context.Context, target *mmodem.Modem, req ProfilesRequest) ([]ProfileResponse, error) {
	req = normalizeProfilesRequest(req)
	if err := validateTarget(target, startRequest{SourceType: req.SourceType, SourceID: req.SourceID}); err != nil {
		return nil, err
	}
	currentSettings := s.settingsSnapshot()
	return s.sourceProfileOptions(ctx, currentSettings, req)
}

func (s *transferRunner) Serve(ctx context.Context, conn *websocket.Conn, target *mmodem.Modem) error {
	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	session := newWSSession(sessionCtx, conn, cancel)
	defer session.close()
	startMsg, err := session.waitMessage(sessionCtx, session.startCh)
	if err != nil {
		return nil
	}
	// Reserve before asking a remote source to activate a profile. Source and
	// target use the same registry so opposite transfers never wait on each
	// other's SIM leases.
	release, err := s.peers.reserve(sourceLockKey(SourceModem, target.EquipmentIdentifier))
	if err != nil {
		session.sendIfConnected(wsServerMessage{Type: wsTypeError, Message: err.Error()})
		return nil
	}
	defer release()
	// A client reader must be usable while browsing profiles, before start.
	if startMsg.Type == "source" && startMsg.SourceType == SourceSigmo {
		local := *s
		startMsg, local.peer, err = local.requestSigmoSource(sessionCtx, session, startMsg, target)
		if err != nil {
			code := "transfer_remote_failed"
			if errors.Is(err, errPeerUnsupported) {
				code = "transfer_remote_unsupported"
			} else if errors.Is(err, errPeerResultUncertain) {
				code = "transfer_result_uncertain"
			}
			session.sendIfConnected(wsServerMessage{Type: wsTypeError, Code: code, Message: err.Error()})
			return nil
		}
		defer local.peer.close()
		stop := context.AfterFunc(local.peer.wire.ctx, session.disconnect)
		defer stop()
		local.peer.startProgress()
		session.onProgress = local.peer.reportProgress
		s = &local
	} else if startMsg.Type == "source" {
		local := *s
		local.remote = newRemoteCard(session, startMsg.SourceID)
		startMsg, err = local.browseRemoteSource(sessionCtx, startMsg, target)
		if err != nil {
			session.sendIfConnected(wsServerMessage{Type: wsTypeError, Message: err.Error()})
			return nil
		}
		s = &local
	}
	start := startRequest{
		SEID:       strings.TrimSpace(startMsg.SEID),
		SourceType: SourceType(strings.TrimSpace(string(startMsg.SourceType))),
		SourceID:   strings.TrimSpace(startMsg.SourceID),
		ProfileID:  strings.TrimSpace(startMsg.ProfileID),
		SourceIMEI: strings.TrimSpace(startMsg.SourceIMEI),
	}
	if start.SourceType == SourceClientCCID && (s.remote == nil || start.SourceID != s.remote.sourceID) {
		session.sendIfConnected(wsServerMessage{Type: wsTypeError, Message: ErrSourceUnsupported.Error()})
		return nil
	}
	if start.SourceType == SourceSigmo && s.peer == nil {
		session.sendIfConnected(wsServerMessage{Type: wsTypeError, Message: ErrSourceUnsupported.Error()})
		return nil
	}
	if err := s.run(sessionCtx, session, target, start); err != nil {
		code := ""
		if s.peer != nil {
			code = "transfer_result_uncertain"
			_ = s.peer.finish(sessionCtx, "failed")
		}
		_ = session.send(wsServerMessage{Type: wsTypeError, Code: code, Message: err.Error(), RecordNotSaved: session.recordNotSaved})
		return nil
	}
	if s.peer != nil {
		if err := s.peer.finish(sessionCtx, "completed"); err != nil {
			session.sendIfConnected(wsServerMessage{Type: wsTypeError, Code: "transfer_result_uncertain", Message: "check both devices before retrying", RecordNotSaved: session.recordNotSaved})
			return nil
		}
	}
	_ = session.send(wsServerMessage{Type: wsTypeCompleted, RecordNotSaved: session.recordNotSaved})
	return nil
}

func (s *transferRunner) settingsSnapshot() *settings.Settings {
	currentSettings := s.store.Snapshot()
	return &currentSettings
}

func (s *transferRunner) run(ctx context.Context, session *wsSession, target *mmodem.Modem, start startRequest) error {
	if err := validateStart(start); err != nil {
		return err
	}
	if err := validateTarget(target, start); err != nil {
		return err
	}
	if start.SourceType == SourceModem || start.SourceType == SourceCCID {
		release, err := s.peers.reserve(sourceLockKey(start.SourceType, start.SourceID))
		if err != nil {
			return err
		}
		defer release()
	}
	session.sendIfConnected(wsServerMessage{Type: wsTypeProgress, Stage: stagePreparing})

	active, err := s.prepare(ctx, target, start)
	if err != nil {
		return err
	}
	defer active.Close()

	session.sendIfConnected(wsServerMessage{Type: wsTypeProgress, Stage: stageCarrier})
	result, err := active.ts43Client.Transfer(ctx)
	for {
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, errSessionDisconnected) || !transferRetryable(result, err) {
				return err
			}
			active.Logger().Warn("TS.43 check interrupted; keeping transfer for retry", "error", err)
		}
		var done bool
		result, done, err = s.handleEvent(ctx, session, active, start, result)
		if done && err == nil {
			return nil
		}
	}
}

func validateStart(start startRequest) error {
	if start.SEID == "" || start.SourceType == "" || start.SourceID == "" || start.ProfileID == "" {
		return errors.New("source and profile are required")
	}
	switch start.SourceType {
	case SourceModem, SourceSigmo:
	case SourceCCID, SourceClientCCID:
		if start.SourceIMEI == "" {
			return ErrSourceIMEIRequired
		}
	default:
		return ErrSourceUnsupported
	}
	return nil
}

func normalizeProfilesRequest(req ProfilesRequest) ProfilesRequest {
	return ProfilesRequest{
		SourceType: SourceType(strings.TrimSpace(string(req.SourceType))),
		SourceID:   strings.TrimSpace(req.SourceID),
		SourceIMEI: strings.TrimSpace(req.SourceIMEI),
	}
}

func validateTarget(target *mmodem.Modem, start startRequest) error {
	if target == nil || start.SourceType != SourceModem {
		return nil
	}
	if start.SourceID == target.EquipmentIdentifier {
		return ErrSourceIsTarget
	}
	return nil
}

func (s *transferRunner) enableModemProfile(ctx context.Context, device *mmodem.Modem, seID string, iccid sgp22.ICCID, card ilpa.CardIdentity) error {
	if s.enableProfile == nil {
		return errors.New("enable profile dependency is missing")
	}
	ctx, err := mutationContext(ctx, device, card)
	if err != nil {
		return err
	}
	return s.enableProfile(ctx, device, seID, iccid)
}

func (s *transferRunner) prepare(ctx context.Context, target *mmodem.Modem, start startRequest) (*transferState, error) {
	// Check capability and pin the selected eUICC before activating a source.
	targetCard, err := s.destinationCard(ctx, target, start.SEID)
	if err != nil {
		return nil, fmt.Errorf("verify target eUICC: %w", err)
	}
	currentSettings := s.settingsSnapshot()
	options, err := s.sourceProfileOptions(ctx, currentSettings, ProfilesRequest{
		SourceType: start.SourceType,
		SourceID:   start.SourceID,
		SourceIMEI: start.SourceIMEI,
	})
	if err != nil {
		return nil, err
	}
	option, ok := findSourceProfileOption(options, start.ProfileID)
	if !ok || !option.Supported {
		return nil, ErrProfileUnsupported
	}
	if option.Type == ProfileESIM {
		start.sourceCard, err = s.sourceCard(ctx, currentSettings, start)
		if err != nil {
			return nil, err
		}
		if start.sourceCard.EID == targetCard.EID {
			return nil, ErrSourceIsTarget
		}
	}
	if err := s.activateSourceProfile(ctx, currentSettings, start, option); err != nil {
		return nil, err
	}
	if start.SourceType == SourceModem && option.Type == ProfileESIM {
		if err := s.verifySourceCard(ctx, currentSettings, start); err != nil {
			return nil, err
		}
	}

	source, err := s.openSource(ctx, currentSettings, start)
	if err != nil {
		return nil, err
	}
	source.simType = ts43SourceSIMType(option.Type)
	source.device.ICCID = option.ICCID
	source.device.EID = start.sourceCard.EID
	releaseSource := true
	defer func() {
		if releaseSource {
			source.Close()
		}
	}()

	if start.sourceCard.Reader.Managed {
		if err := source.verifyIdentity(ctx); err != nil {
			return nil, err
		}
	}
	targetIMEI, err := target.ThreeGPP().IMEI(ctx)
	if err != nil {
		return nil, fmt.Errorf("read target IMEI: %w", err)
	}
	targetDevice := ts43Device(targetIMEI)
	targetDevice.EID = targetCard.EID
	if s.peer != nil && !s.peer.target.matches(targetIMEI, targetCard) {
		return nil, errors.New("remote transfer target changed")
	}
	logger := transferLogger(targetIMEI, source.device.IMEI)
	targetChannel := &activationChannel{modem: target, reader: targetCard.Reader}
	var carriers *ts43.EntitlementConfigs
	if s.carrierConfig != nil {
		config, err := s.carrierConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("load carrier configuration: %w", err)
		}
		carriers = config.Entitlements
	}
	ts43Client, err := ts43.New(&ts43.Config{
		Entitlements: carriers,
		Logger:       logger,
		Entitlement:  ts43.Entitlement{SourceSIMType: source.simType},
		Source:       ts43.Endpoint{Channel: source.channel, Device: source.device},
		Target: ts43.Endpoint{
			Device:  targetDevice,
			Channel: targetChannel,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create TS.43 client: %w", err)
	}

	releaseSource = false
	return &transferState{
		settings:   currentSettings,
		sourceCard: start.sourceCard,
		targetCard: targetCard,
		source:     source,
		target:     target,
		targetSEID: start.SEID,
		openTarget: func(ctx context.Context) (targetProfileClient, error) {
			return s.lpaClients.Acquire(ctx, target, start.SEID)
		},
		targetChannel: targetChannel,
		ts43Client:    ts43Client,
		logger:        logger,
	}, nil
}

func (s *transferRunner) handleEvent(ctx context.Context, session *wsSession, active *transferState, start startRequest, result *ts43.Result) (*ts43.Result, bool, error) {
	switch event := result.Event.(type) {
	case ts43.UserInputEvent:
		active.Logger().Info("TS.43 transfer requires user input")
		answer, err := session.userInput(ctx, event)
		if err != nil {
			active.Logger().Warn("TS.43 user input interrupted", "error", err)
			return result, false, err
		}
		next, err := active.ts43Client.Continue(ctx, result, ts43.ContinueRequest{UserInput: answer})
		if err != nil {
			active.Logger().Warn("continue TS.43 transfer after user input", "error", err)
		}
		return next, false, err
	case ts43.WebsheetEvent:
		next, err := s.handleWebsheet(ctx, session, active, result, event)
		if err != nil {
			active.Logger().Warn("handle TS.43 websheet", "contentType", event.Websheet.ContentsType, "error", err)
		}
		return next, false, err
	case ts43.SourceProfileDeletionEvent:
		active.Logger().Info("TS.43 transfer requires source profile deletion", "iccid", event.ICCID)
		next, err := s.handleSourceProfileDeletion(ctx, session, active, start, result, event)
		if err != nil {
			active.Logger().Warn("handle TS.43 source profile deletion", "iccid", event.ICCID, "error", err)
		}
		return next, false, err
	case ts43.DownloadReadyEvent:
		active.Logger().Info("TS.43 transfer download is ready", "smdp", event.Config.SMDPFQDN, "profileICCID", event.Config.ProfileICCID)
		next, err := s.downloadAndCompleteActivation(ctx, session, active, result, event.Config)
		if err != nil {
			active.Logger().Warn("download TS.43 transferred profile", "error", err)
		}
		return next, false, err
	case ts43.SMDSDiscoveryEvent:
		next, err := s.handleSMDSDiscovery(ctx, session, active, result, event)
		return next, false, err
	case ts43.ConfigurationPendingEvent:
		active.Logger().Info("TS.43 download configuration is pending", "iccid", event.ICCID)
		next, err := continuePendingTransfer(ctx, session, active, result)
		return next, false, err
	case ts43.ActivationPendingEvent:
		active.Logger().Info("TS.43 transfer activation is pending", "iccid", event.ICCID, "subscriptionResult", event.SubscriptionResult)
		next, err := continuePendingTransfer(ctx, session, active, result)
		return next, false, err
	case ts43.DoneEvent:
		active.Logger().Info("TS.43 transfer completed")
		return result, true, nil
	case ts43.DismissEvent:
		active.Logger().Warn("TS.43 transfer dismissed by carrier", "subscriptionResult", event.SubscriptionResult)
		return result, false, errCarrierDismissed
	default:
		active.Logger().Warn("unexpected TS.43 transfer event", "event", fmt.Sprintf("%T", result.Event))
		return result, false, fmt.Errorf("unexpected TS.43 event %T", result.Event)
	}
}

func (s *transferRunner) handleSMDSDiscovery(ctx context.Context, session *wsSession, active *transferState, result *ts43.Result, event ts43.SMDSDiscoveryEvent) (*ts43.Result, error) {
	active.Logger().Info("TS.43 transfer requires SM-DS discovery", "targetEID", event.TargetEID, "subscriptionResult", event.SubscriptionResult)
	if event.TargetEID != "" && event.TargetEID != active.targetCard.EID {
		return result, errors.New("SM-DS target eUICC changed")
	}
	client, err := active.acquireTarget(ctx)
	if err != nil {
		return result, err
	}
	downloadConfig, err := smdsDownloadConfig(ctx, client, event)
	if closeErr := client.Close(); closeErr != nil {
		return result, errors.Join(err, fmt.Errorf("close SM-DS target: %w", closeErr))
	}
	if err != nil {
		active.Logger().Warn("resolve TS.43 SM-DS download config", "error", err)
		return result, err
	}
	next, err := s.downloadAndCompleteActivation(ctx, session, active, result, downloadConfig)
	if err != nil {
		active.Logger().Warn("download TS.43 SM-DS transferred profile", "error", err)
	}
	return next, err
}

func (s *transferRunner) handleSourceProfileDeletion(ctx context.Context, session *wsSession, active *transferState, start startRequest, result *ts43.Result, event ts43.SourceProfileDeletionEvent) (*ts43.Result, error) {
	if active.source.simType == ts43.SIMTypePSIM {
		return result, errPhysicalSourceDeletion
	}
	if active.deletionStarted || event.ICCID == "" || event.ICCID != active.source.device.ICCID {
		return result, errors.New("source deletion is outside the approved transfer")
	}
	if start.SourceType != SourceSigmo {
		if err := session.confirmSourceDeletion(ctx, event.ICCID); err != nil {
			return result, err
		}
		ctx = ilpa.WithDeletionApproval(ctx, event.ICCID)
	}
	// A prompt can outlive the original activation. A carrier websheet can
	// also ask for deletion after the download lease has already closed.
	if active.downloadStarted {
		if err := s.verifyActivatedTarget(ctx, active); err != nil {
			return result, err
		}
	} else {
		target, err := active.acquireTarget(ctx)
		if err != nil {
			return result, err
		}
		defer target.Close()
	}
	start.sourceCard = active.sourceCard
	if start.sourceCard.Reader.Managed {
		if err := active.source.verifyIdentity(ctx); err != nil {
			return result, err
		}
	}
	active.source.Close()
	if start.SourceType != SourceSigmo {
		if err := s.verifySourceCard(ctx, active.settings, start); err != nil {
			return result, err
		}
	}
	active.deletionStarted = true
	session.sendIfConnected(wsServerMessage{Type: wsTypeProgress, Stage: stageDeleting})
	if err := s.deleteSourceProfile(ctx, active.settings, start, event.ICCID); err != nil {
		return result, err
	}
	return active.ts43Client.Continue(ctx, result, ts43.ContinueRequest{SourceProfileDeleted: true})
}

func ts43Device(imei string) ts43.Device {
	return ts43.Device{
		IMEI:            imei,
		Vendor:          ts43DeviceVendor,
		Model:           ts43DeviceModel,
		SoftwareVersion: ts43DeviceSoftwareVersion,
	}
}

func transferLogger(targetIMEI, sourceIMEI string) *slog.Logger {
	logger := mmodem.LoggerForIMEI(targetIMEI)
	sourceIMEI = strings.TrimSpace(sourceIMEI)
	if sourceIMEI != "" {
		logger = logger.With("source_imei", sourceIMEI)
	}
	return logger
}

func ts43SourceSIMType(profileType ProfileType) ts43.SIMType {
	if profileType == ProfilePhysical {
		return ts43.SIMTypePSIM
	}
	return ts43.SIMTypeESIM
}
