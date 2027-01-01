package internet

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/sigmo/internal/pkg/netlink"
)

type invalidationLeaseProbe struct {
	closeCalls int
	closeErr   error
}

func (l *invalidationLeaseProbe) Close() error {
	l.closeCalls++
	return l.closeErr
}

func reactivateInternetTestSIM(t *testing.T, device *mmodem.Modem) {
	t.Helper()
	release, err := device.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	device.InvalidateSIMActivation()
}

func TestDelayedSIMChangeKeepsNewConnection(t *testing.T) {
	for _, tt := range []struct {
		name  string
		qmap  bool
		iccid string
	}{
		{name: "bearer on reactivated SIM", iccid: "sim"},
		{name: "QMAP before ICCID is known", qmap: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				device := &mmodem.Modem{EquipmentIdentifier: "device", SIM: &mmodem.SIM{Identifier: tt.iccid}}
				c, err := NewConnector(ConnectorConfig{State: testStore(t)})
				if err != nil {
					t.Fatal(err)
				}
				muxRemovals := 0
				c.qmap.removeMuxes = func(*mmodem.Modem, ...uint8) error {
					muxRemovals++
					return nil
				}
				lease := &invalidationLeaseProbe{}
				done := make(chan error, 1)
				state := &modemState{}
				func() {
					defer c.sessions.lockModem(device.EquipmentIdentifier)()
					go func() { done <- c.ReconcileSIMChange(ctx, device) }()
					synctest.Wait()
					reactivateInternetTestSIM(t, device)
					tracked := trackedConnection{modemGeneration: device.Generation(), activation: device.SIMIdentity()}
					if tt.qmap {
						state.qmap = &qmapConnection{generation: device.Generation(), modem: device, primary: qmapPDN{tracked: tracked}}
					} else {
						state.bearer = &tracked
						state.qualcomm410 = qualcomm410State{generation: device.Generation(), selected: true, lease: lease}
					}
					c.sessions.modems[device.EquipmentIdentifier] = state
					if err := c.host.persistence.saveProxyStateForModem(ctx, device.EquipmentIdentifier, "new-interface"); err != nil {
						t.Fatal(err)
					}
				}()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if state.bearer == nil && state.qmap == nil {
					t.Error("delayed notification removed the new Internet connection")
				}
				if muxRemovals != 0 || lease.closeCalls != 0 || state.qualcomm410.reloadPending {
					t.Errorf("current modem resources released: muxes=%d leases=%d reload=%t", muxRemovals, lease.closeCalls, state.qualcomm410.reloadPending)
				}
				if _, ok, err := c.host.persistence.loadProxyStateForModem(ctx, device.EquipmentIdentifier, "new-interface"); err != nil || !ok {
					t.Errorf("new connection's proxy binding present = %t, error = %v", ok, err)
				}
			})
		})
	}
}

func TestSIMChangeCleansOldPathAfterTransportChange(t *testing.T) {
	for _, tt := range []struct {
		name           string
		oldQMAP        bool
		adoptInterface string
		dual           bool
		replacedParent bool
		wantRemoved    []uint8
	}{
		{name: "bearer replaced by QMAP"},
		{name: "bearer interface adopted by QMAP", adoptInterface: "old-link"},
		{name: "QMAP replaced by bearer", oldQMAP: true, wantRemoved: []uint8{internetQMAPMuxID}},
		{name: "QMAP interface adopted by bearer", oldQMAP: true, adoptInterface: "old-link"},
		{name: "dual QMAP replaced by bearer", oldQMAP: true, dual: true, wantRemoved: []uint8{secondaryMux, internetQMAPMuxID}},
		{name: "dual QMAP primary adopted by bearer", oldQMAP: true, dual: true, adoptInterface: "old-link", wantRemoved: []uint8{secondaryMux}},
		{name: "dual QMAP secondary adopted by bearer", oldQMAP: true, dual: true, adoptInterface: "old-secondary", wantRemoved: []uint8{internetQMAPMuxID}},
		{name: "dual QMAP parent already replaced", oldQMAP: true, dual: true, replacedParent: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			device := &mmodem.Modem{EquipmentIdentifier: "device", SIM: &mmodem.SIM{Identifier: "sim"}}
			old := trackedConnection{
				activation: device.SIMIdentity(), modemGeneration: device.Generation(),
				interfaceName: "old-link", prefs: Preferences{ProxyEnabled: true},
			}
			reactivateInternetTestSIM(t, device)
			next := trackedConnection{
				activation: device.SIMIdentity(), modemGeneration: device.Generation(),
				interfaceName: "current-link", prefs: Preferences{ProxyEnabled: true},
			}
			if tt.adoptInterface != "" {
				next.interfaceName = tt.adoptInterface
			}
			proxy := NewProxy(ProxyConfig{})
			c, err := NewConnector(ConnectorConfig{State: testStore(t), Proxy: proxy})
			if err != nil {
				t.Fatal(err)
			}
			// Install only the in-process binding; this case needs no listeners.
			proxy.active[device.EquipmentIdentifier] = ProxyBinding{Username: device.EquipmentIdentifier, InterfaceName: next.interfaceName}
			if err := c.host.persistence.saveProxyStateForModem(ctx, device.EquipmentIdentifier, next.interfaceName); err != nil {
				t.Fatal(err)
			}
			var removed []uint8
			c.qmap.removeMuxes = func(_ *mmodem.Modem, ids ...uint8) error {
				removed = append(removed, ids...)
				return nil
			}
			q := &qmapConnection{modem: device, generation: device.Generation(), primary: qmapPDN{tracked: next}}
			state := &modemState{bearer: &old, qmap: q}
			if tt.oldQMAP {
				q.primary.tracked, state.bearer = old, &next
			}
			if tt.dual {
				q.dual = &dualConnection{secondary: qmapPDN{tracked: trackedConnection{interfaceName: "old-secondary"}}}
				muxes := map[uint8]string{internetQMAPMuxID: old.interfaceName, secondaryMux: "old-secondary"}
				c.qmap.parent = func(*mmodem.Modem) (string, error) { return "parent", nil }
				c.qmap.muxName = func(_ *mmodem.Modem, id uint8) (string, error) { return muxes[id], nil }
				c.qmap.restoreParent = func(context.Context, *mmodem.Modem, modemlink.QMAPParentState) error {
					return errors.New("restored the parent used by the new connection")
				}
				c.host.routes.linkID = func(name string) (linkIdentity, error) { return linkIdentity{Boot: "boot", Path: name}, nil }
				ns, err := os.Readlink("/proc/self/ns/net")
				if err != nil {
					t.Fatal(err)
				}
				owner := muxReservation{Parent: linkIdentity{Boot: "boot", Path: "parent"}, Namespace: ns, Muxes: make(map[uint8]linkIdentity)}
				if tt.replacedParent {
					owner.Parent.Path = "previous-parent"
				}
				for mux, name := range muxes {
					owner.Muxes[mux] = linkIdentity{Boot: "boot", Path: name}
				}
				if err := c.state.Put(ctx, "system", dualKey(device), owner); err != nil {
					t.Fatal(err)
				}
			}
			c.sessions.modems[device.EquipmentIdentifier] = state
			if err := c.ReconcileSIMChange(ctx, device); err != nil {
				t.Fatal(err)
			}
			if (state.bearer != nil) != tt.oldQMAP || (state.qmap == nil) != tt.oldQMAP {
				t.Fatal("only the current data path should remain")
			}
			if !slices.Equal(removed, tt.wantRemoved) {
				t.Fatalf("removed muxes = %v, want %v", removed, tt.wantRemoved)
			}
			if binding, ok := proxy.bindingForUser(device.EquipmentIdentifier); !ok || binding.InterfaceName != next.interfaceName {
				t.Errorf("current proxy binding lost: %+v, present = %t", binding, ok)
			}
			if _, ok, err := c.host.persistence.loadProxyStateForModem(ctx, device.EquipmentIdentifier, next.interfaceName); err != nil || !ok {
				t.Errorf("persisted current binding present = %t, error = %v", ok, err)
			}
		})
	}
}

func TestSIMChangeKeepsRouteAdoptedBySecondaryQMAP(t *testing.T) {
	ctx := t.Context()
	device := &mmodem.Modem{EquipmentIdentifier: "device", SIM: &mmodem.SIM{Identifier: "sim"}}
	route := netlink.DefaultRoute{Interface: "secondary", Family: netlink.FamilyIPv4}
	old := trackedConnection{modemGeneration: device.Generation(), activation: device.SIMIdentity(),
		interfaceName: route.Interface, routes: []netlink.DefaultRoute{route}}
	reactivateInternetTestSIM(t, device)
	primary := trackedConnection{modemGeneration: device.Generation(), activation: device.SIMIdentity(), interfaceName: "primary"}
	secondary := trackedConnection{modemGeneration: device.Generation(), activation: device.SIMIdentity(),
		interfaceName: route.Interface, routes: []netlink.DefaultRoute{route}}
	c, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatal(err)
	}
	c.host.routes.deleteDefaultRoute = func(removed netlink.DefaultRoute) error {
		t.Errorf("deleted route on the current secondary connection: %+v", removed)
		return nil
	}
	state := &modemState{bearer: &old, qmap: &qmapConnection{
		modem: device, generation: device.Generation(), primary: qmapPDN{tracked: primary},
		dual: &dualConnection{secondary: qmapPDN{tracked: secondary}},
	}}
	c.sessions.modems[device.EquipmentIdentifier] = state
	if err := c.ReconcileSIMChange(ctx, device); err != nil {
		t.Fatal(err)
	}
	if state.bearer != nil || state.qmap == nil {
		t.Fatal("expected only the current QMAP connection to remain")
	}
}

func TestInvalidateModemGenerationIgnoresStaleOwner(t *testing.T) {
	previous := &mmodem.Modem{EquipmentIdentifier: "modem-1"}
	removedMuxes := false
	connector, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatalf("NewConnector() error = %v", err)
	}
	connector.qmap.removeMuxes = func(*mmodem.Modem, ...uint8) error {
		removedMuxes = true
		return nil
	}
	lease := &invalidationLeaseProbe{}
	tracked := trackedConnection{modemGeneration: 8, prefs: Preferences{APN: "new"}}
	qmap := &qmapConnection{generation: 8, modem: &mmodem.Modem{EquipmentIdentifier: "modem-1"}}
	state := qualcomm410State{generation: 8, selected: true, lease: lease}
	connector.sessions.modems["modem-1"] = &modemState{bearer: &tracked, qmap: qmap, qualcomm410: state}

	if err := connector.InvalidateModem(t.Context(), previous); err != nil {
		t.Fatalf("InvalidateModem() error = %v", err)
	}
	if err := connector.InvalidateModem(t.Context(), previous); err != nil {
		t.Fatalf("second InvalidateModem() error = %v", err)
	}
	if got, ok := connector.sessions.connection("modem-1"); !ok || got.modemGeneration != 8 || got.prefs.APN != "new" {
		t.Fatalf("tracked connection = %+v, want generation 8", got)
	}
	if connector.sessions.modems["modem-1"].qmap != qmap {
		t.Fatal("stale generation removed the replacement QMAP connection")
	}
	gotState := connector.sessions.qualcomm410StateFor("modem-1")
	if gotState.generation != 8 || gotState.lease != lease || !gotState.selected {
		t.Fatalf("Qualcomm 410 state = %+v, want replacement owner", gotState)
	}
	if lease.closeCalls != 0 || removedMuxes {
		t.Fatalf("stale invalidation released replacement resources: lease closes=%d mux removal=%v", lease.closeCalls, removedMuxes)
	}
}

func TestInvalidateModemGenerationReleasesMatchingResources(t *testing.T) {
	t.Run("generation retired", func(t *testing.T) { testInvalidateActiveConnections(t, false) })
	t.Run("SIM reactivated", func(t *testing.T) { testInvalidateActiveConnections(t, true) })
}

func testInvalidateActiveConnections(t *testing.T, simChanged bool) {
	device := &mmodem.Modem{EquipmentIdentifier: "modem-1", SIM: &mmodem.SIM{Identifier: "original"}}
	var removed []uint8
	connector, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatalf("NewConnector() error = %v", err)
	}
	connector.qmap.removeMuxes = func(_ *mmodem.Modem, muxIDs ...uint8) error {
		removed = append(removed, muxIDs...)
		return nil
	}
	prefs := Preferences{APN: "internet", AlwaysOn: true}
	airplane := true
	lease := &invalidationLeaseProbe{}
	tracked := trackedConnection{activation: device.SIMIdentity(), modemGeneration: device.Generation(), prefs: prefs}
	connector.sessions.modems["modem-1"] = &modemState{
		bearer:        &tracked,
		qmap:          &qmapConnection{generation: device.Generation(), modem: device, primary: qmapPDN{tracked: tracked}},
		preferences:   profilePreferences{profileID: "original", prefs: prefs},
		airplaneMode:  &airplane,
		pendingNormal: &profilePreferences{profileID: "original", prefs: prefs},
		qualcomm410:   qualcomm410State{generation: device.Generation(), selected: true, lease: lease},
	}

	invalidate := connector.InvalidateModem
	if simChanged {
		reactivateInternetTestSIM(t, device)
		invalidate = connector.ReconcileSIMChange
	}
	if err := invalidate(t.Context(), device); err != nil {
		t.Fatalf("invalidate connection: %v", err)
	}
	if err := invalidate(t.Context(), device); err != nil {
		t.Fatalf("repeat invalidation: %v", err)
	}
	if _, ok := connector.sessions.connection("modem-1"); ok {
		t.Fatal("matching tracked connection was not removed")
	}
	if connector.sessions.modems["modem-1"].qmap != nil {
		t.Fatal("matching QMAP connection was not removed")
	}
	runtime := connector.sessions.modems["modem-1"]
	if runtime.airplaneMode == nil || !*runtime.airplaneMode || runtime.pendingNormal == nil || runtime.pendingNormal.profileID != "original" {
		t.Fatal("invalidation discarded airplane mode or pending migration")
	}
	if got := connector.sessions.cachedPreferences("modem-1", "other"); got.APN != "" {
		t.Fatalf("replacement SIM inherited APN %q", got.APN)
	}
	if got := connector.sessions.cachedPreferences("modem-1", "original"); !reflect.DeepEqual(got, prefs) {
		t.Fatalf("preferences = %+v, want %+v", got, prefs)
	}
	if lease.closeCalls != 1 {
		t.Fatalf("Qualcomm 410 lease close calls after repeated invalidation = %d, want 1", lease.closeCalls)
	}
	state := connector.sessions.qualcomm410StateFor("modem-1")
	if !state.selected || state.lease != nil || !state.reloadPending || !state.reconnectPending || state.reconnectProfileID != "original" || !reflect.DeepEqual(state.reconnectPreferences, prefs) {
		t.Fatalf("Qualcomm 410 replacement state = %+v", state)
	}
	if !slices.Equal(removed, []uint8{internetQMAPMuxID}) {
		t.Fatalf("removed muxes = %v, want Internet muxes", removed)
	}
}

func TestInvalidateModemGenerationJoinsReleaseErrors(t *testing.T) {
	device := &mmodem.Modem{EquipmentIdentifier: "modem-1"}
	errLink := errors.New("lease close")
	errMux := errors.New("mux removal")
	connector, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatalf("NewConnector() error = %v", err)
	}
	connector.qmap.removeMuxes = func(*mmodem.Modem, ...uint8) error { return errMux }
	connector.sessions.modems["modem-1"] = &modemState{qmap: &qmapConnection{
		generation: device.Generation(),
		modem:      device,
	}}
	connector.sessions.modems["modem-1"].qualcomm410 = qualcomm410State{
		generation: device.Generation(),
		selected:   true,
		lease:      &invalidationLeaseProbe{closeErr: errLink},
	}

	err = connector.InvalidateModem(t.Context(), device)
	if !errors.Is(err, errLink) || !errors.Is(err, errMux) {
		t.Fatalf("InvalidateModem() error = %v, want lease and mux errors", err)
	}
}
