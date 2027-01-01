package esimtransfer

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/damonto/euicc-go/bertlv"
	"github.com/damonto/euicc-go/sgp22"

	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	"github.com/damonto/sigmo/internal/pkg/modem"
)

type fallbackReader struct {
	id       sgp22.ICCID
	profiles []*sgp22.ProfileInfo
}

func (*fallbackReader) EID() ([]byte, error) {
	return bytes.Repeat([]byte{0x89}, 16), nil
}

func (r *fallbackReader) ListProfile(criterion any, tags []bertlv.Tag) ([]*sgp22.ProfileInfo, error) {
	id, ok := criterion.(sgp22.ICCID)
	if !ok || !bytes.Equal(id, r.id) || len(tags) != 1 || !tags[0].Equal(sgp22.TagProfilePolicyRules) {
		return nil, errors.New("expected policy lookup by source ICCID")
	}
	return r.profiles, nil
}

func TestCheckSourceFallback(t *testing.T) {
	active := testProfile(sgp22.ProfileEnabled)
	denyDisable := testProfile(sgp22.ProfileEnabled)
	denyDisable.ProfilePolicyRules.DisablingNotAllowed = true
	denyDelete := testProfile(sgp22.ProfileEnabled)
	denyDelete.ProfilePolicyRules.DeletionNotAllowed = true
	other := testProfile(sgp22.ProfileEnabled)
	other.ICCID = sgp22.ICCID{0x98, 0x11}
	const same = "89898989898989898989898989898989"
	for _, tc := range []struct {
		name, eid string
		profiles  []*sgp22.ProfileInfo
		want      error
	}{
		{"approved source", same, []*sgp22.ProfileInfo{active}, nil},
		{"disable forbidden", same, []*sgp22.ProfileInfo{denyDisable}, sgp22.ErrPolicyNotAllowed},
		{"delete forbidden", same, []*sgp22.ProfileInfo{denyDelete}, sgp22.ErrPolicyNotAllowed},
		{"replacement card", strings.Repeat("88", 16), []*sgp22.ProfileInfo{active}, modem.ErrSIMActivationChanged},
		{"wrong profile", same, []*sgp22.ProfileInfo{other}, modem.ErrSIMActivationChanged},
		{"no profile", same, nil, modem.ErrSIMActivationChanged},
		{"ambiguous", same, []*sgp22.ProfileInfo{active, other}, modem.ErrSIMActivationChanged},
		{"already disabled", same, []*sgp22.ProfileInfo{testProfile(sgp22.ProfileDisabled)}, modem.ErrSIMActivationChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &fallbackReader{id: active.ICCID, profiles: tc.profiles}
			err := checkSourceFallback(reader, ilpa.CardIdentity{EID: tc.eid}, active.ICCID)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error=%v, want %v", err, tc.want)
			}
		})
	}
}
