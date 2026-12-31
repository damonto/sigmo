package ims

import (
	"context"
	"fmt"

	imsgo "github.com/damonto/ims-go"
	"github.com/damonto/ims-go/lte"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	usimcard "github.com/damonto/wwan-go/sim/card"
)

const (
	terminalVendor          = "Google"
	terminalModel           = "Pixel 8 Pro"
	terminalSoftwareVersion = "15/AP3A.240905.015"
)

func (c *coordinator) newIMSClient(ctx context.Context, modem *mmodem.Modem, cfg *imsgo.Config, wwanConfig volteWWANConfig) (*imsgo.Client, error) {
	var reader usimcard.Reader
	var err error
	switch c.access {
	case AccessVoLTE:
		var pdn lte.IMSPDNProvider
		reader, pdn, err = openVoLTEWWAN(ctx, modem, wwanConfig)
		cfg.Access.VoLTE.PDN = pdn
	case AccessWiFiCalling:
		reader, err = openWiFiCallingWWAN(ctx, modem)
	default:
		return nil, ErrUnavailable
	}
	if err != nil {
		return nil, err
	}
	return imsgo.New(reader, cfg)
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
func (c *coordinator) runClient(ctx context.Context, session *sessionState, active *connectedIMS) (failure, closeErr error) {
	client := active.client
	c.watchClient(ctx, session, active)
	// Closing changes the public state. Capture the cause while it still
	// describes the connection that the outer loop may replace.
	state := client.State()
	if state.Status == imsgo.StatusFailed || state.Status == imsgo.StatusReconnecting {
		failure = state.LastError
	}
	active.ussd.Close()
	if err := client.Close(); err != nil {
		return failure, fmt.Errorf("close IMS client: %w", err)
	}
	return failure, nil
}

func (c *coordinator) watchClient(ctx context.Context, session *sessionState, active *connectedIMS) {
	client := active.client
	var results <-chan imsgo.USSDResult
	var dialog *imsgo.USSDSession
	modem, profileID, sessionID := session.modem, session.profileID, session.id
	ref := clientRef{sessionID: sessionID, client: client}
	c.mu.Lock()
	if !ref.matches(c.sessions[modem.EquipmentIdentifier]) {
		c.mu.Unlock()
		return
	}
	reconnect := session.reconnect
	c.mu.Unlock()

	events := client.Events()
	defer events.Close()
	c.syncRegistration(modem.EquipmentIdentifier, sessionID, client)
	smsEvents := client.SMS().Events()
	defer smsEvents.Close()
	voiceEvents := client.Voice().Events()
	defer voiceEvents.Close()
	defer c.markDisconnected(modem.EquipmentIdentifier, sessionID, client)
	if state := client.State(); state.Status == imsgo.StatusFailed || state.Status == imsgo.StatusClosed {
		c.recordSessionError(modem.EquipmentIdentifier, sessionID, state.LastError)
		return
	}
	for {
		select {
		case _, ok := <-events.RegistrationChanged:
			if !ok {
				return
			}
			c.syncRegistration(modem.EquipmentIdentifier, sessionID, client)
		case incoming, ok := <-nextUSSDDialog(active.ussd.Incoming, results):
			if !ok {
				return
			}
			dialog = incoming.Session
			c.recordIncomingUSSD(modem.EquipmentIdentifier, ref, dialog, imsgo.USSDResult{
				Message: incoming.Message, HasMessage: true, Closed: incoming.Message.Final, ReceivedAt: incoming.ReceivedAt,
			})
			results = dialog.Results()
		case result, ok := <-results:
			if !ok {
				result.Closed = true
			}
			c.recordIncomingUSSD(modem.EquipmentIdentifier, ref, dialog, result)
			if result.Closed {
				results = nil
			}
		case msg, ok := <-smsEvents.Incoming:
			if !ok {
				return
			}
			c.forwardIncoming(ctx, modem, profileID, msg)
		case report, ok := <-smsEvents.Reports:
			if !ok {
				return
			}
			c.forwardSMSReport(modem.EquipmentIdentifier, profileID, report)
		case incoming, ok := <-voiceEvents.Incoming:
			if !ok {
				return
			}
			c.forwardIncomingCall(modem, profileID, ref, incoming)
		case event, ok := <-voiceEvents.Events:
			if !ok {
				return
			}
			c.forwardCallEvent(modem.EquipmentIdentifier, ref, event)
		case event, ok := <-voiceEvents.DTMF:
			if !ok {
				return
			}
			c.forwardDTMFEvent(modem.EquipmentIdentifier, ref, event)
		case _, ok := <-events.State:
			if !ok {
				return
			}
			// A reconnect notification can still be queued after the new dialog arrives.
			state := client.State()
			c.recordSessionError(modem.EquipmentIdentifier, sessionID, state.LastError)
			switch state.Status {
			case imsgo.StatusRegistered:
				c.syncRegistration(modem.EquipmentIdentifier, sessionID, client)
			case imsgo.StatusReconnecting:
				results, dialog = nil, nil
				c.markClientReconnecting(modem.EquipmentIdentifier, sessionID, client)
			case imsgo.StatusFailed, imsgo.StatusClosed:
				return
			}
		case <-ctx.Done():
			return
		case <-reconnect:
			return
		}
	}
}
