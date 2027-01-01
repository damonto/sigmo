package esimtransfer

import (
	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/app/esim"
)

func profilePreviewFrom(info *sgp22.ProfileInfo) downloadPreview {
	profile := esim.DescribeProfile(info)
	return downloadPreview{
		ICCID:               profile.ICCID,
		ServiceProviderName: profile.ServiceProviderName,
		ProfileName:         profile.ProfileName,
		ProfileNickname:     profile.ProfileNickname,
		ProfileState:        profile.ProfileStateName,
		ProfileOwner:        ProfileOwnerResponse(profile.ProfileOwner),
		Icon:                profile.Icon,
		RegionCode:          profile.RegionCode,
	}
}
