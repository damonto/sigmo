package internet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/sigmo/internal/pkg/storage"
	"golang.org/x/sys/unix"
)

// TestLocalECMP runs only in a fresh network namespace with its own sysfs.
// Invoke the compiled test binary with unshare -Urnm and mount sysfs first.
func TestLocalECMP(t *testing.T) {
	if os.Getenv("SIGMO_TEST_ISOLATED_ECMP") != "1" {
		t.Skip("requires isolated network namespace")
	}
	links, err := net.Interfaces()
	if err != nil || len(links) != 1 || links[0].Name != "lo" {
		t.Fatal("expected empty network namespace")
	}
	ip := func(args ...string) string {
		out, err := exec.Command("ip", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("ip %v: %s %v", args, out, err)
		}
		return string(out)
	}
	ip("link", "set", "lo", "up")
	for _, dev := range []string{"pdn1", "pdn2"} {
		ip("link", "add", dev, "type", "dummy")
		ip("link", "set", dev, "up")
	}
	c := &Connector{state: testStore(t)}
	for _, tc := range []struct {
		family                             int
		flag, network, addr, gateway, dest string
	}{
		{netlink.FamilyIPv4, "-4", "tcp4", "10.0.%d.2", "10.0.%d.1", "198.51.100.1"},
		{netlink.FamilyIPv6, "-6", "tcp6", "2001:db8:%d::2", "2001:db8:%d::1", "2001:db8:de::1"},
	} {
		t.Run(tc.network, func(t *testing.T) {
			ctx := t.Context()
			var routes [2]netlink.DefaultRoute
			for i := range routes {
				dev := fmt.Sprintf("pdn%d", i+1)
				src := netip.MustParseAddr(fmt.Sprintf(tc.addr, i+1))
				gw := netip.MustParseAddr(fmt.Sprintf(tc.gateway, i+1))
				ip(tc.flag, "addr", "add", fmt.Sprintf("%s/%d", src, src.BitLen()), "dev", dev, "nodad")
				routes[i] = netlink.DefaultRoute{Family: tc.family, Interface: dev, Source: src, Gateway: gw}
			}
			ip(tc.flag, "route", "add", "default", "via", routes[0].Gateway.String(), "dev", "pdn1", "onlink", "metric", "1000")
			ip(tc.flag, "route", "add", tc.dest, "dev", "pdn1")
			var policy ecmpPolicy
			setHash := func(v string) {
				if err := os.WriteFile(hashFile(tc.family), []byte(v), 0); err != nil {
					t.Fatal(err)
				}
			}
			setHash("0")
			checkFailedECMPInstall(t, c, routes)
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialActive {
				t.Fatal(got)
			}
			if got, _ := hashPolicy(tc.family); got != "1" {
				t.Fatal(got)
			}
			if out := ip(tc.flag, "route", "get", tc.dest); !strings.Contains(out, "dev pdn1") || strings.Contains(out, "table 22000") {
				t.Fatal(out)
			}
			ip(tc.flag, "route", "del", tc.dest, "dev", "pdn1")
			for _, r := range routes {
				if out := ip(tc.flag, "route", "get", tc.dest, "from", r.Source.String()); !strings.Contains(out, "dev "+r.Interface) {
					t.Fatal(out)
				}
			}
			assertLocalECMPSources(t, routes, tc.dest)
			checkECMPRecovery(t, c, policy.lease)
			policy = ecmpPolicy{}
			checkInterruptedRelease(t, c, routes, setHash)

			setHash("0")
			ip(tc.flag, "rule", "add", "priority", "32765", "lookup", "22000")
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialRouteConflict {
				t.Fatal(got)
			}
			if got, _ := hashPolicy(tc.family); got != "0" {
				t.Fatal(got)
			}
			ip(tc.flag, "rule", "del", "priority", "32765", "lookup", "22000")
			ip(tc.flag, "route", "add", "default", "dev", "pdn1", "table", "23001")
			ip(tc.flag, "rule", "add", "priority", "100", "lookup", "23001")
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialRouteConflict {
				t.Fatal("ignored higher-priority default policy", got)
			}
			ip(tc.flag, "rule", "del", "priority", "100", "lookup", "23001")
			// A marked policy has no effect on ordinary local connections.
			ip(tc.flag, "rule", "add", "priority", "100", "fwmark", "1", "lookup", "23001")
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialActive {
				t.Fatal("unrelated marked policy prevented local ECMP", got)
			}
			// Replace our catch-all with a restricted rule using the same
			// priority, table, device and protocol. Cleanup must leave it alone.
			ip(tc.flag, "rule", "del", "priority", "32765", "lookup", "22000")
			ip(tc.flag, "rule", "add", "priority", "32765", "iif", "lo", "fwmark", "2", "protocol", "201", "lookup", "22000")
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialRouteConflict {
				t.Fatal("accepted a replaced rule", got)
			}
			if policy.ownsRoutes() || policy.status != DialRouteConflict {
				t.Fatal("invalidated policy still owns routes")
			}
			if got, err := hashPolicy(tc.family); err != nil || got != "0" {
				t.Fatal("rule conflict left the temporary hash setting in place", got, err)
			}
			if out := ip(tc.flag, "rule", "show"); !strings.Contains(out, "fwmark 0x2") {
				t.Fatal("removed the administrator's rule", out)
			}
			ip(tc.flag, "rule", "del", "priority", "32765", "lookup", "22000")
			ip(tc.flag, "rule", "del", "priority", "100", "lookup", "23001")
			ip(tc.flag, "route", "del", "default", "dev", "pdn1", "table", "23001")
			setHash("1")
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialActive {
				t.Fatal(got)
			}
			setHash("2")
			if err := policy.release(ctx, c); err != nil {
				t.Fatal(err)
			}
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialHashConflict {
				t.Fatal(got)
			}
			setHash("0")
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialActive {
				t.Fatal(got)
			}
			setHash("0")
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialHashConflict {
				t.Fatal("overrode the administrator's hash setting", got)
			}
			if policy.ownsRoutes() || policy.status != DialHashConflict {
				t.Fatal("policy remained active after an external hash change")
			}
			if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialHashConflict {
				t.Fatal("re-enabled hashing after external change", got)
			}
			if tc.family == netlink.FamilyIPv6 {
				var next ecmpPolicy
				if got := next.ensure(ctx, c, routes[0], routes[1]); got != DialActive {
					t.Fatal(got)
				}
				ip("link", "del", "pdn2")
				if err := c.recoverECMP(ctx); err != nil {
					t.Fatal(err)
				}
				entries, err := netlink.RouteEntries()
				if err != nil || slices.ContainsFunc(entries, func(r netlink.RouteEntry) bool { return r.Protocol == ecmpProtocol }) {
					t.Fatal("route left after interface removal", entries, err)
				}
			}
		})
	}
}

func checkFailedECMPInstall(t *testing.T, c *Connector, routes [2]netlink.DefaultRoute) {
	t.Helper()
	// A malformed gateway fails group creation after both source routes
	// and the namespace hash change. No caller-side cleanup is allowed.
	bad := routes[1]
	bad.Gateway = netip.Addr{}
	var policy ecmpPolicy
	if got := policy.ensure(t.Context(), c, routes[0], bad); got != DialRouteConflict {
		t.Fatalf("failed install returned %v", got)
	}
	if policy.ownsRoutes() || policy.status != DialRouteConflict {
		t.Fatal("failed installation retained a live lease")
	}
	assertECMPClean(t, c, bad.Family)
}

func assertLocalECMPSources(t *testing.T, routes [2]netlink.DefaultRoute, dest string) {
	t.Helper()
	dst := netip.MustParseAddr(dest)
	var remote unix.Sockaddr
	if dst.Is4() {
		remote = &unix.SockaddrInet4{Port: 443, Addr: dst.As4()}
	} else {
		remote = &unix.SockaddrInet6{Port: 443, Addr: dst.As16()}
	}

	// Nonblocking connect to one destination exercises the kernel's source
	// selection before TCP assigns an ephemeral port. The links discard packets.
	seen := map[string]int{}
	for range 32 {
		fd, err := unix.Socket(routes[0].Family, unix.SOCK_STREAM|unix.SOCK_NONBLOCK, 0)
		if err != nil {
			t.Fatal(err)
		}
		err = unix.Connect(fd, remote)
		if !errors.Is(err, unix.EINPROGRESS) {
			unix.Close(fd)
			t.Fatal(err)
		}
		local, err := unix.Getsockname(fd)
		unix.Close(fd)
		if err != nil {
			t.Fatal(err)
		}
		switch s := local.(type) {
		case *unix.SockaddrInet4:
			seen[netip.AddrFrom4(s.Addr).String()]++
		case *unix.SockaddrInet6:
			seen[netip.AddrFrom16(s.Addr).String()]++
		}
	}
	t.Log("selected sources", seen)
	if seen[routes[0].Source.String()] == 0 || seen[routes[1].Source.String()] == 0 {
		t.Error("no source distribution")
	}
}

func checkECMPRecovery(t *testing.T, c *Connector, lease *ecmpLease) {
	t.Helper()
	ctx := t.Context()
	d := &dualConnection{}

	d.policy(lease.Group.Family).lease = lease
	c.sessions.modems = map[string]*modemState{"active": {qmap: &qmapConnection{dual: d}}}
	if err := c.recoverECMP(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lease.check(true); err != nil {
		t.Fatal("recovery removed an active policy", err)
	}
	c.sessions.modems = nil
	if err := c.recoverECMP(ctx); err != nil {
		t.Fatal(err)
	}
	assertECMPClean(t, c, lease.Group.Family)
}

func assertECMPClean(t *testing.T, c *Connector, family int) {
	t.Helper()
	if got, err := hashPolicy(family); err != nil || got != "0" {
		t.Fatal("hash not restored", got, err)
	}
	if err := c.state.Get(t.Context(), "system", ecmpKey(family), &ecmpLease{}); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("unexpected persistent lease", err)
	}
	rules, err := netlink.PolicyRules()
	if err != nil || slices.ContainsFunc(rules, func(r netlink.PolicyRule) bool { return r.Protocol == ecmpProtocol }) {
		t.Fatal(rules, err)
	}
	entries, err := netlink.RouteEntries()
	if err != nil || slices.ContainsFunc(entries, func(r netlink.RouteEntry) bool { return r.Protocol == ecmpProtocol }) {
		t.Fatal(entries, err)
	}
}

func checkInterruptedRelease(t *testing.T, c *Connector, routes [2]netlink.DefaultRoute, setHash func(string)) {
	t.Helper()
	ctx := t.Context()
	family := routes[0].Family
	var policy ecmpPolicy
	// Simulate one table being unreadable at disconnect. The other
	// resources, including the hash setting, must still be released.
	if got := policy.ensure(ctx, c, routes[0], routes[1]); got != DialActive {
		t.Fatal(got)
	}
	table := policy.lease.Paths[0].Table
	policy.lease.Paths[0].Table = unix.RT_TABLE_UNSPEC
	expired, cancel := context.WithCancel(ctx)
	cancel()
	if err := policy.release(expired, c); err == nil {
		t.Fatal("expected incomplete cleanup")
	}
	if !policy.ownsRoutes() || policy.status != DialRouteConflict {
		t.Fatal("incomplete cleanup did not retain its undo record")
	}
	if got, err := hashPolicy(family); err != nil || got != "0" {
		t.Fatal("cleanup skipped hash restoration", got, err)
	}
	var pending ecmpLease
	if err := c.state.Get(ctx, "system", ecmpKey(family), &pending); err != nil || pending.RestoreHash {
		t.Fatal("cleanup retained ownership of the restored hash", err)
	}
	pending.Paths[0].Table = table
	if err := c.state.Put(ctx, "system", ecmpKey(family), pending); err != nil {
		t.Fatal(err)
	}
	setHash("1")
	if err := c.recoverECMP(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := hashPolicy(family); err != nil || got != "1" {
		t.Fatal("orphan cleanup changed an administrator setting", got, err)
	}
}
