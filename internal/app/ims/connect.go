package ims

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	imsgo "github.com/damonto/ims-go"
	"github.com/damonto/ims-go/ims/registration"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	wwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
)

const voLTERestoreTimeout = 5 * time.Second

// connectedIMS transfers the client and its pre-registration USSD subscription
// together so a prompt sent immediately after registration is observable.
type connectedIMS struct {
	client *imsgo.Client
	ussd   *imsgo.USSDEvents
}

type connectAttempt struct {
	sessionID         uint64
	target            mmodem.SIMIdentity
	imsProfile        wwan.IMSProfile
	registrationGroup *registration.Group
	wfcRecheck        bool
	retryState        *imsgo.RegistrationRetryState
	currentCell       func() string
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
		retryState: new(imsgo.RegistrationRetryState),
		sessionID:  sessionID,
		target:     target,
		imsProfile: imsProfile,
	}
	if c.access == AccessVoLTE {
		// One sampler belongs to this SIM activation across client replacement.
		cell, stop := watchLTEAccessNetwork(ctx, modem.ServingLTECell)
		defer stop()
		attempt.currentCell = cell
	}
	if c.registrationGroups != nil {
		attempt.registrationGroup = c.registrationGroups.Group(modem.EquipmentIdentifier, session.profileID)
	}
	for {
		c.markConnecting(modem.EquipmentIdentifier, sessionID)
		active, err := c.connectWithRetry(ctx, modem, attempt)
		if err != nil {
			c.markDisconnected(modem.EquipmentIdentifier, sessionID, nil)
			return nil
		}
		c.attachClient(modemID, sessionID, active.client)
		cause, closeErr := c.runClient(ctx, session, active)
		c.finishProgressClient(modemID, sessionID, active.client)
		if ctx.Err() != nil {
			return closeErr
		}
		if closeErr != nil {
			slog.Warn("close disconnected IMS client", "imei", modem.EquipmentIdentifier, "access", c.access, "error", closeErr)
		}
		if imsgo.ConnectRetryBlocked(cause) {
			c.failProgress(modemID, sessionID, cause)
			return closeErr
		}
		c.markConnecting(modem.EquipmentIdentifier, sessionID)
		delay := max(retryDelays[0], imsgo.ConnectRetryAfter(cause))
		c.enterProgress(modemID, sessionID, progressRetry, imsgo.ProgressWaiting, delay)
		slog.Warn("IMS access disconnected", "imei", modem.EquipmentIdentifier, "access", c.routeName(), "retryIn", delay)
		if err := sleep(ctx, delay); err != nil {
			return nil
		}
		c.beginProgress(modemID, sessionID)
	}
}

func (c *coordinator) connectOnce(ctx context.Context, modem *mmodem.Modem, attempt connectAttempt) (_ *connectedIMS, resultErr error) {
	target := attempt.target
	if target.ICCID == "" {
		target = modem.SIMIdentity()
	}
	if target.ICCID != "" && !modem.MatchesSIMActivation(target) {
		return nil, mmodem.ErrSIMActivationChanged
	}
	modemID := modem.EquipmentIdentifier
	var dataPath DataPath
	var wwanConfig volteWWANConfig
	if c.access == AccessVoLTE {
		c.enterProgress(modemID, attempt.sessionID, progressVoLTEData, imsgo.ProgressRunning, 0)
		settings, err := c.voLTESettingsForProfile(ctx, modem, target.ICCID)
		if err != nil {
			return nil, fmt.Errorf("read VoLTE data path: %w", err)
		}
		dataPath = settings.DataPath
		prepared, err := c.prepareVoLTEDataPath(ctx, modem, target, dataPath, attempt.imsProfile.Index)
		if prepared.internetSuspended {
			// A failed attempt must release the shared data port before retrying.
			defer func() {
				if resultErr != nil {
					cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), voLTERestoreTimeout)
					defer cancel()
					resultErr = errors.Join(resultErr, c.restoreLegacyInternetForSIM(cleanupCtx, modem, target))
				}
			}()
		}
		if err != nil {
			return nil, err
		}
		wwanConfig = prepared.config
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
	cfg.IMS.RegistrationRetryState = attempt.retryState
	if cfg.Access.VoLTE != nil {
		cfg.Access.VoLTE.CurrentAccessNetworkInfo = attempt.currentCell
	}
	for try := 0; try < 2; try++ {
		c.enterProgress(modemID, attempt.sessionID, progressSIM, imsgo.ProgressRunning, 0)
		if target.ICCID != "" && !modem.MatchesSIMActivation(target) {
			return nil, mmodem.ErrSIMActivationChanged
		}
		client, err := c.newIMSClient(ctx, modem, cfg, wwanConfig)
		if err != nil {
			return nil, err
		}
		ussd := client.USSD().Events()
		c.bindProgressClient(modemID, attempt.sessionID, client)
		// ims-go bounds access setup and SIP registration independently.
		if attempt.wfcRecheck {
			err = client.ConnectAfterWFCActivation(ctx)
		} else {
			err = client.Connect(ctx)
		}
		if target.ICCID != "" && !modem.MatchesSIMActivation(target) {
			err = errors.Join(err, mmodem.ErrSIMActivationChanged)
		}
		if err != nil {
			ussd.Close()
			c.finishProgressClient(modemID, attempt.sessionID, client)
			if closeErr := client.Close(); closeErr != nil {
				slog.Warn("close failed IMS connection", "imei", modem.EquipmentIdentifier, "error", closeErr)
			}
			if errors.Is(err, mmodem.ErrSIMActivationChanged) {
				return nil, err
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
		return &connectedIMS{client: client, ussd: ussd}, nil
	}
	return nil, errors.New("connect IMS after modem reset")
}
