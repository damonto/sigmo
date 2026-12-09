package ims

import (
	"context"
	"fmt"
	"strings"

	imsgo "github.com/damonto/ims-go"
	"github.com/damonto/ims-go/lte"
	pinternet "github.com/damonto/sigmo/internal/pkg/internet"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/wwan-go/qcom"
)

type preparedVoLTEDataPath struct {
	config            volteWWANConfig
	internetSuspended bool
}

func (c *coordinator) prepareVoLTEDataPath(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity, dataPath DataPath, profileIndex uint8) (preparedVoLTEDataPath, error) {
	if err := c.configureVoLTEDataPath(ctx, modem, dataPath); err != nil {
		return preparedVoLTEDataPath{}, err
	}
	result := preparedVoLTEDataPath{config: volteWWANConfig{profileIndex: profileIndex}}
	switch dataPath {
	case DataPathQMAP:
		prepared, err := modemlink.PrepareQMAP(ctx, modem, modemlink.IMSQMAPMuxID)
		if err != nil {
			return preparedVoLTEDataPath{}, fmt.Errorf("prepare IMS QMAP mux %d: %w", modemlink.IMSQMAPMuxID, err)
		}
		result.config.muxDataPort = prepared.MuxDataPort
		result.config.interfaceName = prepared.InterfaceName
	case DataPathLegacyBAMDMUX:
		result.config.legacyMuxDataPort = qcom.WDSSIOPortA2MuxRMNET0
		result.config.interfaceName = "wwan0"
		suspended, err := c.suspendLegacyInternet(ctx, modem, target)
		result.internetSuspended = suspended
		return result, err
	case DataPathQualcomm410:
		result.config.dedicatedQMI = true
	}
	return result, nil
}

func (c *coordinator) configureVoLTEDataPath(ctx context.Context, modem *mmodem.Modem, dataPath DataPath) error {
	switch dataPath {
	case DataPathMBIM:
		return nil
	case DataPathQMAP:
		if c.internet == nil {
			return nil
		}
		if err := c.internet.SetQMAPEnabled(ctx, modem, true); err != nil {
			return fmt.Errorf("enable QMAP Internet for VoLTE: %w", err)
		}
	case DataPathLegacyBAMDMUX:
		if c.internet == nil {
			return nil
		}
		if err := c.internet.SetQMAPEnabled(ctx, modem, false); err != nil {
			return fmt.Errorf("restore non-QMAP data format for legacy BAM-DMUX: %w", err)
		}
	case DataPathQualcomm410:
		if c.internet == nil {
			return nil
		}
		if err := c.internet.SetQualcomm410Enabled(ctx, modem, true); err != nil {
			return fmt.Errorf("enable Qualcomm 410 Internet: %w", err)
		}
	default:
		return fmt.Errorf("unsupported VoLTE data path %q", dataPath)
	}
	return nil
}

func (c *coordinator) restoreVoLTEDataPath(ctx context.Context, modem *mmodem.Modem, dataPath DataPath) error {
	switch dataPath {
	case DataPathMBIM:
		return nil
	case DataPathQMAP:
		if c.internet != nil {
			if err := c.internet.SetQMAPEnabled(ctx, modem, false); err != nil {
				return fmt.Errorf("restore normal Internet bearer: %w", err)
			}
		}
	case DataPathLegacyBAMDMUX:
		return c.restoreLegacyInternet(ctx, modem)
	case DataPathQualcomm410:
		if c.internet != nil {
			if err := c.internet.SetQualcomm410Enabled(ctx, modem, false); err != nil {
				return fmt.Errorf("restore Qualcomm 410 Internet: %w", err)
			}
		}
	default:
		return fmt.Errorf("unsupported VoLTE data path %q", dataPath)
	}
	return nil
}

func (c *coordinator) restoreLegacyInternet(ctx context.Context, modem *mmodem.Modem) error {
	return c.restoreLegacyInternetForSIM(ctx, modem, modem.SIMIdentity())
}

func (c *coordinator) restoreLegacyInternetForSIM(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity) error {
	if c.internet == nil || !modem.MatchesSIMActivation(target) {
		return nil
	}
	prefs, ok, err := c.volteStore().SuspendedInternet(ctx, target.ICCID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if err := restoreInternet(ctx, modem, target, c.internet, prefs); err != nil {
		return fmt.Errorf("restore modem %s Internet after legacy BAM-DMUX VoLTE: %w", modem.EquipmentIdentifier, err)
	}
	return c.volteStore().DeleteSuspendedInternet(ctx, target.ICCID)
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

// suspendLegacyInternet reports whether there is a saved connection to
// restore, including when disconnecting it only partially succeeds.
func (c *coordinator) suspendLegacyInternet(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMIdentity) (bool, error) {
	if c.internet == nil {
		return false, nil
	}
	profileID := target.ICCID
	if profileID == "" {
		return false, mmodem.ErrProfileIDMissing
	}
	connection, err := c.internet.Current(ctx, modem)
	if err != nil {
		return false, fmt.Errorf("read Internet before legacy BAM-DMUX VoLTE: %w", err)
	}
	if !modem.MatchesSIMActivation(target) {
		return false, mmodem.ErrSIMActivationChanged
	}
	_, suspended, err := c.volteStore().SuspendedInternet(ctx, profileID)
	if err != nil {
		return false, err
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
			return false, err
		}
		suspended = true
	}
	if err := c.internet.Restore(ctx, modem); err != nil {
		return suspended, fmt.Errorf("disconnect Internet before legacy BAM-DMUX VoLTE: %w", err)
	}
	return suspended, nil
}
