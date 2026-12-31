package netlink

import (
	"net/netip"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLocalPolicyRules(t *testing.T) {
	for _, rule := range []PolicyRule{
		{Family: FamilyIPv4, LocalOnly: true, Priority: 32762, Table: unix.RT_TABLE_MAIN, Protocol: 201, SuppressDefault: true},
		{Family: FamilyIPv6, LocalOnly: true, Priority: 32763, Table: 22001, Source: netip.MustParseAddr("2001:db8::1"), Protocol: 201},
		{Family: FamilyIPv4, LocalOnly: true, Priority: 32764, Table: 22002, Source: netip.MustParseAddr("10.1.0.2"), Protocol: 201},
	} {
		data, err := policyRuleMessage(rule)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := parsePolicyRule(data); !ok || got != rule {
			t.Fatal(got, rule)
		}
	}
}

func TestMultipathEncoding(t *testing.T) {
	for _, tc := range []struct {
		family        int
		first, second string
	}{
		{FamilyIPv4, "10.1.0.1", "10.2.0.1"}, {FamilyIPv6, "fe80::1", "fe80::2"},
	} {
		r := MultipathRoute{Family: tc.family, Table: 22000, Metric: 100, Protocol: 201, NextHops: []NextHop{
			{Index: 11, Weight: 1, Gateway: netip.MustParseAddr(tc.first)}, {Index: 12, Weight: 2, Gateway: netip.MustParseAddr(tc.second)},
		}}
		data, err := multipathMessage(r)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := parseMultipathRoute(data)
		if !ok || got.Family != r.Family || got.Table != r.Table || got.Metric != r.Metric || got.Protocol != r.Protocol || !slices.Equal(got.NextHops, r.NextHops) {
			t.Fatal(got)
		}
		if _, ok := parseMultipathRoute(data[:len(data)-1]); ok {
			t.Fatal("accepted truncated group")
		}
		r.NextHops[1].Weight = 257
		if _, err := multipathMessage(r); err == nil {
			t.Fatal("accepted invalid weight")
		}
	}
}
