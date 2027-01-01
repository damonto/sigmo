package esim

import (
	"github.com/damonto/euicc-go/sgp22"

	appesim "github.com/damonto/sigmo/internal/app/esim"
)

func profilePreviewFrom(info *sgp22.ProfileInfo) downloadProfilePreview {
	profile := appesim.DescribeProfile(info)
	return downloadProfilePreview{
		ICCID:               profile.ICCID,
		ServiceProviderName: profile.ServiceProviderName,
		ProfileName:         profile.ProfileName,
		ProfileNickname:     profile.ProfileNickname,
		ProfileState:        profile.ProfileStateName,
		ProfileOwner:        profile.ProfileOwner,
		Icon:                profile.Icon,
		RegionCode:          profile.RegionCode,
	}
}
