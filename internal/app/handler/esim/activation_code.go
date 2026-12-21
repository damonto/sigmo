package esim

import (
	"strings"

	elpa "github.com/damonto/euicc-go/lpa"

	"github.com/damonto/sigmo/internal/pkg/lpa"
)

func buildActivationCode(start downloadClientMessage) (*elpa.ActivationCode, error) {
	var smdp lpa.SMDPAddress
	if err := smdp.UnmarshalText([]byte(start.SMDP)); err != nil {
		return nil, err
	}
	matchingID := strings.TrimSpace(start.ActivationCode)
	return &elpa.ActivationCode{
		SMDP:       smdp.URL(),
		MatchingID: matchingID,
	}, nil
}
