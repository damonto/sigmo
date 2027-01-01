package internet

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"testing"

	"github.com/damonto/sigmo/internal/pkg/netlink"
)

func TestPreferenceUpdateRechecksDiscoveredBearer(t *testing.T) {
	ctx := t.Context()
	c, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatal(err)
	}
	probeErr := errors.New("bearer list unavailable")
	m := fakeInternetModem{modemID: "modem", iccidValue: "sim", listErr: probeErr}
	old := trackedConnection{
		bearerPath: 1, interfaceName: "test-old", activation: m.simIdentity(), modemGeneration: m.generation(),
	}
	c.sessions.storeBearerAndPreferences(m.id(), old)
	observed := &Connection{Status: StatusConnected, Bearer: 2, InterfaceName: "test-new"}
	defer c.sessions.lockModem(m.id())()
	if err := c.updateBearerPreferences(ctx, m, m.simIdentity(), observed, ConnectionPreferences{AlwaysOn: true}); !errors.Is(err, probeErr) {
		t.Fatalf("update discovered bearer = %v, want probe failure", err)
	}
	if _, found, err := c.loadInternetPreferences(ctx, m.profileID()); err != nil || found {
		t.Fatalf("preferences saved through the old session: found = %t, err = %v", found, err)
	}
}

func TestProxyCleanupPreservesInterfaceOwner(t *testing.T) {
	ctx := t.Context()
	proxy := NewProxy(ProxyConfig{ListenAddress: "127.0.0.1", Password: "test"})
	c, err := NewConnector(ConnectorConfig{State: testStore(t), Proxy: proxy})
	if err != nil {
		t.Fatal(err)
	}
	const owner, other, name = "first-modem", "second-modem", "test-wwan"
	t.Cleanup(func() {
		if err := errors.Join(proxy.Unregister(owner), proxy.Unregister(other)); err != nil {
			t.Error(err)
		}
	})
	defer c.host.lockRoutes()()
	if err := c.host.applyProxyPreference(ctx, owner, name, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := c.host.applyProxyPreference(ctx, other, name, nil, true); err == nil {
		t.Fatal("expected a conflict with the interface owner")
	}
	if _, found, err := c.host.persistence.loadProxyStateForModem(ctx, owner, name); err != nil || !found {
		t.Fatalf("rollback lost the owner's binding: found = %t, err = %v", found, err)
	}
	if !proxy.Status(owner).Enabled || proxy.Status(other).Enabled {
		t.Fatal("rollback changed the active bindings")
	}

	expired, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.host.cleanupProxyForModem(expired, owner); !errors.Is(err, context.Canceled) {
		t.Fatalf("cleanup error = %v, want storage cancellation", err)
	}
	if proxy.Status(owner).Enabled {
		t.Fatal("disconnected modem left its proxy running")
	}
}

func TestUpdateTrackedDefaultRoute(t *testing.T) {
	cellular := netlink.DefaultRoute{
		Interface: "wwan0",
		Family:    netlink.FamilyIPv4,
		Gateway:   netip.MustParseAddr("10.0.0.1"),
		Source:    netip.MustParseAddr("10.0.0.2"),
		Metric:    secondaryRouteMetric,
	}
	other := netlink.DefaultRoute{
		Interface: "eth0",
		Family:    netlink.FamilyIPv4,
		Gateway:   netip.MustParseAddr("192.0.2.1"),
		Source:    netip.MustParseAddr("192.0.2.2"),
		Metric:    100,
	}
	current := []netlink.DefaultRoute{cellular, other}
	routeOps := defaultRouteOps{
		defaultRoutes: func() ([]netlink.DefaultRoute, error) { return slices.Clone(current), nil },
		addDefaultRoute: func(route netlink.DefaultRoute) error {
			if defaultRouteExists(route, current) {
				return netlink.ErrDefaultRouteExists
			}
			current = append(current, route)
			return nil
		},
		deleteDefaultRoute: func(route netlink.DefaultRoute) error {
			for i, candidate := range current {
				if sameDefaultRoute(candidate, route) {
					current = append(current[:i], current[i+1:]...)
					break
				}
			}
			return nil
		},
	}

	connector, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatalf("NewConnector() error = %v", err)
	}
	connector.host.routes = routeOps
	resolver := newTestSystemDNS("wwan0")
	connector.host.systemDNS = resolver
	connector.host.routes.linkID = resolver.linkID
	tracked := trackedConnection{
		interfaceName: "wwan0",
		carrierDNS:    []string{"10.0.0.53"},
		prefs:         Preferences{APN: "internet", DefaultRoute: false},
		routes:        []netlink.DefaultRoute{cellular},
		routeMetric:   secondaryRouteMetric,
	}

	updated, err := updateTestDefaultRoute(t.Context(), connector, "modem-1", tracked, true)
	if err != nil {
		t.Fatalf("enable default route: %v", err)
	}
	if !updated.prefs.DefaultRoute || updated.routeMetric != defaultRouteMetric {
		t.Fatalf("enabled route state = %+v, want default route metric %d", updated, defaultRouteMetric)
	}
	if got := resolver.configs[1]; !slices.Equal(got.domains, []dnsDomain{rootDNSDomain}) {
		t.Fatalf("installed DNS = %+v", got)
	}

	updated, err = updateTestDefaultRoute(t.Context(), connector, "modem-1", updated, false)
	if err != nil {
		t.Fatalf("disable default route: %v", err)
	}
	if updated.prefs.DefaultRoute || updated.routeMetric < secondaryRouteMetric {
		t.Fatalf("disabled route state = %+v, want secondary route", updated)
	}
	if got := resolver.configs[1]; dnsConfigured(got) {
		t.Fatalf("DNS after demotion = %+v", got)
	}
}

func TestUpdateTrackedPreferencesPersistsAlwaysOn(t *testing.T) {
	connector, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatalf("NewConnector() error = %v", err)
	}
	modem := fakeInternetModem{modemID: "modem-1", iccidValue: "profile-1"}
	tracked := trackedConnection{
		interfaceName: "wwan0",
		activation:    modem.simIdentity(),
		prefs:         Preferences{APN: "internet"},
	}

	updated, err := connector.updateTrackedPreferences(t.Context(), modem, tracked, ConnectionPreferences{AlwaysOn: true})
	if err != nil {
		t.Fatalf("enable Always On: %v", err)
	}
	if !updated.prefs.AlwaysOn {
		t.Fatal("updated preferences AlwaysOn = false, want true")
	}
	if _, ok, err := connector.loadAlwaysOnStateForProfile(t.Context(), "profile-1"); err != nil || !ok {
		t.Fatalf("load Always On state = ok %t, err %v; want saved state", ok, err)
	}

	updated, err = connector.updateTrackedPreferences(t.Context(), modem, updated, ConnectionPreferences{})
	if err != nil {
		t.Fatalf("disable Always On: %v", err)
	}
	if updated.prefs.AlwaysOn {
		t.Fatal("updated preferences AlwaysOn = true, want false")
	}
	if _, ok, err := connector.loadAlwaysOnStateForProfile(t.Context(), "profile-1"); err != nil || ok {
		t.Fatalf("load cleared Always On state = ok %t, err %v; want absent", ok, err)
	}
}

func TestUpdateQMAPPreferencesPersistsAlwaysOn(t *testing.T) {
	connector, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatalf("NewConnector() error = %v", err)
	}
	modem := fakeInternetModem{modemID: "modem-1", iccidValue: "profile-1"}
	connection := &qmapConnection{
		primary: qmapPDN{tracked: trackedConnection{
			interfaceName: "qmimux0",
			activation:    modem.simIdentity(),
			prefs:         Preferences{APN: "internet"},
		}},
	}

	updated, err := connector.updateQMAPPreferences(t.Context(), modem, connection, ConnectionPreferences{AlwaysOn: true})
	if err != nil {
		t.Fatalf("update QMAP preferences: %v", err)
	}
	if !updated.primary.tracked.prefs.AlwaysOn {
		t.Fatalf("QMAP preferences = %+v, want Always On enabled", updated)
	}
	if got := connector.sessions.qmapConnectionFor("modem-1", 0, modem.simIdentity()); got != updated {
		t.Fatalf("stored QMAP connection = %p, want %p", got, updated)
	}
	if _, ok, err := connector.loadAlwaysOnStateForProfile(t.Context(), "profile-1"); err != nil || !ok {
		t.Fatalf("load QMAP Always On state = ok %t, err %v; want saved state", ok, err)
	}
}

func TestUpdateQMAPPreferencesDisablesDefaultRoute(t *testing.T) {
	otherOriginal := netlink.DefaultRoute{Interface: "eth0", Family: netlink.FamilyIPv4, Metric: defaultRouteMetric}
	otherReplacement := otherOriginal
	otherReplacement.Metric = defaultRouteMetric + 11
	qmapRoute := netlink.DefaultRoute{Interface: "qmimux0", Family: netlink.FamilyIPv4, Metric: defaultRouteMetric}
	current := []netlink.DefaultRoute{otherReplacement, qmapRoute}
	routeOps := defaultRouteOps{
		defaultRoutes: func() ([]netlink.DefaultRoute, error) { return slices.Clone(current), nil },
		addDefaultRoute: func(route netlink.DefaultRoute) error {
			if defaultRouteExists(route, current) {
				return netlink.ErrDefaultRouteExists
			}
			current = append(current, route)
			return nil
		},
		deleteDefaultRoute: func(route netlink.DefaultRoute) error {
			for i, candidate := range current {
				if sameDefaultRoute(candidate, route) {
					current = append(current[:i], current[i+1:]...)
					break
				}
			}
			return nil
		},
	}

	connector, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatalf("NewConnector() error = %v", err)
	}
	connector.host.routes = routeOps
	changes := []defaultRouteChange{{Original: otherOriginal, Replacement: otherReplacement}}
	if err := connector.host.persistence.saveRouteStateForModem(t.Context(), "modem-1", "qmimux0", []netlink.DefaultRoute{qmapRoute}, changes); err != nil {
		t.Fatalf("save route state: %v", err)
	}
	connection := &qmapConnection{
		primary: qmapPDN{tracked: trackedConnection{interfaceName: "qmimux0", prefs: Preferences{DefaultRoute: true}, routes: []netlink.DefaultRoute{qmapRoute}, routeChanges: changes}},
	}

	updated, err := connector.updateQMAPPreferences(t.Context(), fakeInternetModem{modemID: "modem-1"},
		connection,
		ConnectionPreferences{},
	)
	if err != nil {
		t.Fatalf("disable QMAP default route: %v", err)
	}
	if updated.primary.tracked.prefs.DefaultRoute {
		t.Fatal("QMAP DefaultRoute = true, want false")
	}
	for _, route := range current {
		if route.Interface != "eth0" && route.Metric == defaultRouteMetric {
			t.Fatalf("cellular route kept default metric: %+v", route)
		}
	}
	if !defaultRouteExists(otherOriginal, current) {
		t.Fatalf("original non-cellular route was not restored: %+v", current)
	}
}

func TestUpdateTrackedPreferencesLeavesRoutesUntouchedWhenProxyFails(t *testing.T) {
	route := dnsTestRoute("wwan0", netlink.FamilyIPv4, secondaryRouteMetric)
	routes := []netlink.DefaultRoute{route}
	connector := newDNSConnector(t, newTestSystemDNS(route.Interface), &routes)
	connector.host.routes.deleteDefaultRoute = func(netlink.DefaultRoute) error {
		t.Fatal("proxy failure should precede any route change")
		return nil
	}
	_, err := connector.updateTrackedPreferences(t.Context(), fakeInternetModem{modemID: "modem-1"},
		dnsTestConnection(route, "10.0.0.53"),
		ConnectionPreferences{DefaultRoute: true, ProxyEnabled: true},
	)
	if !errors.Is(err, ErrProxyNotConfigured) {
		t.Fatalf("update preferences error = %v, want %v", err, ErrProxyNotConfigured)
	}
	if !slices.Equal(routes, []netlink.DefaultRoute{route}) {
		t.Fatalf("routes after failure = %+v, want original route %+v", routes, route)
	}
}

func TestUpdateTrackedPreferencesRestoresAlwaysOnWhenDefaultRouteFails(t *testing.T) {
	ctx := t.Context()
	route := dnsTestRoute("wwan0", netlink.FamilyIPv4, secondaryRouteMetric)
	routes := []netlink.DefaultRoute{route, dnsTestRoute("eth0", netlink.FamilyIPv4, 0)}
	resolver := newTestSystemDNS(route.Interface)
	resolver.checkErr = errSystemDNSUnavailable
	connector := newDNSConnector(t, resolver, &routes)
	modem := fakeInternetModem{modemID: "modem-1", iccidValue: "profile-1"}
	tracked := dnsTestConnection(route, "10.0.0.53")
	tracked.activation = modem.simIdentity()
	tracked.prefs.AlwaysOn = true
	if err := connector.saveInternetPreferences(ctx, modem.profileID(), tracked.prefs); err != nil {
		t.Fatal(err)
	}
	_, err := connector.updateTrackedPreferences(ctx, modem, tracked, ConnectionPreferences{DefaultRoute: true, AlwaysOn: true})
	if !errors.Is(err, ErrDefaultRouteConflict) {
		t.Fatalf("update preferences error = %v, want %v", err, ErrDefaultRouteConflict)
	}
	if got, ok, err := connector.loadAlwaysOnStateForProfile(ctx, modem.profileID()); err != nil || !ok || !reflect.DeepEqual(got, tracked.prefs) {
		t.Fatalf("stored preferences = %+v, %t, %v; want %+v", got, ok, err, tracked.prefs)
	}
}

func TestUpdateCustomDNSKeepsSessionAndPerSIMPreferences(t *testing.T) {
	ctx := t.Context()
	route := dnsTestRoute("wwan0", netlink.FamilyIPv4, secondaryRouteMetric)
	routes := []netlink.DefaultRoute{route}
	c := newDNSConnector(t, newTestSystemDNS(route.Interface), &routes)
	modem := fakeInternetModem{modemID: "modem-1", iccidValue: "profile-1"}
	tracked := dnsTestConnection(route, "10.0.0.53")
	tracked.activation = modem.simIdentity()
	c.diagnostics.startConnectionMonitoring(&tracked)
	connection := &qmapConnection{primary: qmapPDN{tracked: tracked}}
	sessionID := connection.response().SessionID
	want := []string{"9.9.9.9", "2001:db8::53"}
	updated, err := c.updateQMAPPreferences(ctx, modem, connection, ConnectionPreferences{
		CustomDNS: []string{" 9.9.9.9 ", "2001:0db8::53", "::ffff:9.9.9.9"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := updated.response(); got.SessionID != sessionID || !slices.Equal(got.DNS, want) || !slices.Equal(got.CustomDNS, want) {
		t.Fatalf("updated connection = %+v", got)
	}
	if saved := c.connectionPreferences(ctx, modem, modem.profileID(), Preferences{APN: "internet"}); !slices.Equal(saved.CustomDNS, want) {
		t.Fatalf("reconnect DNS = %v, want %v", saved.CustomDNS, want)
	}
	if other := c.connectionPreferences(ctx, modem, "profile-2", Preferences{APN: "internet"}); len(other.CustomDNS) != 0 {
		t.Fatalf("other SIM DNS = %v", other.CustomDNS)
	}
	updated, err = c.updateQMAPPreferences(ctx, modem, updated, ConnectionPreferences{AlwaysOn: true})
	if err != nil || !slices.Equal(updated.response().DNS, want) {
		t.Fatalf("omitted DNS did not keep configuration: %v, %v", updated.response().DNS, err)
	}
	for _, invalid := range []string{"dns.example", "9.9.9.9:53", "[2001:db8::53]:53", "::", "fe80::53%wwan0", "127.0.0.1"} {
		_, err := c.updateQMAPPreferences(ctx, modem, updated, ConnectionPreferences{CustomDNS: []string{"9.9.9.9", invalid}})
		if !errors.Is(err, ErrInvalidCustomDNS) {
			t.Errorf("DNS %q: got %v, want %v", invalid, err, ErrInvalidCustomDNS)
		}
	}
	saved, _, err := c.loadInternetPreferences(ctx, modem.profileID())
	if err != nil || !slices.Equal(saved.CustomDNS, want) || !saved.AlwaysOn {
		t.Fatalf("invalid DNS changed saved preferences: %+v, %v", saved, err)
	}
	updated, err = c.updateQMAPPreferences(ctx, modem, updated, ConnectionPreferences{AlwaysOn: true, CustomDNS: []string{}})
	if err != nil || !slices.Equal(updated.response().DNS, tracked.carrierDNS) || updated.response().SessionID != sessionID {
		t.Fatalf("cleared DNS = %v, error = %v", updated.response().DNS, err)
	}
}

func TestUpdateCustomDNSRefreshesProxyBinding(t *testing.T) {
	ctx := t.Context()
	modem := fakeInternetModem{modemID: "modem-1", iccidValue: "profile-1"}
	route := dnsTestRoute("wwan0", netlink.FamilyIPv4, secondaryRouteMetric)
	routes := []netlink.DefaultRoute{route}
	c := newDNSConnector(t, newTestSystemDNS(route.Interface), &routes)
	tracked := dnsTestConnection(route, "10.0.0.53")
	tracked.activation = modem.simIdentity()
	var dialDNS []string
	dialErr := errors.New("fake proxy dial")
	c.host.proxy = newProxyWithDial(ProxyConfig{ListenAddress: "127.0.0.1", Password: "secret"},
		func(_ context.Context, _ string, servers []string, _, _ string) (net.Conn, error) {
			dialDNS = servers
			return nil, dialErr
		})
	t.Cleanup(func() {
		if err := c.host.proxy.Unregister(modem.id()); err != nil {
			t.Error(err)
		}
	})
	var err error
	for _, servers := range [][]string{nil, {"9.9.9.9"}, {}} {
		tracked, err = c.updateTrackedPreferences(ctx, modem, tracked, ConnectionPreferences{ProxyEnabled: true, CustomDNS: servers})
		if err != nil {
			t.Fatal(err)
		}
		want := servers
		if len(servers) == 0 {
			want = []string{"10.0.0.53"}
		}
		if _, err := c.host.proxy.dial(ctx, modem.id(), "tcp", "example.test:443"); !errors.Is(err, dialErr) || !slices.Equal(dialDNS, want) {
			t.Fatalf("proxy dial DNS = %v, error = %v; want %v, %v", dialDNS, err, want, dialErr)
		}
	}

	cleanupErr := errors.New("cannot persist proxy removal")
	c.host.persistence = proxyCleanupErrorStore{connectionStateStore: c.host.persistence, err: cleanupErr}
	_, err = c.updateTrackedPreferences(ctx, modem, tracked, ConnectionPreferences{CustomDNS: []string{"9.9.9.9"}})
	if !errors.Is(err, cleanupErr) {
		t.Fatalf("disable proxy error = %v, want %v", err, cleanupErr)
	}
	if _, err := c.host.proxy.dial(ctx, modem.id(), "tcp", "example.test:443"); !errors.Is(err, dialErr) || !slices.Equal(dialDNS, []string{"10.0.0.53"}) {
		t.Fatalf("proxy was not restored after failed cleanup: DNS = %v, error = %v", dialDNS, err)
	}
}

type proxyCleanupErrorStore struct {
	connectionStateStore
	err error
}

func (s proxyCleanupErrorStore) deleteProxyStateForModem(context.Context, string, string) error {
	return s.err
}
