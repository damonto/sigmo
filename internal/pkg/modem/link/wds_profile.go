package link

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

var errWDSProfileNotFound = errors.New("WDS profile not found")

type wdsProfile struct {
	index   uint8
	apn     *string
	pdpType *wds.PDPType
}

func wdsProfileIndex(ctx context.Context, client *qcom.Client, apn string, preference wds.IPFamilyPreference) (uint8, error) {
	settings, err := wdsProfileSettings(ctx, client)
	if err != nil {
		return 0, err
	}
	return selectWDSProfileIndex(apn, preference, settings)
}

func wdsDualStackProfileIndex(ctx context.Context, client *qcom.Client, apn string) (uint8, error) {
	settings, err := wdsProfileSettings(ctx, client)
	if err != nil {
		return 0, err
	}
	return selectWDSDualStackProfileIndex(apn, settings)
}

func wdsProfileSettings(ctx context.Context, client *qcom.Client) ([]wdsProfile, error) {
	profiles, err := qcom.Call(ctx, client, &wds.GetProfileListRequest{ProfileType: new(wds.ProfileType3GPP)})
	if err != nil {
		return nil, fmt.Errorf("query WDS profiles: %w", err)
	}
	settings := make([]wdsProfile, 0, len(profiles.ProfileList))
	for _, profile := range profiles.ProfileList {
		id := wds.ProfileIdentifierType{ProfileType: profile.ProfileType, ProfileIndex: profile.ProfileIndex}
		profileSettings, err := qcom.Call(ctx, client, &wds.GetProfileSettingsRequest{Profile: id})
		if err != nil {
			return nil, fmt.Errorf("query WDS profile %d settings: %w", id.ProfileIndex, err)
		}
		settings = append(settings, wdsProfile{index: id.ProfileIndex, apn: profileSettings.APNName, pdpType: profileSettings.PDPType})
	}
	return settings, nil
}

func selectWDSProfileIndex(apn string, preference wds.IPFamilyPreference, profiles []wdsProfile) (uint8, error) {
	apn = strings.TrimSpace(apn)
	if apn == "" {
		return 0, errors.New("WDS APN is required")
	}

	var want wds.PDPType
	switch preference {
	case wds.IPFamilyPrefIPv4:
		want = wds.PDPTypePDPIPv4
	case wds.IPFamilyPrefIPv6:
		want = wds.PDPTypePDPIPv6
	default:
		return 0, fmt.Errorf("unsupported WDS IP preference %d", preference)
	}

	var compatible uint8
	for _, profile := range profiles {
		if profile.apn == nil || !strings.EqualFold(strings.TrimSpace(*profile.apn), apn) || profile.pdpType == nil {
			continue
		}
		if *profile.pdpType == want {
			return profile.index, nil
		}
		if *profile.pdpType == wds.PDPTypePDPIpv4v6 && compatible == 0 {
			compatible = profile.index
		}
	}
	if compatible != 0 {
		return compatible, nil
	}
	return 0, fmt.Errorf("%w: APN %q with IP preference %d", errWDSProfileNotFound, apn, preference)
}

func selectWDSDualStackProfileIndex(apn string, profiles []wdsProfile) (uint8, error) {
	apn = strings.TrimSpace(apn)
	if apn == "" {
		return 0, errors.New("WDS APN is required")
	}
	for _, profile := range profiles {
		if profile.apn == nil || !strings.EqualFold(strings.TrimSpace(*profile.apn), apn) || profile.pdpType == nil {
			continue
		}
		if *profile.pdpType == wds.PDPTypePDPIpv4v6 {
			return profile.index, nil
		}
	}
	return 0, fmt.Errorf("%w: APN %q with dual-stack PDP type", errWDSProfileNotFound, apn)
}
