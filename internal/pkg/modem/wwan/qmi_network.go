package wwan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/dms"
	"github.com/damonto/wwan-go/qcom/idl/imsa"
	"github.com/damonto/wwan-go/qcom/idl/imss"
	"github.com/damonto/wwan-go/qcom/idl/nas"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

func (u *qmiSession) VoLTEStatus(ctx context.Context) (result VoLTEStatus, err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return VoLTEStatus{}, fmt.Errorf("open QMI client: %w", err)
	}
	defer func() { release(err) }()

	status, err := client.IMSAStatus(ctx)
	if err != nil {
		switch {
		case errors.Is(err, qcom.QMIErrorNetworkUnsupported),
			errors.Is(err, qcom.QMIErrorDeviceUnsupported),
			errors.Is(err, qcom.QMIErrorInvalidServiceType),
			errors.Is(err, qcom.QMIErrorInvalidQMICommand),
			errors.Is(err, qcom.QMIErrorNotSupported):
			return VoLTEStatus{}, ErrUnsupported
		default:
			return VoLTEStatus{}, fmt.Errorf("read QMI IMSA status: %w", err)
		}
	}
	if status.IMSRegStatus != nil {
		return VoLTEStatus{Known: true, Occupied: *status.IMSRegStatus == imsa.StatusRegistered}, nil
	}
	if status.IMSRegistered != nil {
		return VoLTEStatus{Known: true, Occupied: *status.IMSRegistered != 0}, nil
	}
	return VoLTEStatus{}, nil
}

func (u *qmiSession) PacketServiceStatus(ctx context.Context) (result PacketServiceStatus, err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return PacketServiceStatus{}, fmt.Errorf("open QMI client: %w", err)
	}
	defer func() { release(err) }()

	serving, err := client.NASServingSystem(ctx)
	if err != nil {
		return PacketServiceStatus{}, fmt.Errorf("read QMI NAS serving system: %w", err)
	}
	return PacketServiceStatus{
		Registered: serving.RegistrationState == nas.Registered,
		PSAttached: serving.PsAttachState == nas.PsAttached,
		LTE:        slices.Contains(serving.RadioIf, nas.RadioIfLTE),
	}, nil
}

// NetworkSelection reads the NAS system selection preference. The manual PLMN
// TLV is optional, so a manual selection may come back without an operator.
func (u *qmiSession) NetworkSelection(ctx context.Context) (result NetworkSelection, err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return NetworkSelection{}, fmt.Errorf("open QMI client: %w", err)
	}
	defer func() { release(err) }()

	preference, err := client.SystemSelectionPreference(ctx)
	if err != nil {
		if isUnsupportedQMICommand(err) || errors.Is(err, qcom.QMIErrorInvalidServiceType) {
			return NetworkSelection{}, ErrUnsupported
		}
		return NetworkSelection{}, fmt.Errorf("read QMI NAS system selection preference: %w", err)
	}
	if preference.NetSelPref == nil {
		return NetworkSelection{}, ErrUnsupported
	}
	switch *preference.NetSelPref {
	case nas.NetSelPrefAutomatic:
		return NetworkSelection{Mode: NetworkSelectionAutomatic}, nil
	case nas.NetSelPrefManual:
		selection := NetworkSelection{Mode: NetworkSelectionManual}
		if plmn := preference.ManualNetSelPLMN; plmn != nil {
			width := 2
			if plmn.MNCIncludesPCSDigit != 0 {
				width = 3
			}
			selection.OperatorID = fmt.Sprintf("%03d%0*d", plmn.MCC, width, plmn.MNC)
		}
		return selection, nil
	default:
		return NetworkSelection{}, fmt.Errorf("QMI NAS network selection %d is unknown", *preference.NetSelPref)
	}
}

func (u *qmiSession) IMSProfile(ctx context.Context) (result IMSProfile, err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return IMSProfile{}, fmt.Errorf("open QMI client: %w", err)
	}
	defer func() { release(err) }()

	profiles, err := client.WDSProfiles(ctx, wds.ProfileType3GPP)
	if err != nil {
		return IMSProfile{}, fmt.Errorf("read QMI WDS profiles: %w", err)
	}
	for _, profile := range profiles {
		id := wds.ProfileIdentifierType{ProfileType: profile.ProfileType, ProfileIndex: profile.ProfileIndex}
		settings, err := client.WDSProfileSettings(ctx, id)
		if err != nil {
			return IMSProfile{}, fmt.Errorf("read QMI WDS profile %d: %w", profile.ProfileIndex, err)
		}
		if isIMSProfile(settings) {
			return IMSProfile{
				Index:   profile.ProfileIndex,
				PDNType: imsProfilePDNType(settings),
			}, nil
		}
	}
	return IMSProfile{}, errors.New("IMS WDS profile is unavailable")
}

func isIMSProfile(settings *wds.GetProfileSettingsResponse) bool {
	// Some carrier-provisioned Qualcomm profiles omit optional IMS metadata. The
	// APN is the portable identifier exposed consistently by QMI and AT interfaces.
	return settings.APNName != nil && strings.EqualFold(strings.TrimSpace(*settings.APNName), "ims")
}

func imsProfilePDNType(settings *wds.GetProfileSettingsResponse) string {
	if settings.PDPType == nil {
		return ""
	}
	switch *settings.PDPType {
	case wds.PDPTypePDPIPv4:
		return "ipv4"
	case wds.PDPTypePDPIPv6:
		return "ipv6"
	case wds.PDPTypePDPIpv4v6:
		return "ipv4v6"
	default:
		return ""
	}
}

func (u *qmiSession) IMSSTestMode(ctx context.Context) (enabled bool, err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return false, fmt.Errorf("open QMI client: %w", err)
	}
	defer func() { release(err) }()

	enabled, err = client.IMSSTestMode(ctx)
	if errors.Is(err, qcom.QMIErrorInvalidServiceType) || errors.Is(err, qcom.QMIErrorNotSupported) {
		return false, ErrUnsupported
	}
	if err != nil {
		return false, fmt.Errorf("read QMI IMSS test mode: %w", err)
	}
	return enabled, nil
}

func (u *qmiSession) SetIMSSTestMode(ctx context.Context, enabled bool) (err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return fmt.Errorf("open QMI client: %w", err)
	}
	defer func() { release(err) }()

	err = client.SetIMSSTestMode(ctx, enabled)
	if errors.Is(err, qcom.QMIErrorInvalidServiceType) || errors.Is(err, qcom.QMIErrorNotSupported) {
		return ErrUnsupported
	}
	if err != nil {
		return fmt.Errorf("set QMI IMSS test mode: %w", err)
	}
	return nil
}

func (c *qmiServiceClient) MSISDN(ctx context.Context) (*dms.GetMsisdnResponse, error) {
	return qcom.Call(ctx, c.Client, &dms.GetMsisdnRequest{})
}

func (c *qmiServiceClient) IMSAStatus(ctx context.Context) (*imsa.GetRegistrationStatusResponse, error) {
	return qcom.Call(ctx, c.Client, &imsa.GetRegistrationStatusRequest{})
}

func (c *qmiServiceClient) NASServingSystem(ctx context.Context) (nas.ServingSystemType, error) {
	r, err := qcom.Call(ctx, c.Client, &nas.GetServingSystemRequest{})
	if err != nil {
		return nas.ServingSystemType{}, err
	}
	return r.ServingSystem, nil
}

func (c *qmiServiceClient) SystemSelectionPreference(ctx context.Context) (*nas.GetSystemSelectionPreferenceResponse, error) {
	return qcom.Call(ctx, c.Client, &nas.GetSystemSelectionPreferenceRequest{})
}

func (c *qmiServiceClient) WDSProfiles(ctx context.Context, profileType wds.ProfileType) ([]wds.ProfileInfoType, error) {
	r, err := qcom.Call(ctx, c.Client, &wds.GetProfileListRequest{ProfileType: &profileType})
	if err != nil {
		return nil, err
	}
	return r.ProfileList, nil
}

func (c *qmiServiceClient) WDSProfileSettings(ctx context.Context, id wds.ProfileIdentifierType) (*wds.GetProfileSettingsResponse, error) {
	return qcom.Call(ctx, c.Client, &wds.GetProfileSettingsRequest{Profile: id})
}

func (c *qmiServiceClient) IMSSTestMode(ctx context.Context) (bool, error) {
	r, err := qcom.Call(ctx, c.Client, &imss.GetRegMgrConfigRequest{})
	if err != nil {
		return false, err
	}
	if r.IMSTestMode == nil {
		return false, errors.New("QMI IMSS test mode field missing")
	}
	return *r.IMSTestMode != 0, nil
}

func (c *qmiServiceClient) SetIMSSTestMode(ctx context.Context, enabled bool) error {
	var flag uint8
	if enabled {
		flag = 1
	}
	_, err := qcom.Call(ctx, c.Client, &imss.SetRegMgrConfigRequest{IMSTestModeEnabled: &flag})
	return err
}
