package ims

import (
	"context"
	"errors"
	"fmt"
	"time"

	pinternet "github.com/damonto/sigmo/internal/pkg/internet"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	wwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
)

var (
	voLTEResetDelay           = time.Second
	packetServicePollInterval = time.Second
	packetServiceWaitTimeout  = time.Minute
	internetRestoreInterval   = 2 * time.Second
	internetRestoreTimeout    = time.Minute
)

type managedVoLTEDevice interface {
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

func (d *voLTEDevice) SetAirplaneMode(ctx context.Context, enabled bool) error {
	return d.modem.SetAirplaneMode(ctx, enabled)
}

type internetRestorer interface {
	Current(ctx context.Context, modem *mmodem.Modem) (*pinternet.Connection, error)
	ConnectForSIM(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity, prefs pinternet.Preferences) (*pinternet.Connection, error)
	Restore(ctx context.Context, modem *mmodem.Modem) error
	SetQMAPEnabled(ctx context.Context, modem *mmodem.Modem, enabled bool) error
	SetQualcomm410Enabled(ctx context.Context, modem *mmodem.Modem, enabled bool) error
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
	device, err := mmodem.OpenDevice(modem)
	if err != nil {
		return nil, err
	}
	return &voLTEDevice{Device: device, modem: modem}, nil
}

func (ops managedVoLTEOps) prepare(ctx context.Context, modem *mmodem.Modem, internet internetRestorer) (wwan.IMSProfile, error) {
	device, err := ops.withDefaults().openDevice(modem)
	if errors.Is(err, wwan.ErrUnsupported) {
		return wwan.IMSProfile{}, ErrUnavailable
	}
	if err != nil {
		return wwan.IMSProfile{}, fmt.Errorf("open device: %w", err)
	}
	status, err := managedVoLTEStatus(ctx, device)
	if err != nil {
		return wwan.IMSProfile{}, fmt.Errorf("read volte status: %w", err)
	}
	profile, err := device.IMSProfile(ctx)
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

func (ops managedVoLTEOps) release(ctx context.Context, modem *mmodem.Modem, internet internetRestorer) error {
	device, err := ops.withDefaults().openDevice(modem)
	if errors.Is(err, wwan.ErrUnsupported) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open device: %w", err)
	}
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

func (ops managedVoLTEOps) resetOccupied(ctx context.Context, modem *mmodem.Modem, internet internetRestorer) error {
	device, err := ops.withDefaults().openDevice(modem)
	if err != nil {
		return fmt.Errorf("open device: %w", err)
	}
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
