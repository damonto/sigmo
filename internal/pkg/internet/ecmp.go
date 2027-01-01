package internet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/sigmo/internal/pkg/storage"
	"golang.org/x/sys/unix"
)

// The existing main default stays in place for forwarded traffic and fallback.
// Keep these tables outside the range allocated to IMS. Only one preferred
// Internet path can own a family at a time.
const (
	ecmpTable    = 22000
	ecmpProtocol = 201
	ecmpPriority = 32762
)

// Each family keeps its policy and undo record together. A manual hash
// change disables further attempts for this family until the next dial.
type ecmpPolicy struct {
	lease       *ecmpLease
	status      DialPolicyStatus
	hashChanged bool
}

type ecmpLease struct {
	Namespace   string
	Links       [2]linkIdentity
	Paths       [2]netlink.DefaultRoute
	Group       netlink.MultipathRoute
	Rules       []netlink.PolicyRule
	RestoreHash bool
}

func ecmpKey(family int) string { return fmt.Sprintf("internet.ecmp.%d", family) }

func hashFile(family int) string {
	if family == netlink.FamilyIPv6 {
		return "/proc/sys/net/ipv6/fib_multipath_hash_policy"
	}
	return "/proc/sys/net/ipv4/fib_multipath_hash_policy"
}

func hashPolicy(family int) (string, error) {
	data, err := os.ReadFile(hashFile(family))
	return strings.TrimSpace(string(data)), err
}

func newECMPLease(a, b netlink.DefaultRoute) (*ecmpLease, error) {
	ns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return nil, err
	}
	l := &ecmpLease{Namespace: ns, Group: netlink.MultipathRoute{Family: a.Family, Table: ecmpTable, Protocol: ecmpProtocol, Metric: 100}}
	// Consult existing host and LAN routes before either source pinning or ECMP.
	rule := netlink.PolicyRule{Family: a.Family, Priority: ecmpPriority, Table: unix.RT_TABLE_MAIN, Protocol: ecmpProtocol, LocalOnly: true, SuppressDefault: true}
	l.Rules = append(l.Rules, rule)
	rule.SuppressDefault = false
	for i, r := range []netlink.DefaultRoute{a, b} {
		id, err := readLinkIdentity(r.Interface)
		if err != nil {
			return nil, err
		}
		l.Links[i] = id
		l.Group.NextHops = append(l.Group.NextHops, netlink.NextHop{Index: id.Index, Weight: 1, Gateway: r.Gateway})
		// QMAP is raw IP. Source-specific lookups need only the device, even
		// when the reported gateway lies outside the negotiated prefix.
		rule.Priority++
		rule.Table = ecmpTable + 1 + uint32(i)
		pin := rule
		pin.Source = r.Source
		l.Paths[i] = netlink.DefaultRoute{Family: r.Family, Table: rule.Table, Protocol: ecmpProtocol, Interface: r.Interface, Source: r.Source, Metric: 100}
		l.Rules = append(l.Rules, pin)
	}
	rule.Priority++
	rule.Table = ecmpTable
	l.Rules = append(l.Rules, rule)
	return l, nil
}

func (l *ecmpLease) check(active bool) error {
	f := l.Group.Family
	rules, err := netlink.PolicyRules()
	if err != nil {
		return err
	}
	var matches int
	earlier := make(map[uint32]bool)
	for _, r := range rules {
		if r.Family != f {
			continue
		}
		// An earlier policy lookup can select a different default even if
		// the cellular route wins in main. Leave device-bound IMS rules alone.
		if r.Priority < ecmpPriority && r.MayRouteLocalDefault() {
			earlier[r.Table] = true
		}
		if (r.Priority >= ecmpPriority && r.Priority < ecmpPriority+uint32(len(l.Rules))) || (r.Table >= ecmpTable && r.Table <= ecmpTable+2) {
			if !active || !slices.Contains(l.Rules, r) {
				return errors.New("policy rule conflict")
			}
			matches++
		}
	}
	entries, err := netlink.RouteEntries()
	if err != nil {
		return err
	}
	seen := make(map[uint32]bool)
	for _, r := range entries {
		if r.Family != f {
			continue
		}
		if r.Default && earlier[r.Table] {
			return errors.New("higher priority default policy")
		}
		if r.Table < ecmpTable || r.Table > ecmpTable+2 {
			continue
		}
		if !active || r.Protocol != ecmpProtocol || !r.Default || seen[r.Table] {
			return errors.New("policy route conflict")
		}
		seen[r.Table] = true
	}
	if !active {
		return nil
	}
	if matches != len(l.Rules) {
		return errors.New("missing local policy rule")
	}
	for i, p := range l.Paths {
		id, err := readLinkIdentity(p.Interface)
		if err != nil || id != l.Links[i] {
			return errors.New("multipath interface changed")
		}
		routes, err := netlink.DefaultRoutesInTable(p.Table)
		if err != nil || !slices.Contains(routes, p) {
			return errors.New("source route changed")
		}
	}
	found, err := l.groupPresent()
	if err != nil {
		return err
	}
	if !found {
		return errors.New("multipath default changed")
	}
	return nil
}

func (l *ecmpLease) groupPresent() (bool, error) {
	groups, err := netlink.MultipathRoutes(l.Group.Family, l.Group.Table)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(groups, func(r netlink.MultipathRoute) bool {
		return r.Metric == l.Group.Metric && r.Protocol == l.Group.Protocol && slices.Equal(r.NextHops, l.Group.NextHops)
	}), nil
}

// Linux can turn an IPv6 group into a single gateway when a mux disappears.
// Only remove that remnant if the other original device really is gone and
// both the surviving link identity and the complete route still match.
func (l *ecmpLease) removeRemainingGateway() error {
	if l.Group.Family != netlink.FamilyIPv6 || len(l.Group.NextHops) != len(l.Paths) {
		return nil
	}
	var present [2]bool
	for i, p := range l.Paths {
		id, err := readLinkIdentity(p.Interface)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		present[i] = id == l.Links[i]
	}
	if present[0] == present[1] {
		return nil
	}
	i := 0
	if present[1] {
		i = 1
	}
	want := netlink.DefaultRoute{
		Interface: l.Paths[i].Interface, Family: l.Group.Family,
		Table: l.Group.Table, Protocol: l.Group.Protocol, Metric: l.Group.Metric,
		Gateway: l.Group.NextHops[i].Gateway,
	}
	routes, err := netlink.DefaultRoutesInTable(l.Group.Table)
	if err != nil {
		return err
	}
	// An administrator may have replaced the old group with a different one.
	routes = slices.DeleteFunc(routes, func(r netlink.DefaultRoute) bool { return r.Family != want.Family })
	if len(routes) == 1 && routes[0] == want {
		return netlink.DeleteDefaultRoute(want)
	}
	return nil
}

// A failed release retains ownership until the remaining cleanup succeeds.
func (p *ecmpPolicy) ownsRoutes() bool { return p.lease != nil }

// ensure runs under routeMu. A partial installation or invalidated policy
// must be rolled back before the caller observes the new status.
func (p *ecmpPolicy) ensure(ctx context.Context, c *Connector, a, b netlink.DefaultRoute) (status DialPolicyStatus) {
	defer func() {
		if status == DialActive {
			p.status = DialActive
			return
		}
		status = p.suspend(ctx, c, status)
	}()
	if p.ownsRoutes() && p.status != DialActive {
		// Finish an interrupted release before checking the hash again.
		return DialRouteConflict
	}
	f := a.Family
	policy, err := hashPolicy(f)
	if err != nil || p.hashChanged {
		return DialHashConflict
	}
	if l := p.lease; l != nil {
		if policy != "1" {
			// An administrator deliberately restored L3 hashing during this session.
			// Do not turn it back on at the next recovery tick.
			l.RestoreHash = false
			p.hashChanged = true
			return DialHashConflict
		}
		if err := l.check(true); err != nil {
			return DialRouteConflict
		}
		return DialActive
	}
	if policy != "0" && policy != "1" {
		return DialHashConflict
	}
	if c.state == nil || a.Source == b.Source || a.Interface == b.Interface {
		return DialRouteConflict
	}
	var old ecmpLease
	if err := c.state.Get(ctx, "system", ecmpKey(f), &old); !errors.Is(err, storage.ErrNotFound) {
		return DialRouteConflict
	}
	l, err := newECMPLease(a, b)
	if err != nil || l.check(false) != nil {
		return DialRouteConflict
	}
	// Persist the undo record before the first host mutation.
	l.RestoreHash = policy == "0"
	if err := c.state.Put(ctx, "system", ecmpKey(f), l); err != nil {
		return DialRouteConflict
	}
	p.lease = l
	// Route dumps and recording the lease can take time. Recheck ownership
	// before writing a setting that affects the entire network namespace.
	if current, err := hashPolicy(f); err != nil || current != policy {
		l.RestoreHash = false
		p.hashChanged = err == nil
		return DialHashConflict
	}
	if l.RestoreHash {
		if err := os.WriteFile(hashFile(f), []byte("1"), 0); err != nil {
			l.RestoreHash = false
			return DialHashConflict
		}
	}
	if err := l.install(); err != nil {
		slog.Warn("install local multipath policy", "family", f, "error", err)
		return DialRouteConflict
	}
	return DialActive
}

func (l *ecmpLease) install() error {
	for _, r := range l.Paths {
		if err := netlink.AddDefaultRoute(r); err != nil {
			return err
		}
	}
	if err := netlink.AddMultipathRoute(l.Group); err != nil {
		return err
	}
	// Publish the catch-all local rule last, once both paths are usable.
	for _, r := range l.Rules {
		if err := netlink.AddPolicyRule(r); err != nil {
			return err
		}
	}
	return l.check(true)
}

func (p *ecmpPolicy) suspend(ctx context.Context, c *Connector, reason DialPolicyStatus) DialPolicyStatus {
	if err := p.release(ctx, c); err != nil {
		slog.Warn("remove multipath policy", "error", err)
		return p.status
	}
	p.status = reason
	return reason
}

func (p *ecmpPolicy) release(ctx context.Context, c *Connector) error {
	if p.lease != nil {
		if err := c.removeECMP(ctx, p.lease); err != nil {
			p.status = DialRouteConflict
			return err
		}
		p.lease = nil
	}
	p.status = DialUnavailable
	return nil
}

func (c *Connector) removeECMP(ctx context.Context, l *ecmpLease) error {
	f := l.Group.Family
	ns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(boot)) != l.Links[0].Boot {
		return c.state.Delete(ctx, "system", ecmpKey(f))
	}
	if ns != l.Namespace {
		return errors.New("multipath network namespace changed")
	}
	// Keep the undo record if any step fails. Independent cleanup must
	// still run, especially restoration of the namespace-wide hash policy.
	err = errors.Join(l.removeRules(), l.removeGroup())
	for i, path := range l.Paths {
		err = errors.Join(err, removeSourceRoute(path, l.Links[i]))
	}
	err = errors.Join(err, l.restoreHash())
	// The request can expire during rollback. Finish recording any host
	// changes so the next recovery pass sees the remaining work.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
	defer cancel()
	if err == nil {
		err = c.state.Delete(ctx, "system", ecmpKey(f))
	}
	if err != nil && !l.RestoreHash {
		// A later retry must not undo a new administrator setting after
		// we have given up ownership of the namespace-wide hash policy.
		err = errors.Join(err, c.state.Put(ctx, "system", ecmpKey(f), l))
	}
	return err
}

func (l *ecmpLease) removeRules() error {
	rules, err := netlink.PolicyRules()
	if err != nil {
		return err
	}
	for _, r := range slices.Backward(l.Rules) {
		if slices.Contains(rules, r) {
			err = errors.Join(err, netlink.DeletePolicyRule(r))
		}
	}
	return err
}

func (l *ecmpLease) removeGroup() error {
	present, err := l.groupPresent()
	if err != nil {
		return err
	}
	if !present {
		return l.removeRemainingGateway()
	}
	for i, path := range l.Paths {
		id, err := readLinkIdentity(path.Interface)
		if err != nil || id != l.Links[i] {
			return err
		}
	}
	return netlink.DeleteMultipathRoute(l.Group)
}

func removeSourceRoute(path netlink.DefaultRoute, link linkIdentity) error {
	routes, err := netlink.DefaultRoutesInTable(path.Table)
	if err != nil || !slices.Contains(routes, path) {
		return err
	}
	id, err := readLinkIdentity(path.Interface)
	if err != nil || id != link {
		return err
	}
	return netlink.DeleteDefaultRoute(path)
}

func (l *ecmpLease) restoreHash() error {
	if !l.RestoreHash {
		return nil
	}
	f := l.Group.Family
	policy, err := hashPolicy(f)
	if err != nil {
		return err
	}
	if policy == "1" {
		if err := os.WriteFile(hashFile(f), []byte("0"), 0); err != nil {
			return err
		}
	}
	l.RestoreHash = false
	return nil
}

// The route lock protects leases throughout publication and teardown.
// Recovery may be called more than once while the service is running.
func (c *Connector) hasECMPOwner(family int) bool {
	c.sessions.mu.Lock()
	defer c.sessions.mu.Unlock()
	for _, s := range c.sessions.modems {
		if s.qmap == nil || s.qmap.dual == nil {
			continue
		}
		if s.qmap.dual.policy(family).ownsRoutes() {
			return true
		}
	}
	return false
}

func (c *Connector) recoverECMP(ctx context.Context) error {
	if c.state == nil {
		return nil
	}
	defer c.host.lockRoutes()()
	var result error
	for _, f := range []int{netlink.FamilyIPv4, netlink.FamilyIPv6} {
		if c.hasECMPOwner(f) {
			continue
		}
		var l ecmpLease
		err := c.state.Get(ctx, "system", ecmpKey(f), &l)
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err == nil {
			err = c.removeECMP(ctx, &l)
		}
		result = errors.Join(result, err)
	}
	return result
}
