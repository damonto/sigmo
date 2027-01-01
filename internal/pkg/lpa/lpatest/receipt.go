// Package lpatest builds synthetic LPA outcomes for installation tests.
package lpatest

import (
	"github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"
)

// InstallationResult returns an installation outcome with optional ICCID metadata.
func InstallationResult(iccid sgp22.ICCID, installed bool) *lpa.ProfileResult {
	return &lpa.ProfileResult{
		Installed: installed,
		Installation: &sgp22.LoadBoundProfilePackageResponse{
			Notification: &sgp22.NotificationMetadata{ICCID: iccid, Address: "smdp.example"},
		},
	}
}
