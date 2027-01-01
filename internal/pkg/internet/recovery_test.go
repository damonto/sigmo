package internet

import (
	"context"
	"errors"
	"testing"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func TestConnectedSnapshotUsesPublishedActivation(t *testing.T) {
	m := &mmodem.Modem{EquipmentIdentifier: "modem", SIM: &mmodem.SIM{Identifier: "same-card"}}
	other := &mmodem.Modem{EquipmentIdentifier: m.EquipmentIdentifier, SIM: m.SIM}
	c := &Connector{}
	tracked := trackedConnection{activation: m.SIMIdentity(), modemGeneration: m.Generation()}
	c.sessions.storeBearerAndPreferences(m.EquipmentIdentifier, tracked)
	defer c.sessions.lockModem(m.EquipmentIdentifier)()
	defer c.host.lockRoutes()()
	if !c.ConnectedSnapshot(m) || c.ConnectedSnapshot(other) {
		t.Fatal("busy bearer must belong to its original modem only")
	}
	state := c.sessions.modems[m.EquipmentIdentifier]
	state.bearer.modemGeneration++
	if c.ConnectedSnapshot(m) {
		t.Fatal("other generation reported connected")
	}
	state.bearer = nil
	monitor := &pdnMonitor{}
	state.qmap = &qmapConnection{modem: m, generation: m.Generation(), primary: qmapPDN{tracked: tracked, monitor: monitor}}
	if c.ConnectedSnapshot(m) {
		t.Fatal("offline primary PDN reported connected")
	}
	monitor.ipv6.Store(pdnOnline)
	if !c.ConnectedSnapshot(m) {
		t.Fatal("online IPv6 primary PDN reported disconnected")
	}
	enabled := true
	state.airplaneMode = &enabled
	if c.ConnectedSnapshot(m) {
		t.Fatal("airplane mode reported connected")
	}
	enabled = false
	release, err := m.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m.InvalidateSIMActivation()
	release()
	if c.ConnectedSnapshot(m) {
		t.Fatal("previous activation reported connected after same-card reload")
	}
}

type missingBearerModem struct{ fakeInternetModem }

func (m missingBearerModem) bearer(context.Context, uint64) (*mmodem.Bearer, error) {
	return nil, mmodem.ErrNotFound
}

func TestCurrentLeavesManualSessionCleanupToRecovery(t *testing.T) {
	c, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	calls := 0
	m := missingBearerModem{fakeInternetModem{modemID: "modem", iccidValue: "card", connectCalls: &calls}}
	tracked := trackedConnection{activation: m.simIdentity(), modemGeneration: m.generation(), interfaceName: "test-wwan"}
	c.sessions.storeBearerAndPreferences(m.id(), tracked)
	if err := c.host.persistence.saveProxyStateForModem(ctx, m.id(), tracked.interfaceName); err != nil {
		t.Fatal(err)
	}
	checkState := func(want bool) {
		t.Helper()
		_, present, err := c.host.persistence.loadProxyStateForModem(ctx, m.id(), tracked.interfaceName)
		if err != nil || present != want {
			t.Fatalf("proxy state present = %v, want %v, error %v", present, want, err)
		}
		if _, ok := c.sessions.connection(m.id()); ok != want {
			t.Fatalf("session present = %v, want %v", ok, want)
		}
	}
	got, err := c.current(ctx, m)
	if err != nil || got.Status != StatusDisconnected {
		t.Fatalf("current = %+v, error %v", got, err)
	}
	checkState(true)
	defer c.sessions.lockModem(m.id())()
	if err := c.reconcileBearer(ctx, m, mmodem.SIMIdentity{ICCID: "old"}, Preferences{}, false); !errors.Is(err, mmodem.ErrSIMChanged) {
		t.Fatalf("stale recovery error = %v", err)
	}
	checkState(true)
	if err := c.reconcileBearer(ctx, m, m.simIdentity(), Preferences{}, false); err != nil {
		t.Fatal(err)
	}
	checkState(false)
	if calls != 0 {
		t.Fatalf("redialed manual connection %d times", calls)
	}
}

type probeModem struct {
	fakeInternetModem
	probe func()
}

func (m probeModem) bearers(ctx context.Context) ([]*mmodem.Bearer, error) {
	m.probe()
	return m.fakeInternetModem.bearers(ctx)
}

func TestBearerProbesLeaveHostRoutesAvailable(t *testing.T) {
	c, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatal(err)
	}
	probes := 0
	m := probeModem{fakeInternetModem{modemID: "modem"}, func() {
		probes++
		if !c.host.routeMu.TryLock() {
			t.Fatal("probing bearer under global route lock")
		}
		c.host.routeMu.Unlock()
	}}
	ctx := t.Context()
	if _, err := c.current(ctx, m); err != nil {
		t.Fatal(err)
	}
	defer c.sessions.lockModem(m.id())()
	if err := c.reconcileBearer(ctx, m, m.simIdentity(), Preferences{}, false); err != nil {
		t.Fatal(err)
	}
	if err := c.disconnect(ctx, m, false); err != nil {
		t.Fatal(err)
	}
	if err := c.cleanupConnectFailure(ctx, m); err != nil {
		t.Fatal(err)
	}
	if probes != 4 {
		t.Fatalf("got %d bearer probes, want 4", probes)
	}
}
