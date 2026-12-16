package wwan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/damonto/wwan-go/qcom"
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
	return VoLTEStatus{Known: status.RegistrationKnown, Occupied: status.IMSRegistered()}, nil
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
		Registered: serving.RegistrationState == qcom.NASRegistrationRegistered,
		PSAttached: serving.PSAttachState == qcom.NASAttachAttached,
		LTE:        slices.Contains(serving.RadioInterfaces, qcom.NASRadioInterfaceLTE),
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
	if !preference.NetworkSelectionKnown {
		return NetworkSelection{}, ErrUnsupported
	}
	switch preference.NetworkSelection {
	case qcom.NASNetworkSelectionAutomatic:
		return NetworkSelection{Mode: NetworkSelectionAutomatic}, nil
	case qcom.NASNetworkSelectionManual:
		selection := NetworkSelection{Mode: NetworkSelectionManual}
		if preference.ManualPLMNKnown {
			selection.OperatorID = preference.ManualPLMN.String()
		}
		return selection, nil
	default:
		return NetworkSelection{}, fmt.Errorf("QMI NAS network selection %d is unknown", preference.NetworkSelection)
	}
}

func (u *qmiSession) IMSProfile(ctx context.Context) (result IMSProfile, err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return IMSProfile{}, fmt.Errorf("open QMI client: %w", err)
	}
	defer func() { release(err) }()

	profiles, err := client.WDSProfiles(ctx, qcom.WDSProfileType3GPP)
	if err != nil {
		return IMSProfile{}, fmt.Errorf("read QMI WDS profiles: %w", err)
	}
	for _, profile := range profiles {
		settings, err := client.WDSProfileSettings(ctx, profile.ID)
		if err != nil {
			return IMSProfile{}, fmt.Errorf("read QMI WDS profile %d: %w", profile.ID.Index, err)
		}
		if isIMSProfile(settings) {
			return IMSProfile{
				Index:   profile.ID.Index,
				PDNType: imsProfilePDNType(settings),
			}, nil
		}
	}
	return IMSProfile{}, errors.New("IMS WDS profile is unavailable")
}

func isIMSProfile(settings qcom.WDSProfileSettings) bool {
	// Some carrier-provisioned Qualcomm profiles omit optional IMS metadata. The
	// APN is the portable identifier exposed consistently by QMI and AT interfaces.
	return settings.APNKnown && strings.EqualFold(strings.TrimSpace(settings.APN), "ims")
}

func imsProfilePDNType(settings qcom.WDSProfileSettings) string {
	if !settings.PDPKnown {
		return ""
	}
	switch settings.PDPType {
	case qcom.WDSPDPTypeIPv4:
		return "ipv4"
	case qcom.WDSPDPTypeIPv6:
		return "ipv6"
	case qcom.WDSPDPTypeIPv4v6:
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
