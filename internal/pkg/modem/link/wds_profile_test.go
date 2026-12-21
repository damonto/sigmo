package link

import (
	"errors"
	"testing"

	"github.com/damonto/wwan-go/qcom/idl/wds"
)

func TestSelectWDSProfileIndex(t *testing.T) {
	profile := func(index uint8, apn string, pdp wds.PDPType) wdsProfile {
		return wdsProfile{index: index, apn: &apn, pdpType: &pdp}
	}
	profiles := []wdsProfile{
		profile(3, "other", wds.PDPTypePDPIPv4),
		profile(4, "ereseller", wds.PDPTypePDPIpv4v6),
		profile(5, "ereseller", wds.PDPTypePDPIPv4),
		profile(6, "ereseller", wds.PDPTypePDPIPv6),
	}
	tests := []struct {
		name       string
		apn        string
		preference wds.IPFamilyPreference
		profiles   []wdsProfile
		want       uint8
		wantErr    bool
		wantIs     error
	}{
		{name: "exact IPv4", apn: "ereseller", preference: wds.IPFamilyPrefIPv4, profiles: profiles, want: 5},
		{name: "exact IPv6", apn: " EReseller ", preference: wds.IPFamilyPrefIPv6, profiles: profiles, want: 6},
		{name: "dual stack fallback", apn: "ereseller", preference: wds.IPFamilyPrefIPv6, profiles: profiles[:2], want: 4},
		{name: "profile not found", apn: "missing", preference: wds.IPFamilyPrefIPv4, profiles: profiles, wantErr: true, wantIs: errWDSProfileNotFound},
		{name: "APN required", preference: wds.IPFamilyPrefIPv4, profiles: profiles, wantErr: true},
		{name: "IP preference required", apn: "ereseller", profiles: profiles, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectWDSProfileIndex(tt.apn, tt.preference, tt.profiles)
			if tt.wantErr {
				if err == nil {
					t.Fatal("selectWDSProfileIndex() error = nil, want non-nil")
				}
				if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
					t.Fatalf("selectWDSProfileIndex() error = %v, want %v", err, tt.wantIs)
				}
				return
			}
			if err != nil {
				t.Fatalf("selectWDSProfileIndex() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("selectWDSProfileIndex() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSelectWDSDualStackProfileIndex(t *testing.T) {
	profile := func(index uint8, apn string, pdp wds.PDPType) wdsProfile {
		return wdsProfile{index: index, apn: &apn, pdpType: &pdp}
	}
	profiles := []wdsProfile{
		profile(4, "ereseller", wds.PDPTypePDPIPv4),
		profile(5, "ereseller", wds.PDPTypePDPIPv6),
		profile(6, "ereseller", wds.PDPTypePDPIpv4v6),
	}
	tests := []struct {
		name     string
		apn      string
		profiles []wdsProfile
		want     uint8
		wantErr  bool
		wantIs   error
	}{
		{name: "shared dual-stack profile", apn: " EReseller ", profiles: profiles, want: 6},
		{name: "separate family profiles are not shared", apn: "ereseller", profiles: profiles[:2], wantErr: true, wantIs: errWDSProfileNotFound},
		{name: "APN required", profiles: profiles, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectWDSDualStackProfileIndex(tt.apn, tt.profiles)
			if tt.wantErr {
				if err == nil {
					t.Fatal("selectWDSDualStackProfileIndex() error = nil, want non-nil")
				}
				if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
					t.Fatalf("selectWDSDualStackProfileIndex() error = %v, want %v", err, tt.wantIs)
				}
				return
			}
			if err != nil {
				t.Fatalf("selectWDSDualStackProfileIndex() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("selectWDSDualStackProfileIndex() = %d, want %d", got, tt.want)
			}
		})
	}
}
