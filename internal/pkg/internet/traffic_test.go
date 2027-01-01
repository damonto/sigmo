package internet

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/netlink"
)

func TestConnectionTrafficCountsBytesAfterBaseline(t *testing.T) {
	meter := connectionTraffic{
		started: time.Now(),
		last:    netlink.LinkBytes{Index: 1, RXBytes: 1000, TXBytes: 300},
	}
	for _, tc := range []struct {
		name    string
		current netlink.LinkBytes
		rx, tx  uint64
	}{
		{name: "first sample", current: netlink.LinkBytes{Index: 1, RXBytes: 1300, TXBytes: 375}, rx: 300, tx: 75},
		{name: "receive counter reset", current: netlink.LinkBytes{Index: 1, RXBytes: 120, TXBytes: 450}, rx: 420, tx: 150},
		{name: "count after reset", current: netlink.LinkBytes{Index: 1, RXBytes: 160, TXBytes: 480}, rx: 460, tx: 180},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !meter.record(tc.current) || meter.rx != tc.rx || meter.tx != tc.tx {
				t.Fatalf("record() totals = %d/%d, want %d/%d", meter.rx, meter.tx, tc.rx, tc.tx)
			}
		})
	}
	if meter.record(netlink.LinkBytes{Index: 2, RXBytes: 4000}) {
		t.Fatal("accepted counters for a replacement interface")
	}
}

func TestSampleTrafficDistinguishesMissingLinkFromUnavailableCounters(t *testing.T) {
	for _, tc := range []struct {
		name      string
		link      netlink.LinkBytes
		readErr   error
		connected bool
	}{
		{name: "missing link", readErr: netlink.ErrInterfaceNotFound},
		{name: "reused interface name", link: netlink.LinkBytes{Index: 2}},
		{name: "unavailable counters", readErr: errors.New("read failed"), connected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			connector := Connector{diagnostics: diagnosticMonitor{readLinkBytes: func(string) (netlink.LinkBytes, error) {
				return tc.link, tc.readErr
			}}}
			tracked := trackedConnection{
				interfaceName: "wwan0",
				traffic:       &connectionTraffic{id: "session-1", last: netlink.LinkBytes{Index: 1}},
			}
			status := connector.diagnostics.readTraffic(tracked).status()
			if status.Connected != tc.connected || status.Sample != nil {
				t.Fatalf("sampleTraffic() = %+v, want connected=%t and no sample", status, tc.connected)
			}
			var wantSessionID string
			if tc.connected {
				wantSessionID = "session-1"
			}
			if status.SessionID != wantSessionID {
				t.Errorf("session ID = %q, want %q", status.SessionID, wantSessionID)
			}
		})
	}
}

func TestDualDialTrafficDuringCounterLoss(t *testing.T) {
	modem := &mmodem.Modem{EquipmentIdentifier: "modem-1"}
	counts := map[string]netlink.LinkBytes{"primary": {Index: 1}, "secondary": {Index: 2}}
	var readErr error
	c := &Connector{diagnostics: diagnosticMonitor{readLinkBytes: func(name string) (netlink.LinkBytes, error) {
		if name == "secondary" && readErr != nil {
			return netlink.LinkBytes{}, readErr
		}
		return counts[name], nil
	}}}
	pdn := func(name, addr string) qmapPDN {
		monitor := &pdnMonitor{}
		monitor.ipv4.Store(pdnOnline)
		return qmapPDN{monitor: monitor, tracked: trackedConnection{
			activation: modem.SIMIdentity(), interfaceName: name, traffic: c.diagnostics.startConnectionTraffic(name),
			addresses: []netip.Prefix{netip.MustParsePrefix(addr)},
		}}
	}
	q := &qmapConnection{modem: modem, primary: pdn("primary", "10.0.0.1/32"), dual: &dualConnection{
		secondary: pdn("secondary", "10.0.0.2/32"), ipv4: ecmpPolicy{status: DialActive},
	}}
	q.primary.tracked.traffic.started = time.Now().Add(-time.Minute)
	c.sessions.modemStateLocked(modem.EquipmentIdentifier).qmap = q
	counts["primary"] = netlink.LinkBytes{Index: 1, RXBytes: 100, TXBytes: 20}
	counts["secondary"] = netlink.LinkBytes{Index: 2, RXBytes: 200, TXBytes: 40}
	sessionID := q.primary.tracked.sessionID()

	check := func(rx, tx uint64, fresh, secondaryOnline bool) {
		t.Helper()
		current, err := c.Current(t.Context(), modem)
		if err != nil || current.SessionID != sessionID || current.RXBytes != rx || current.TXBytes != tx || current.DurationSeconds < 60 {
			t.Fatalf("connection = %+v, %v; want session totals %d/%d and at least one minute", current, err, rx, tx)
		}
		traffic, err := c.Traffic(t.Context(), modem)
		if err != nil || !traffic.Connected || traffic.SessionID != sessionID || (traffic.Sample != nil) != fresh {
			t.Fatalf("traffic = %+v, %v; want fresh=%t in the original session", traffic, err, fresh)
		}
		if s := traffic.Sample; s != nil && (s.RXBytes != rx || s.TXBytes != tx) {
			t.Fatalf("fresh sample = %+v, want %d/%d", s, rx, tx)
		}
		for _, dual := range []*DualDialStatus{current.DualDial, traffic.DualDial} {
			if dual == nil || dual.Secondary.Connected != secondaryOnline || (len(dual.Secondary.IPv4Addresses) > 0) != secondaryOnline ||
				(dual.IPv4 == DialActive) != secondaryOnline {
				t.Fatalf("dual dial = %+v, want secondary online=%t", dual, secondaryOnline)
			}
		}
	}
	check(300, 60, true, true)
	readErr = errors.New("temporarily unavailable")
	counts["primary"] = netlink.LinkBytes{Index: 1, RXBytes: 150, TXBytes: 25}
	check(350, 65, false, true)
	readErr = nil
	counts["secondary"] = netlink.LinkBytes{Index: 2, RXBytes: 230, TXBytes: 50}
	check(380, 75, true, true)
	// The host may lose or replace the mux before the modem reports it offline.
	readErr = netlink.ErrInterfaceNotFound
	check(380, 75, true, false)
	readErr = nil
	counts["secondary"] = netlink.LinkBytes{Index: 3, RXBytes: 10_000, TXBytes: 5_000}
	check(380, 75, true, false)
}
