package esim

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/pkg/carrier"
)

func profileDisplayName(info *sgp22.ProfileInfo) string {
	if info.ProfileNickname != "" {
		return info.ProfileNickname
	}
	return info.ProfileName
}

func profileRegion(info *sgp22.ProfileInfo) string {
	carrierInfo := carrier.Lookup(info.ProfileOwner.MCC() + info.ProfileOwner.MNC())
	return carrierInfo.Region
}

func profileIconDataURL(icon sgp22.ProfileIcon) string {
	fileType := icon.FileType()
	if fileType == "" {
		return ""
	}
	return fmt.Sprintf("data:%s;base64,%s", fileType, base64.StdEncoding.EncodeToString(icon))
}

// ProfileDisplay returns the user-facing name and embedded icon of a card profile.
func ProfileDisplay(info *sgp22.ProfileInfo) (label, icon string) {
	return profileDisplayName(info), profileIconDataURL(info.Icon)
}

func profileResponseFrom(info *sgp22.ProfileInfo, seID, seLabel, seEID string) Profile {
	profile := DescribeProfile(info)
	profile.SEID = seID
	profile.SELabel = seLabel
	profile.EID = seEID
	return profile
}

// DescribeProfile returns the metadata reported by a card for inventory and provisioning.
func DescribeProfile(info *sgp22.ProfileInfo) Profile {
	label, icon := ProfileDisplay(info)
	return Profile{
		Name:                label,
		ServiceProviderName: info.ServiceProviderName,
		ICCID:               info.ICCID.String(),
		ISDPAID:             info.ISDPAID.String(),
		Icon:                icon,
		ProfileName:         info.ProfileName,
		ProfileNickname:     info.ProfileNickname,
		ProfileState:        uint8(info.ProfileState),
		ProfileStateName:    info.ProfileState.String(),
		ProfileClass:        info.ProfileClass.String(),
		ProfileOwner:        profileOwnerResponse(info.ProfileOwner),
		RegionCode:          profileRegion(info),
	}
}

func profileOwnerResponse(owner sgp22.OperatorId) ProfileOwner {
	return ProfileOwner{
		MCC:  owner.MCC(),
		MNC:  owner.MNC(),
		GID1: strings.ToUpper(hex.EncodeToString(owner.GID1)),
		GID2: strings.ToUpper(hex.EncodeToString(owner.GID2)),
	}
}
