package internet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/sigmo/internal/pkg/storage"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

func TestDualDialMuxLifecycle(t *testing.T) {
	for _, failure := range []string{"none", "primary", "secondary", "primary network", "secondary network", "replaced mux", "secondary retry"} {
		t.Run(failure, func(t *testing.T) {
			ctx := t.Context()
			c, err := NewConnector(ConnectorConfig{State: testStore(t)})
			if err != nil {
				t.Fatal(err)
			}
			m := &mmodem.Modem{EquipmentIdentifier: "test", SIM: &mmodem.SIM{Identifier: "sim1", OperatorIdentifier: "45403"}}
			muxes := map[uint8]string{modemlink.IMSQMAPMuxID: "ims"}
			var removed []uint8
			var restored bool
			c.host.routes.linkID = func(name string) (linkIdentity, error) {
				return linkIdentity{Boot: "boot", Path: name, Index: 1}, nil
			}
			c.host.routes.defaultRoutes = func() ([]netlink.DefaultRoute, error) { return nil, nil }
			c.diagnostics.readLinkBytes = func(string) (netlink.LinkBytes, error) { return netlink.LinkBytes{Index: 1}, nil }
			c.qmap.parent = func(*mmodem.Modem) (string, error) { return "wwan0", nil }
			c.qmap.muxName = func(_ *mmodem.Modem, mux uint8) (string, error) { return muxes[mux], nil }
			before := modemlink.QMAPParentState{WasDown: true}
			c.qmap.readParent = func(context.Context, *mmodem.Modem, string) (modemlink.QMAPParentState, error) { return before, nil }
			c.qmap.restoreParent = func(_ context.Context, _ *mmodem.Modem, state modemlink.QMAPParentState) error {
				if state != before || restored || muxes[internetQMAPMuxID] != "" {
					t.Fatalf("bad parent restoration: %+v, muxes %v", state, muxes)
				}
				restored = true
				return nil
			}
			c.qmap.removeMuxes = func(_ *mmodem.Modem, ids ...uint8) error {
				for _, id := range ids {
					removed = append(removed, id)
					delete(muxes, id)
				}
				return nil
			}
			denied := errors.New("rejected")
			prefs := Preferences{DualDialEnabled: true, APN: "web", SecondaryAPN: "secondary.example", IPType: "ipv4"}
			if failure == "none" || failure == "secondary" {
				prefs.SecondaryAPN = prefs.APN
			}
			secondaryAttempts := 0
			c.qmap.openSessions = func(_ context.Context, _ *mmodem.Modem, configs []modemlink.QMAPConfig) ([]modemlink.QMAPSessionResult, error) {
				cfg := configs[0]
				mux := cfg.MuxID
				wantAPN := prefs.APN
				if mux == secondaryMux {
					wantAPN = prefs.SecondaryAPN
				}
				if cfg.APN != wantAPN {
					t.Fatalf("mux %d requested APN %q, want %q", mux, cfg.APN, wantAPN)
				}
				if muxes[mux] != "" || cfg.OnMuxCreated == nil {
					t.Fatal("expected an exclusive mux")
				}
				name := fmt.Sprintf("pdn%d", mux)
				muxes[mux] = name
				if err := cfg.OnMuxCreated(name); err != nil {
					return nil, err
				}
				if failure == "secondary retry" {
					switch mux {
					case internetQMAPMuxID:
						if cfg.Username != "primary" || cfg.Password != "first" || cfg.Authentication != wds.MaskAuthPrefPAP || cfg.IPPreference != wds.IPFamilyPrefIPv4 {
							t.Fatal("incorrect primary profile")
						}
					case secondaryMux:
						if cfg.Username != "secondary" || cfg.Password != "second" || cfg.Authentication != wds.MaskAuthPrefChap || cfg.IPPreference != wds.IPFamilyPrefIPv6 {
							t.Fatal("incorrect secondary profile")
						}
					}
				}
				if mux == secondaryMux {
					secondaryAttempts++
					if failure == "secondary" || failure == "secondary retry" && secondaryAttempts == 1 {
						return nil, denied
					}
				}
				if failure == "primary" && mux == internetQMAPMuxID {
					return nil, denied
				}
				info := qcom.PDNInfo{LocalIPv4: net.IPv4(10, 0, mux, 2), IPv4SubnetMask: net.IPv4(255, 255, 255, 252), IPv4Gateway: net.IPv4(10, 0, mux, 1)}
				if cfg.IPPreference == wds.IPFamilyPrefIPv6 {
					info = qcom.PDNInfo{LocalIPv6: net.ParseIP("2001:db8::2"), IPv6PrefixLength: 64, IPv6Gateway: net.ParseIP("2001:db8::1")}
				}
				return []modemlink.QMAPSessionResult{{Session: &modemlink.QMAPSession{InterfaceName: name, Info: info}}}, nil
			}
			c.qmap.configureNetwork = func(_ context.Context, _ connectionStateStore, _ string, _ Preferences, link qmapLinkConfig, _ defaultRouteOps) (trackedConnection, error) {
				if failure == "primary network" && !link.secondary || failure == "secondary network" && link.secondary {
					return trackedConnection{}, denied
				}
				return trackedConnection{interfaceName: link.interfaceName}, nil
			}
			if failure == "secondary retry" {
				prefs.AlwaysOn = true
				prefs.APNUsername, prefs.APNPassword, prefs.APNAuth = "primary", "first", "pap"
				prefs.SecondaryProfile = &SecondaryAPNProfile{IPType: "ipv6", APNAuth: "chap", APNUsername: "secondary", APNPassword: "second"}
			}
			conn, err := c.connectQMAPSessionLocked(ctx, m, m.SIMIdentity(), prefs, connectPersistent)
			wantRemoved := []uint8{secondaryMux, internetQMAPMuxID}
			switch failure {
			case "primary", "primary network":
				if !errors.Is(err, denied) || conn != nil {
					t.Fatalf("primary failure: %+v %v", conn, err)
				}
				if failure == "primary" {
					wantRemoved = []uint8{internetQMAPMuxID}
				}
			default:
				if err != nil || conn.DualDial == nil || conn.InterfaceName != "pdn1" || conn.DualDial.Secondary.APN != prefs.SecondaryAPN {
					t.Fatalf("primary connection: %+v %v", conn, err)
				}
				if err := c.Recover(ctx, []*mmodem.Modem{m}); err != nil || muxes[internetQMAPMuxID] != "pdn1" || restored {
					t.Fatalf("recovery disturbed live connection: %v %v", muxes, err)
				}
				if failure == "replaced mux" {
					muxes[secondaryMux] = "unrelated"
					wantRemoved = []uint8{internetQMAPMuxID}
				}
				if failure == "secondary retry" {
					q := c.sessions.qmapConnection(m)
					// The fake primary has no WDS backend. Publish its stable
					// status before exercising the real Always On retry path.
					d := q.dual
					q.primary.monitor.stop()
					q.primary.monitor.ipv4.Store(pdnOnline)
					if err := c.restoreAlwaysOn(ctx, m); err != nil || secondaryAttempts != 1 || muxes[secondaryMux] != "" {
						t.Fatal("retried before backoff expired", err)
					}
					d.retry = time.Time{}
					if err := c.restoreAlwaysOn(ctx, m); err != nil {
						t.Fatal(err)
					}
					if secondaryAttempts != 2 || d.secondary.tracked.interfaceName != "pdn3" || c.sessions.qmapConnection(m).primary.tracked.sessionID() != conn.SessionID {
						t.Fatalf("expected secondary-only redial, got %d attempts and muxes %v", secondaryAttempts, muxes)
					}
					wantRemoved = []uint8{secondaryMux, secondaryMux, internetQMAPMuxID}
				}
				q := c.sessions.qmapConnection(m)
				primary, secondary := q.primary.monitor, q.dual.secondary.monitor
				if failure == "none" {
					if primary == nil || secondary == nil {
						t.Fatal("missing PDN monitor")
					}
					updated, err := c.UpdatePreferences(ctx, m, ConnectionPreferences{AlwaysOn: true})
					if err != nil || !updated.AlwaysOn || updated.SessionID != conn.SessionID || updated.DualDial == nil {
						t.Fatalf("updating preferences disturbed the connection: %+v, %v", updated, err)
					}
					current := c.sessions.qmapConnection(m)
					if q.primary.tracked.prefs.AlwaysOn || !current.primary.tracked.prefs.AlwaysOn {
						t.Fatal("preference update did not publish an independent snapshot")
					}
					if current.primary.monitor != primary || current.dual.secondary.monitor != secondary {
						t.Fatal("preference update replaced live PDN monitors")
					}
				}
				if err := c.Disconnect(ctx, m); err != nil {
					t.Fatal(err)
				}
				if !primary.lost() || !secondary.lost() {
					t.Fatal("disconnect left a PDN monitor running")
				}
			}
			if !restored || !slices.Equal(removed, wantRemoved) || muxes[modemlink.IMSQMAPMuxID] != "ims" || c.sessions.qmapConnection(m) != nil {
				t.Fatalf("after release: restored=%v removed=%v muxes=%v", restored, removed, muxes)
			}
			if err := c.state.Get(ctx, "system", dualKey(m), &muxReservation{}); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("stale mux reservation: %v", err)
			}
		})
	}
}
