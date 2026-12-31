package connectivity

import (
	"testing"

	"github.com/damonto/sigmo/internal/pkg/internet"
)

func TestDualDialPolicyNames(t *testing.T) {
	if DualDialFromStatus(nil) != nil {
		t.Fatal("single dial should omit both paths")
	}
	for _, tc := range []struct {
		status internet.DialPolicyStatus
		want   string
	}{
		{internet.DialUnavailable, "unavailable"},
		{internet.DialActive, "active"},
		{internet.DialDefaultConflict, "defaultConflict"},
		{internet.DialRouteConflict, "routeConflict"},
		{internet.DialHashConflict, "hashConflict"},
		{internet.DialPolicyStatus(255), "unknown"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			result := DualDialFromStatus(&internet.DualDialStatus{IPv4: tc.status, IPv6: internet.DialUnavailable})
			if result.IPv4 != tc.want || result.IPv6 != "unavailable" {
				t.Fatalf("policy names = %q, %q", result.IPv4, result.IPv6)
			}
		})
	}
}
