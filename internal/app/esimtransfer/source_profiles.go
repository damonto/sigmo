package esimtransfer

import (
	"context"
	"errors"
	"fmt"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/ts43-go"

	"github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/pkg/carrier"
	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

func (s *transferRunner) sourceProfileOptions(ctx context.Context, currentSettings *settings.Settings, req ProfilesRequest) ([]ProfileResponse, error) {
	var configs *ts43.EntitlementConfigs
	if s.carrierConfig != nil {
		config, err := s.carrierConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("load carrier configuration: %w", err)
		}
		configs = config.Entitlements
	}
	switch req.SourceType {
	case SourceSigmo:
		if s.peer == nil {
			return nil, ErrSourceUnsupported
		}
		return []ProfileResponse{s.peer.option}, nil
	case SourceModem:
		return s.modemProfileOptions(ctx, currentSettings, req, configs)
	case SourceCCID, SourceClientCCID:
		return s.ccidProfileOptions(ctx, currentSettings, req, configs)
	default:
		return nil, ErrSourceUnsupported
	}
}

func (s *transferRunner) modemProfileOptions(ctx context.Context, currentSettings *settings.Settings, req ProfilesRequest, configs *ts43.EntitlementConfigs) ([]ProfileResponse, error) {
	modem, err := s.registry.Find(ctx, req.SourceID)
	if err != nil {
		return nil, err
	}
	profiles, err := s.sourceModemProfiles(ctx, modem, currentSettings)
	if err == nil {
		return modemESIMOptions(profiles, configs), nil
	}
	if !errors.Is(err, ilpa.ErrNoSupportedAID) {
		return nil, err
	}
	return s.physicalProfileOptions(ctx, currentSettings, req, configs)
}

func (s *transferRunner) ccidProfileOptions(ctx context.Context, currentSettings *settings.Settings, req ProfilesRequest, configs *ts43.EntitlementConfigs) ([]ProfileResponse, error) {
	profiles, err := s.sourceCCIDProfiles(ctx, currentSettings, req)
	if err == nil {
		return esimOptions(profiles, "", configs), nil
	}
	if !errors.Is(err, ilpa.ErrNoSupportedAID) {
		return nil, err
	}
	return s.physicalProfileOptions(ctx, currentSettings, req, configs)
}

func (s *transferRunner) physicalProfileOptions(ctx context.Context, currentSettings *settings.Settings, req ProfilesRequest, configs *ts43.EntitlementConfigs) ([]ProfileResponse, error) {
	source, err := s.openSource(ctx, currentSettings, startRequest{
		SourceType: req.SourceType,
		SourceID:   req.SourceID,
		SourceIMEI: req.SourceIMEI,
	})
	if err != nil {
		return nil, err
	}
	defer source.Close()

	identity, err := source.channel.Identity(ctx)
	if err != nil {
		return nil, fmt.Errorf("read source SIM identity: %w", err)
	}
	option := physicalOption(*identity, configs)
	return []ProfileResponse{option}, nil
}

func (s *transferRunner) sourceCCIDProfiles(ctx context.Context, currentSettings *settings.Settings, req ProfilesRequest) ([]*sgp22.ProfileInfo, error) {
	start := startRequest{
		SourceType: req.SourceType,
		SourceID:   req.SourceID,
		SourceIMEI: req.SourceIMEI,
	}
	sourceLPA, err := s.newCCIDLPAClient(ctx, currentSettings, start)
	if err != nil {
		return nil, fmt.Errorf("create source LPA client: %w", err)
	}
	defer func() {
		if cerr := sourceLPA.Close(); cerr != nil {
			sourceLPA.Logger().Warn("close source LPA client", "error", cerr)
		}
	}()
	profiles, err := sourceLPA.ListProfile(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("list source profiles: %w", err)
	}
	return profiles, nil
}

func modemESIMOptions(profiles []sourceModemProfile, configs *ts43.EntitlementConfigs) []ProfileResponse {
	response := make([]ProfileResponse, 0, len(profiles))
	for _, profile := range profiles {
		response = append(response, esimOption(profile.profile, profile.seID, configs))
	}
	return response
}

func esimOptions(profiles []*sgp22.ProfileInfo, seID string, configs *ts43.EntitlementConfigs) []ProfileResponse {
	response := make([]ProfileResponse, 0, len(profiles))
	for _, profile := range profiles {
		response = append(response, esimOption(profile, seID, configs))
	}
	return response
}

func esimOption(info *sgp22.ProfileInfo, seID string, configs *ts43.EntitlementConfigs) ProfileResponse {
	profile := esim.DescribeProfile(info)
	owner := profile.ProfileOwner
	supported, reason := transferSupport(ts43.Identity{MCC: owner.MCC, MNC: owner.MNC, GID1: owner.GID1, GID2: owner.GID2}, ts43.SIMTypeESIM, "eSIM", configs)
	id := profile.ICCID
	if seID != "" {
		id = seID + ":" + id
	}
	return ProfileResponse{
		ID:                  id,
		SEID:                seID,
		Type:                ProfileESIM,
		Name:                profile.Name,
		ServiceProviderName: profile.ServiceProviderName,
		ICCID:               profile.ICCID,
		ISDPAID:             profile.ISDPAID,
		Icon:                profile.Icon,
		ProfileName:         profile.ProfileName,
		ProfileNickname:     profile.ProfileNickname,
		ProfileStateName:    profile.ProfileStateName,
		ProfileClass:        profile.ProfileClass,
		ProfileOwner:        ProfileOwnerResponse(owner),
		RegionCode:          profile.RegionCode,
		Enabled:             info.ProfileState == sgp22.ProfileEnabled,
		Supported:           supported,
		UnsupportedReason:   reason,
		CarrierName:         carrierName(owner.MCC + owner.MNC),
	}
}

func physicalOption(identity ts43.Identity, configs *ts43.EntitlementConfigs) ProfileResponse {
	carrierInfo := carrier.Lookup(identity.MCC + identity.MNC)
	supported, reason := transferSupport(identity, ts43.SIMTypePSIM, "pSIM", configs)
	name := carrierInfo.Name
	if name == "" || name == "Unknown" {
		name = identity.MCC + identity.MNC
	}
	carrierName := name
	if carrierInfo.Name == "Unknown" {
		carrierName = ""
	}
	return ProfileResponse{
		ID:                "physical:" + identity.ICCID,
		Type:              ProfilePhysical,
		Name:              name,
		ICCID:             identity.ICCID,
		RegionCode:        carrierInfo.Region,
		Enabled:           true,
		Supported:         supported,
		UnsupportedReason: reason,
		CarrierName:       carrierName,
	}
}

func transferSupport(identity ts43.Identity, simType ts43.SIMType, label string, configs *ts43.EntitlementConfigs) (bool, string) {
	_, err := configs.Discover(identity, simType)
	if err != nil {
		if errors.Is(err, ts43.ErrEntitlementAmbiguous) {
			return false, "carrier entitlement config is ambiguous"
		}
		return false, "carrier does not support " + label + " transfer"
	}
	return true, ""
}

func carrierName(mccmnc string) string {
	carrierInfo := carrier.Lookup(mccmnc)
	if carrierInfo.Name == "Unknown" {
		return ""
	}
	return carrierInfo.Name
}

func findSourceProfileOption(profiles []ProfileResponse, id string) (ProfileResponse, bool) {
	for _, profile := range profiles {
		if profile.ID != id {
			continue
		}
		return profile, true
	}
	return ProfileResponse{}, false
}
