package internet

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

func TestSecondaryAPN(t *testing.T) {
	for _, tc := range []struct{ manual, want string }{
		{" web.mnc003.mcc454.gprs ", "web.mnc003.mcc454.gprs"},
		{"other", "other"},
		{"", ""},
		{"   ", ""},
		{"web", "web"},
		{"WEB", "WEB"},
		{"bad..name", ""},
		{strings.Repeat("a", 64), ""},
	} {
		prefs, err := validatedPreferences(Preferences{DualDialEnabled: true, APN: "web", SecondaryAPN: tc.manual})
		if prefs.SecondaryAPN != tc.want || errors.Is(err, ErrSecondaryAPN) != (tc.want == "") {
			t.Errorf("secondary APN %q returned %q, %v", tc.manual, prefs.SecondaryAPN, err)
		}
	}
}

func TestSecondaryAPNWithRememberedPrimary(t *testing.T) {
	ctx := t.Context()
	c := &Connector{state: testStore(t)}
	m := fakeInternetModem{modemID: "modem", iccidValue: "sim"}
	// Earlier releases stored an empty secondary name for automatic selection.
	if err := c.saveInternetPreferences(ctx, "sim", Preferences{APN: "old", DualDialEnabled: true}); err != nil {
		t.Fatal(err)
	}
	prefs, ok, err := c.loadInternetPreferences(ctx, "sim")
	if err != nil || !ok || prefs.SecondaryAPN != "" || !prefs.DualDialEnabled {
		t.Fatal("could not read saved preferences", err)
	}
	if _, err := c.prepareConnection(ctx, m, m.simIdentity(), prefs, connectPersistent); !errors.Is(err, ErrSecondaryAPN) {
		t.Fatal("old dual dial without a secondary name returned", err)
	}
	prefs.APN, prefs.SecondaryAPN = "", "OLD"
	setup, err := c.prepareConnection(ctx, m, m.simIdentity(), prefs, connectPersistent)
	if err != nil || setup.prefs.APN != "old" || setup.prefs.SecondaryAPN != "OLD" {
		t.Fatal("could not use the same APN as the remembered primary", err)
	}
	prefs.SecondaryAPN, prefs.DualDialEnabled = "", false
	setup, err = c.prepareConnection(ctx, m, m.simIdentity(), prefs, connectPersistent)
	if err != nil || setup.prefs.APN != "old" {
		t.Fatal("single dial did not restore the primary APN", err)
	}
}

func TestDualDialFallbackAndReconnect(t *testing.T) {
	v4 := netlink.DefaultRoute{Family: netlink.FamilyIPv4}
	v6 := netlink.DefaultRoute{Family: netlink.FamilyIPv6, Metric: 1024}
	if got := fallbackDialMetric(true, []netlink.DefaultRoute{v4, v6}, []netlink.DefaultRoute{v6}); got <= v6.Metric {
		t.Fatal(got)
	}
	if got := fallbackDialMetric(true, []netlink.DefaultRoute{v4}, []netlink.DefaultRoute{v6}); got != secondaryRouteMetric {
		t.Fatal(got)
	}
	saved := Preferences{DualDialEnabled: true, APN: "internet", SecondaryAPN: "other", IPType: "ipv4v6", APNUsername: "name", APNPassword: "password", APNAuth: "pap"}
	saved.SecondaryProfile = &SecondaryAPNProfile{IPType: "ipv6", APNAuth: "chap", APNUsername: "secondary"}
	q := qmapConnection{dual: &dualConnection{}, primary: qmapPDN{tracked: trackedConnection{
		prefs: saved, addresses: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/24")},
	}}}
	response := q.response()
	if response.IPType != "ipv4" {
		t.Fatal(response.IPType)
	}
	prefs := response.ReconnectPreferences()
	if prefs.SecondaryProfile == nil || *prefs.SecondaryProfile != *saved.SecondaryProfile {
		t.Fatal("partial connection lost secondary settings")
	}
	response.SecondaryProfile.APNUsername = "changed"
	if saved.SecondaryProfile.APNUsername != "secondary" || prefs.SecondaryProfile.APNUsername != "secondary" {
		t.Fatal("response shares mutable secondary settings with the connection")
	}
	if prefs.IPType != saved.IPType || !prefs.DualDialEnabled || prefs.SecondaryAPN != saved.SecondaryAPN || prefs.APNUsername != saved.APNUsername || prefs.APNPassword != saved.APNPassword {
		t.Error("partial connection lost requested settings")
	}
	c := &Connector{state: testStore(t)}
	if err := c.saveInternetPreferences(t.Context(), "sim1", prefs); err != nil {
		t.Fatal(err)
	}
	if loaded, ok, err := c.loadInternetPreferences(t.Context(), "sim1"); err != nil || !ok || !loaded.DualDialEnabled || loaded.SecondaryAPN != "other" || loaded.SecondaryProfile == nil || *loaded.SecondaryProfile != *saved.SecondaryProfile {
		t.Fatal("dual preferences not saved", err)
	}
	if _, ok, err := c.loadInternetPreferences(t.Context(), "sim2"); err != nil || ok {
		t.Fatal("preferences leaked across SIMs", err)
	}
}

func TestDialPathReportsOnlyConnectedFamilies(t *testing.T) {
	pdn := qmapPDN{
		monitor: &pdnMonitor{},
		tracked: trackedConnection{addresses: []netip.Prefix{
			netip.MustParsePrefix("10.0.0.2/30"), netip.MustParsePrefix("2001:db8::2/64"),
		}},
	}
	for _, tc := range []struct {
		v4, v6 int32
	}{
		{pdnOnline, pdnOnline}, {pdnOnline, pdnOffline}, {pdnUnknown, pdnOnline}, {pdnOffline, pdnUnknown},
	} {
		pdn.monitor.ipv4.Store(tc.v4)
		pdn.monitor.ipv6.Store(tc.v6)
		path := pdn.dialPath("internet", trafficReading{sessionID: "session"})
		if path.Connected != (tc.v4 == pdnOnline || tc.v6 == pdnOnline) ||
			(len(path.IPv4Addresses) != 0) != (tc.v4 == pdnOnline) || (len(path.IPv6Addresses) != 0) != (tc.v6 == pdnOnline) {
			t.Errorf("states %d/%d: unexpected path %+v", tc.v4, tc.v6, path)
		}
	}
}

func TestSecondarySessionAndTraffic(t *testing.T) {
	v4 := func(dev string, host byte) *modemlink.QMAPSession {
		return &modemlink.QMAPSession{InterfaceName: dev, Info: qcom.PDNInfo{LocalIPv4: net.IPv4(10, 0, 0, host), IPv4SubnetMask: net.IPv4(255, 255, 255, 0), IPv4Gateway: net.IPv4(10, 0, 0, 1)}}
	}
	for _, tc := range []struct {
		name     string
		host     byte
		err      error
		accepted bool
	}{
		{"distinct", 3, nil, true}, {"duplicate", 2, nil, false}, {"rejected", 0, errors.New("denied"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := v4("pdn1", 2)
			secondary := v4("pdn2", tc.host)
			d := &dualConnection{apn: "secondary"}
			q := &qmapConnection{dual: d, primary: qmapPDN{sessions: []*modemlink.QMAPSession{primary}}}
			c := &Connector{}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			parentDeadline, _ := ctx.Deadline()
			c.qmap.openSessions = func(dial context.Context, _ *mmodem.Modem, cfg []modemlink.QMAPConfig) ([]modemlink.QMAPSessionResult, error) {
				if deadline, ok := dial.Deadline(); !ok || !deadline.Before(parentDeadline) {
					t.Fatal("secondary dial could exhaust the primary setup deadline")
				}
				if len(cfg) != 1 || cfg[0].MuxID != 3 || cfg[0].APN != "secondary" || cfg[0].IPPreference != wds.IPFamilyPrefIPv4 || cfg[0].Username != "user" {
					t.Fatal(cfg)
				}
				if tc.err != nil {
					return nil, tc.err
				}
				return []modemlink.QMAPSessionResult{{Session: secondary}}, nil
			}
			d.openSecond(ctx, c, q, Preferences{APN: "primary", APNUsername: "user", IPType: "ipv4v6"})
			if (len(d.secondary.sessions) == 1) != tc.accepted || len(q.primary.sessions) != 1 {
				t.Fatal("wrong session ownership")
			}
			if !tc.accepted {
				return
			}
			counts := map[string]netlink.LinkBytes{"pdn1": {Index: 1}, "pdn2": {Index: 2}}
			c.diagnostics.readLinkBytes = func(name string) (netlink.LinkBytes, error) {
				link, ok := counts[name]
				if !ok {
					return netlink.LinkBytes{}, netlink.ErrInterfaceNotFound
				}
				return link, nil
			}
			q.primary.tracked = trackedConnection{interfaceName: "pdn1", traffic: c.diagnostics.startConnectionTraffic("pdn1")}
			d.secondary.tracked = trackedConnection{interfaceName: "pdn2", traffic: c.diagnostics.startConnectionTraffic("pdn2")}
			q.primary.monitor = &pdnMonitor{}
			d.secondary.monitor = &pdnMonitor{}
			q.primary.monitor.ipv4.Store(pdnOnline)
			d.secondary.monitor.ipv4.Store(pdnOnline)
			counts["pdn1"] = netlink.LinkBytes{Index: 1, RXBytes: 100, TXBytes: 50}
			counts["pdn2"] = netlink.LinkBytes{Index: 2, RXBytes: 200, TXBytes: 25}
			result := c.diagnostics.readQMAPTraffic(q).status()
			if result.Sample.RXBytes != 300 || result.Sample.TXBytes != 75 || result.DualDial.Primary.RXBytes != 100 || result.DualDial.Secondary.TXBytes != 25 {
				t.Fatal(result.Sample, result.DualDial)
			}
			route := netlink.DefaultRoute{Interface: "pdn1", Family: netlink.FamilyIPv4, Source: netip.MustParseAddr("10.0.0.2"), Metric: 1000}
			q.primary.tracked.routes = []netlink.DefaultRoute{route}
			c.host.routes.defaultRoutes = func() ([]netlink.DefaultRoute, error) {
				return []netlink.DefaultRoute{route, {Interface: "ens18", Family: netlink.FamilyIPv4}}, nil
			}
			d.reconcile(t.Context(), c, q)
			if d.ipv4.status != DialDefaultConflict || d.ipv6.status != DialUnavailable {
				t.Fatalf("after route conflict: IPv4=%v, IPv6=%v", d.ipv4.status, d.ipv6.status)
			}
			d.secondary.monitor.ipv4.Store(pdnOffline)
			d.reconcile(t.Context(), c, q)
			if d.ipv4.status != DialUnavailable || q.primary.monitor.lost() || !d.secondary.monitor.lost() {
				t.Fatal("secondary failure must leave primary online")
			}
			delete(counts, "pdn2")
			counts["pdn1"] = netlink.LinkBytes{Index: 1, RXBytes: 120, TXBytes: 55}
			offline := c.diagnostics.readQMAPTraffic(q).status()
			if offline.Sample == nil || offline.Sample.RXBytes != 320 || offline.Sample.TXBytes != 80 {
				t.Fatalf("session totals with the secondary mux missing = %+v", offline)
			}
			// Include bytes received after the last sample exactly once, even
			// when cleanup runs again before a new secondary call opens.
			counts["pdn2"] = netlink.LinkBytes{Index: 2, RXBytes: 240, TXBytes: 30}
			for range 2 {
				if err := d.closeSecond(t.Context(), c); err != nil {
					t.Fatal(err)
				}
				current := c.diagnostics.readQMAPTraffic(q).status()
				path := current.DualDial.Secondary
				if path.Connected || path.InterfaceName != "" || path.RXBytes != 240 || path.TXBytes != 30 {
					t.Fatalf("released secondary path = %+v", path)
				}
				if current.SessionID != result.SessionID || current.Sample.RXBytes != 360 || current.Sample.TXBytes != 85 {
					t.Fatalf("session totals after secondary release = %+v", current.Sample)
				}
			}
			// A replacement mux gets its own baseline even when the kernel reuses its name.
			counts["pdn2"] = netlink.LinkBytes{Index: 3, RXBytes: 1000, TXBytes: 400}
			d.secondary.tracked = trackedConnection{interfaceName: "pdn2", traffic: c.diagnostics.startConnectionTraffic("pdn2")}
			counts["pdn2"] = netlink.LinkBytes{Index: 3, RXBytes: 1020, TXBytes: 410}
			current := c.diagnostics.readQMAPTraffic(q).status()
			if current.SessionID != result.SessionID || current.Sample == nil || current.Sample.RXBytes != 380 || current.Sample.TXBytes != 95 {
				t.Fatalf("session totals after secondary redial = %+v", current)
			}
			// Starting a new primary session clears both paths' accumulated bytes.
			next := &qmapConnection{dual: &dualConnection{}}
			next.primary.tracked = trackedConnection{interfaceName: "pdn1", traffic: c.diagnostics.startConnectionTraffic("pdn1")}
			next.dual.secondary.tracked = trackedConnection{interfaceName: "pdn2", traffic: c.diagnostics.startConnectionTraffic("pdn2")}
			current = c.diagnostics.readQMAPTraffic(next).status()
			if current.SessionID == result.SessionID || current.Sample == nil || current.Sample.RXBytes != 0 || current.Sample.TXBytes != 0 {
				t.Fatalf("new session inherited traffic: %+v", current)
			}
		})
	}
}

func TestSecondaryProfileValidation(t *testing.T) {
	atLimit := strings.Repeat("界", 100)
	for _, tc := range []struct {
		user, pass string
		wantErr    bool
	}{{atLimit, atLimit, false}, {atLimit + "x", "", true}, {"", atLimit + "x", true}} {
		err := ValidatePreferences(Preferences{SecondaryProfile: &SecondaryAPNProfile{APNUsername: tc.user, APNPassword: tc.pass}})
		if errors.Is(err, ErrSecondaryCredentials) != tc.wantErr || err != nil && !tc.wantErr {
			t.Fatalf("unexpected secondary credential validation result: %v", err)
		}
	}
	submitted := &SecondaryAPNProfile{IPType: " IPv6 ", APNAuth: " CHAP ", APNUsername: " other ", APNPassword: " pw "}
	prefs, err := validatedPreferences(Preferences{SecondaryProfile: submitted})
	if err != nil {
		t.Fatal(err)
	}
	want := SecondaryAPNProfile{IPType: "ipv6", APNAuth: "chap", APNUsername: "other", APNPassword: " pw "}
	if *prefs.SecondaryProfile != want || submitted.IPType != " IPv6 " {
		t.Fatal("profile normalization changed the caller's draft or password")
	}
	if !prefs.requiresProfile() || !hasInternetPreference(prefs) {
		t.Fatal("disabled dual dial discarded independent secondary settings")
	}
	for _, profile := range []SecondaryAPNProfile{{IPType: "ipv8"}, {APNAuth: "invalid"}} {
		if err := ValidatePreferences(Preferences{SecondaryProfile: &profile}); err == nil {
			t.Fatal("invalid secondary profile was accepted")
		}
	}
}

func TestSecondaryProfileFamilies(t *testing.T) {
	const v4, v6 = wds.IPFamilyPrefIPv4, wds.IPFamilyPrefIPv6
	ipv4Session := func(dev string, host byte) *modemlink.QMAPSession {
		return &modemlink.QMAPSession{InterfaceName: dev, Info: qcom.PDNInfo{
			LocalIPv4: net.IPv4(10, 0, 0, host), IPv4SubnetMask: net.IPv4(255, 255, 255, 0), IPv4Gateway: net.IPv4(10, 0, 0, 1),
		}}
	}
	ipv6Session := func(dev, addr string) *modemlink.QMAPSession {
		return &modemlink.QMAPSession{InterfaceName: dev, Info: qcom.PDNInfo{
			LocalIPv6: net.ParseIP(addr), IPv6PrefixLength: 64, IPv6Gateway: net.ParseIP("2001:db8::1"),
		}}
	}
	primary4, primary6 := ipv4Session("pdn1", 2), ipv6Session("pdn1", "2001:db8::2")
	second4, second6 := ipv4Session("pdn3", 3), ipv6Session("pdn3", "2001:db8::3")
	for _, tc := range []struct {
		name, ipType   string
		primary        []*modemlink.QMAPSession
		wantFamilies   []wds.IPFamilyPreference
		secondary      []*modemlink.QMAPSession
		wantAccepted   int
		wantV4, wantV6 bool
	}{
		{"both dual stack", "ipv4v6", []*modemlink.QMAPSession{primary6, primary4}, []wds.IPFamilyPreference{v4, v6}, []*modemlink.QMAPSession{second4, second6}, 2, true, true},
		{"only IPv4 shared", "ipv4v6", []*modemlink.QMAPSession{primary4}, []wds.IPFamilyPreference{v4, v6}, []*modemlink.QMAPSession{second4, second6}, 2, true, false},
		{"no common family", "ipv6", []*modemlink.QMAPSession{primary4}, []wds.IPFamilyPreference{v6}, []*modemlink.QMAPSession{second6}, 1, false, false},
		{"duplicate IPv6 at another index", "ipv6", []*modemlink.QMAPSession{primary4, primary6}, []wds.IPFamilyPreference{v6}, []*modemlink.QMAPSession{ipv6Session("pdn3", "2001:db8::2")}, 0, false, false},
		{"interface reused across families", "ipv6", []*modemlink.QMAPSession{primary4}, []wds.IPFamilyPreference{v6}, []*modemlink.QMAPSession{ipv6Session("pdn1", "2001:db8::3")}, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Connector{}
			c.qmap.openSessions = func(_ context.Context, _ *mmodem.Modem, configs []modemlink.QMAPConfig) ([]modemlink.QMAPSessionResult, error) {
				if len(configs) != len(tc.wantFamilies) {
					t.Fatalf("secondary requested %d families, want %d", len(configs), len(tc.wantFamilies))
				}
				results := make([]modemlink.QMAPSessionResult, len(configs))
				for i, cfg := range configs {
					if cfg.IPPreference != tc.wantFamilies[i] || cfg.APN != "other" || cfg.MuxID != secondaryMux || cfg.Username != "" || cfg.Password != "" || cfg.Authentication != wds.MaskAuthPrefChap {
						t.Fatal("secondary call used incorrect family or credentials")
					}
					results[i].Session = tc.secondary[i]
				}
				return results, nil
			}
			q := &qmapConnection{primary: qmapPDN{sessions: tc.primary, monitor: &pdnMonitor{}}}
			for _, session := range tc.primary {
				nets, err := qmapNetworks(session.Info)
				if err != nil {
					t.Fatal(err)
				}
				r := nets[0]
				family := netlink.FamilyIPv6
				if r.prefix.Addr().Is4() {
					family = netlink.FamilyIPv4
				}
				q.primary.monitor.state(family).Store(pdnOnline)
				q.primary.tracked.routes = append(q.primary.tracked.routes, netlink.DefaultRoute{Family: family, Source: r.prefix.Addr(), Gateway: r.gateway, Interface: session.InterfaceName})
			}
			d := &dualConnection{apn: "other"}
			d.openSecond(t.Context(), c, q, Preferences{APNUsername: "primary", APNPassword: "secret", APNAuth: "pap", SecondaryProfile: &SecondaryAPNProfile{IPType: tc.ipType, APNAuth: "chap"}})
			if len(d.secondary.sessions) != tc.wantAccepted {
				t.Fatalf("accepted %d sessions, want %d", len(d.secondary.sessions), tc.wantAccepted)
			}
			d.secondary.tracked.interfaceName = d.secondary.link.interfaceName
			d.secondary.monitor = &pdnMonitor{}
			for _, n := range d.secondary.link.networks {
				if n.prefix.Addr().Is4() {
					d.secondary.monitor.ipv4.Store(pdnOnline)
				} else {
					d.secondary.monitor.ipv6.Store(pdnOnline)
				}
			}
			_, _, v4Ready := d.paths(q, netlink.FamilyIPv4)
			_, _, v6Ready := d.paths(q, netlink.FamilyIPv6)
			if v4Ready != tc.wantV4 || v6Ready != tc.wantV6 {
				t.Fatalf("ECMP path pair availability: IPv4=%t IPv6=%t", v4Ready, v6Ready)
			}
		})
	}
}
