package internet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"slices"

	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

var (
	errSystemDNSUnavailable = errors.New("system default DNS is unavailable")
	errSystemDNSConflict    = errors.New("another connection controls the default DNS")
)

const systemDNSKey = "internet.system_dns"

var rootDNSDomain = dnsDomain{Name: ".", RouteOnly: true}

// Keep the active and previous DNS scopes in the same record as pending writes.
type systemDNSState struct {
	Owners  []systemDNSOwner `json:"owners,omitempty"`
	Pending *systemDNSOwner  `json:"pending,omitempty"`
}

type systemDNSOwner struct {
	Modem     string            `json:"modem"`
	Interface string            `json:"interface"`
	Link      linkIdentity      `json:"link"`
	Servers   []netip.Addr      `json:"servers"`
	Routes    []routeStateRoute `json:"routes"`
}

func (owner systemDNSOwner) sameConnection(other systemDNSOwner) bool {
	return owner.Link == other.Link && owner.Interface == other.Interface && owner.Modem == other.Modem
}

func (c *hostNetwork) loadSystemDNS(ctx context.Context) (systemDNSState, error) {
	var state systemDNSState
	err := c.state.Get(ctx, "system", systemDNSKey, &state)
	if errors.Is(err, storage.ErrNotFound) {
		err = nil
	}
	return state, err
}

func (c *hostNetwork) saveSystemDNS(ctx context.Context, state systemDNSState) error {
	if len(state.Owners) == 0 && state.Pending == nil {
		return c.state.Delete(ctx, "system", systemDNSKey)
	}
	return c.state.Put(ctx, "system", systemDNSKey, state)
}

func (c *hostNetwork) beginSystemDNS(ctx context.Context, modemID string, tracked trackedConnection) (systemDNSState, error) {
	state, err := c.loadSystemDNS(ctx)
	if err != nil {
		return state, err
	}
	if state.Pending != nil {
		return state, fmt.Errorf("%w: previous DNS change is awaiting cleanup", errSystemDNSUnavailable)
	}
	if err := c.systemDNS.check(ctx, tracked.interfaceName); err != nil {
		return state, err
	}
	link, err := c.routeOperationSet().linkID(tracked.interfaceName)
	if err != nil {
		return state, fmt.Errorf("%w: identify DNS interface %s: %w", errSystemDNSUnavailable, tracked.interfaceName, err)
	}
	owner := systemDNSOwner{
		Modem: modemID, Interface: tracked.interfaceName, Link: link,
		Servers: defaultDNSServers(tracked.connectionDNS(), tracked.routes), Routes: routeStateRoutes(tracked.routes),
	}
	if len(owner.Servers) == 0 {
		return state, fmt.Errorf("%w: %s has no DNS servers for its available IP families", errSystemDNSUnavailable, tracked.interfaceName)
	}
	configs, err := c.systemDNS.configuration(ctx)
	if err != nil {
		return state, fmt.Errorf("%w: %w", errSystemDNSUnavailable, err)
	}
	if err := c.checkDNSScopes(configs, state.Owners); err != nil {
		return state, err
	}
	config := configs[link.Index]
	if dnsConfigured(config) && !matchesDNSOwner(config, owner, state.Owners) {
		return state, fmt.Errorf("%w: %s already has per-link DNS settings", errSystemDNSConflict, tracked.interfaceName)
	}
	staged := state
	staged.Pending = &owner
	if err := c.saveSystemDNS(ctx, staged); err != nil {
		return state, err
	}
	return staged, nil
}

func (c *hostNetwork) configureDefaultRouteDNS(ctx context.Context, modemID string, tracked trackedConnection) {
	if c.systemDNS == nil || c.state == nil {
		return
	}
	// An explicit override can leave this link without a reachable address family.
	// Remove its old scope instead of leaving carrier servers in use on that link.
	if len(defaultDNSServers(tracked.connectionDNS(), tracked.routes)) == 0 {
		c.releaseSystemDNS(ctx, tracked.interfaceName)
		return
	}
	state, err := c.beginSystemDNS(ctx, modemID, tracked)
	if err != nil {
		useHostDNS := errors.Is(err, errSystemDNSUnavailable) || errors.Is(err, errSystemDNSConflict)
		if state.Pending != nil || len(state.Owners) != 0 {
			if cleanupErr := c.restoreSystemDNS(ctx, state, ""); cleanupErr != nil {
				err = errors.Join(err, cleanupErr)
				useHostDNS = false
			}
		}
		if useHostDNS {
			slog.Debug("use existing host DNS for default route", "interface", tracked.interfaceName, "error", err)
		} else {
			slog.Warn("configure optional DNS for default route", "interface", tracked.interfaceName, "error", err)
		}
		return
	}
	if err := c.commitSystemDNS(ctx, state); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
		defer cancel()
		err = errors.Join(err, c.restoreSystemDNS(cleanupCtx, state, ""))
		slog.Warn("use existing host DNS after default route change", "interface", tracked.interfaceName, "error", err)
	}
}

// Refresh without changing which default-route owner takes precedence.
func (c *hostNetwork) refreshDefaultRouteDNS(ctx context.Context, modemID string, tracked trackedConnection) {
	if c.systemDNS == nil || c.state == nil {
		return
	}
	if err := c.refreshOwnedDNS(ctx, modemID, tracked); err != nil {
		slog.Warn("refresh default route DNS", "interface", tracked.interfaceName, "error", err)
	}
}

func (c *hostNetwork) refreshOwnedDNS(ctx context.Context, modemID string, tracked trackedConnection) error {
	state, err := c.loadSystemDNS(ctx)
	if err != nil || state.Pending != nil {
		return err
	}
	routes, err := c.routeOperationSet().defaultRoutes()
	if err != nil {
		return err
	}
	active, err := c.preferredDNSOwner(state.Owners, routes)
	if err != nil {
		return err
	}
	if active == nil || active.Modem == modemID && active.Interface == tracked.interfaceName {
		c.configureDefaultRouteDNS(ctx, modemID, tracked)
		return nil
	}
	for i, owner := range state.Owners {
		if owner.Modem != modemID || owner.Interface != tracked.interfaceName || !c.sameDNSLink(owner) {
			continue
		}
		servers := defaultDNSServers(tracked.connectionDNS(), tracked.routes)
		if len(servers) == 0 {
			state.Owners = withoutDNSOwner(state.Owners, owner.Interface)
		} else {
			state.Owners[i].Servers = servers
		}
		return c.saveSystemDNS(ctx, state)
	}
	return nil
}

func defaultDNSServers(addresses []string, routes []netlink.DefaultRoute) []netip.Addr {
	var servers []netip.Addr
	for _, raw := range addresses {
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			continue
		}
		addr = addr.Unmap().WithZone("")
		if !addr.IsGlobalUnicast() && !addr.IsLinkLocalUnicast() {
			continue
		}
		family := netlink.FamilyIPv6
		if addr.Is4() {
			family = netlink.FamilyIPv4
		}
		if _, ok := preferredMetric(family, routes); ok && !slices.Contains(servers, addr) {
			servers = append(servers, addr)
		}
	}
	return servers
}

func (c *hostNetwork) commitSystemDNS(ctx context.Context, state systemDNSState) error {
	owner := *state.Pending
	current, err := c.routeOperationSet().defaultRoutes()
	if err != nil {
		return err
	}
	preferred, err := defaultRoutesFromState(owner.Routes)
	if err != nil {
		return err
	}
	preferredCount := 0
	for _, route := range preferred {
		if routePreferred(route, current) {
			preferredCount++
		}
	}
	// An established DNS owner can keep serving the remaining preferred family.
	registered := slices.ContainsFunc(state.Owners, owner.sameConnection)
	if preferredCount == 0 || !registered && preferredCount != len(preferred) {
		return fmt.Errorf("%w: %s does not have the preferred routes", errSystemDNSConflict, owner.Interface)
	}
	if err := c.switchSystemDNS(ctx, state.Owners, &owner); err != nil {
		return err
	}
	state.Owners = append(withoutDNSOwner(state.Owners, owner.Interface), owner)
	state.Pending = nil
	return c.saveSystemDNS(ctx, state)
}

func (c *hostNetwork) switchSystemDNS(ctx context.Context, owners []systemDNSOwner, next *systemDNSOwner) error {
	var live []systemDNSOwner
	for _, owner := range owners {
		id, err := c.routeOperationSet().linkID(owner.Interface)
		if errors.Is(err, os.ErrNotExist) || err == nil && id != owner.Link {
			continue
		}
		if err != nil {
			return err
		}
		live = append(live, owner)
	}
	if next == nil && len(live) == 0 {
		return nil
	}
	configs, err := c.systemDNS.configuration(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", errSystemDNSUnavailable, err)
	}
	var replaceServers bool
	var allowed []systemDNSOwner
	if next != nil {
		allowed = append(slices.Clone(live), *next)
		if err := c.checkDNSScopes(configs, allowed); err != nil {
			return err
		}
		config := configs[next.Link.Index]
		replaceServers = matchesDNSOwner(config, *next, live)
		if !canWriteDNS(config, *next) && !replaceServers {
			return fmt.Errorf("%w: DNS settings changed on %s", errSystemDNSConflict, next.Interface)
		}
	}
	for _, owner := range live {
		if next != nil && owner.Link == next.Link {
			continue
		}
		if !c.sameDNSLink(owner) {
			continue
		}
		config, err := c.clearOwnedDNS(ctx, owner, configs[owner.Link.Index])
		if err != nil {
			return err
		}
		configs[owner.Link.Index] = config
	}
	if next == nil {
		return nil
	}
	if err := c.checkDNSScopes(configs, allowed); err != nil {
		return err
	}
	return c.applyOwnedDNS(ctx, *next, configs[next.Link.Index], replaceServers)
}

func matchesDNSOwner(config linkDNS, target systemDNSOwner, owners []systemDNSOwner) bool {
	return slices.ContainsFunc(owners, func(owner systemDNSOwner) bool {
		return owner.sameConnection(target) && hasOwnedDNS(config, owner)
	})
}

func (c *hostNetwork) checkDNSScopes(configs map[int32]linkDNS, owners []systemDNSOwner) error {
	for index, config := range configs {
		if len(config.servers) == 0 || !slices.ContainsFunc(config.domains, func(domain dnsDomain) bool { return domain.Name == "." }) {
			continue
		}
		owned := slices.ContainsFunc(owners, func(owner systemDNSOwner) bool {
			return owner.Link.Index == index && c.sameDNSLink(owner) && hasOwnedDNS(config, owner)
		})
		if !owned {
			return fmt.Errorf("%w: interface index %d already has the default DNS domain (~.)", errSystemDNSConflict, index)
		}
	}
	return nil
}

func (c *hostNetwork) applyOwnedDNS(ctx context.Context, owner systemDNSOwner, config linkDNS, replaceServers bool) error {
	if !c.sameDNSLink(owner) {
		return fmt.Errorf("%w: interface %s changed during promotion", errSystemDNSConflict, owner.Interface)
	}
	if !canWriteDNS(config, owner) && !replaceServers {
		return fmt.Errorf("%w: DNS settings changed on %s", errSystemDNSConflict, owner.Interface)
	}
	if hasOwnedDNS(config, owner) {
		return nil
	}
	if len(config.servers) == 0 || replaceServers {
		if err := c.systemDNS.setServers(ctx, owner.Link.Index, owner.Servers); err != nil {
			return fmt.Errorf("%w: set DNS on %s: %w", errSystemDNSUnavailable, owner.Interface, err)
		}
	}
	if len(config.domains) == 0 {
		if err := c.systemDNS.setDomains(ctx, owner.Link.Index, []dnsDomain{rootDNSDomain}); err != nil {
			return fmt.Errorf("%w: set DNS domain on %s: %w", errSystemDNSUnavailable, owner.Interface, err)
		}
	}
	configs, err := c.systemDNS.configuration(ctx)
	if err != nil {
		return fmt.Errorf("%w: verify DNS on %s: %w", errSystemDNSUnavailable, owner.Interface, err)
	}
	if !hasOwnedDNS(configs[owner.Link.Index], owner) {
		return fmt.Errorf("%w: DNS settings changed on %s", errSystemDNSConflict, owner.Interface)
	}
	return c.checkDNSScopes(configs, []systemDNSOwner{owner})
}

func (c *hostNetwork) clearOwnedDNS(ctx context.Context, owner systemDNSOwner, config linkDNS) (linkDNS, error) {
	if config.customServers {
		return config, nil
	}
	// Compare each property separately to remove a partially applied write.
	// Leave any externally replaced property in place.
	if slices.Equal(config.servers, owner.Servers) {
		if err := c.systemDNS.setServers(ctx, owner.Link.Index, nil); err != nil {
			return config, fmt.Errorf("clear DNS on %s: %w", owner.Interface, err)
		}
		config.servers = nil
	}
	if slices.Equal(config.domains, []dnsDomain{rootDNSDomain}) {
		if err := c.systemDNS.setDomains(ctx, owner.Link.Index, nil); err != nil {
			return config, fmt.Errorf("clear DNS domain on %s: %w", owner.Interface, err)
		}
		config.domains = nil
	}
	return config, nil
}

func (c *hostNetwork) sameDNSLink(owner systemDNSOwner) bool {
	link, err := c.routeOperationSet().linkID(owner.Interface)
	return err == nil && link == owner.Link
}

func dnsConfigured(config linkDNS) bool {
	return len(config.servers) > 0 || len(config.domains) > 0
}

func hasOwnedDNS(config linkDNS, owner systemDNSOwner) bool {
	return !config.customServers && slices.Equal(config.servers, owner.Servers) && slices.Equal(config.domains, []dnsDomain{rootDNSDomain})
}

func canWriteDNS(config linkDNS, owner systemDNSOwner) bool {
	return !config.customServers && (len(config.servers) == 0 || slices.Equal(config.servers, owner.Servers)) &&
		(len(config.domains) == 0 || slices.Equal(config.domains, []dnsDomain{rootDNSDomain}))
}

func withoutDNSOwner(owners []systemDNSOwner, name string) []systemDNSOwner {
	return slices.DeleteFunc(slices.Clone(owners), func(owner systemDNSOwner) bool { return owner.Interface == name })
}

func (c *hostNetwork) preferredDNSOwner(owners []systemDNSOwner, routes []netlink.DefaultRoute) (*systemDNSOwner, error) {
	for i := len(owners) - 1; i >= 0; i-- {
		owner := owners[i]
		if !c.sameDNSLink(owner) {
			continue
		}
		preferred, err := defaultRoutesFromState(owner.Routes)
		if err != nil {
			return nil, err
		}
		// A prior owner can still be preferred for the other IP family.
		if slices.ContainsFunc(preferred, func(route netlink.DefaultRoute) bool { return routePreferred(route, routes) }) {
			return &owner, nil
		}
	}
	return nil, nil
}

func (c *hostNetwork) restoreSystemDNS(ctx context.Context, state systemDNSState, name string) error {
	owners := withoutDNSOwner(state.Owners, name)
	previous := state.Owners
	if state.Pending != nil {
		previous = append(slices.Clone(previous), *state.Pending)
	}
	routes, err := c.routeOperationSet().defaultRoutes()
	if err != nil {
		return err
	}
	owners = slices.DeleteFunc(owners, func(owner systemDNSOwner) bool {
		id, err := c.routeOperationSet().linkID(owner.Interface)
		return errors.Is(err, os.ErrNotExist) || err == nil && id != owner.Link
	})
	next, err := c.preferredDNSOwner(owners, routes)
	if err != nil {
		return err
	}
	if err := c.switchSystemDNS(ctx, previous, next); err != nil {
		if !errors.Is(err, errSystemDNSConflict) {
			return err
		}
		// A VPN may have claimed ~. during a rollback or disconnect. Clear our
		// registrations and let the host policy take effect in that case.
		if cleanupErr := c.switchSystemDNS(ctx, previous, nil); cleanupErr != nil {
			return errors.Join(err, cleanupErr)
		}
		slog.Debug("system default DNS controlled by another connection", "error", err)
	}
	if state.Pending == nil && len(state.Owners) == len(owners) {
		return nil
	}
	state.Owners = owners
	state.Pending = nil
	return c.saveSystemDNS(ctx, state)
}

func (c *hostNetwork) releaseSystemDNS(ctx context.Context, name string) {
	c.releaseDNSOwner(ctx, func(owner systemDNSOwner) bool { return owner.Interface == name })
}

func (c *hostNetwork) releaseModemSystemDNS(ctx context.Context, modemID string) {
	c.releaseDNSOwner(ctx, func(owner systemDNSOwner) bool { return owner.Modem == modemID })
}

func (c *hostNetwork) releaseDNSOwner(ctx context.Context, matches func(systemDNSOwner) bool) {
	if c.systemDNS == nil || c.state == nil {
		return
	}
	state, err := c.loadSystemDNS(ctx)
	if err != nil {
		slog.Warn("read DNS state for cleanup", "error", err)
		return
	}
	if state.Pending != nil {
		return
	}
	for _, owner := range state.Owners {
		if matches(owner) {
			if err := c.restoreSystemDNS(ctx, state, owner.Interface); err != nil {
				slog.Warn("release default DNS", "interface", owner.Interface, "error", err)
			}
			return
		}
	}
}

func (c *Connector) recoverSystemDNS(ctx context.Context) error {
	if c.host.systemDNS == nil || c.host.state == nil {
		return nil
	}
	defer c.host.lockRoutes()()
	state, err := c.host.loadSystemDNS(ctx)
	if err != nil || (state.Pending == nil && len(state.Owners) == 0) {
		return err
	}
	if err := c.host.restoreSystemDNS(ctx, state, ""); err != nil {
		return err
	}

	// The journal tracks what may be installed. A failed write can leave it
	// describing the old servers even though the SIM already saved the new list.
	tracked := c.sessions.routeOwners()
	for _, owner := range state.Owners {
		connection, ok := tracked[owner.Modem]
		if ok && c.host.dnsPreferenceChanged(owner, connection) {
			c.host.refreshDefaultRouteDNS(ctx, owner.Modem, connection)
		}
	}
	return ctx.Err()
}

func (c *hostNetwork) dnsPreferenceChanged(owner systemDNSOwner, tracked trackedConnection) bool {
	return tracked.prefs.DefaultRoute && owner.Interface == tracked.interfaceName && c.sameDNSLink(owner) &&
		!slices.Equal(owner.Servers, defaultDNSServers(tracked.connectionDNS(), tracked.routes))
}

func (c *hostNetwork) adoptSystemDNS(ctx context.Context, modemID string, tracked trackedConnection) {
	if c.systemDNS == nil || c.state == nil || !tracked.prefs.DefaultRoute {
		return
	}
	state, err := c.loadSystemDNS(ctx)
	if err == nil && state.Pending == nil {
		for _, owner := range state.Owners {
			if owner.Modem == modemID && c.dnsPreferenceChanged(owner, tracked) {
				c.refreshDefaultRouteDNS(ctx, modemID, tracked)
				return
			}
		}
	}
	if err == nil && state.Pending == nil && len(state.Owners) == 0 {
		_, found, loadErr := c.persistence.loadRouteStateForModem(ctx, modemID, tracked.interfaceName)
		err = loadErr
		// Most legacy defaults have no takeover record. Use the live bearer
		// and its exact static, source-addressed routes as corroboration.
		if err == nil && !found && (len(tracked.routes) == 0 || slices.ContainsFunc(tracked.routes, func(route netlink.DefaultRoute) bool {
			return !route.Source.IsValid() || route.Protocol != 0
		})) {
			slog.Debug("cannot establish ownership of legacy default route", "interface", tracked.interfaceName)
			return
		}
		if err == nil {
			c.configureDefaultRouteDNS(ctx, modemID, tracked)
		}
	}
	if err != nil {
		slog.Warn("adopt system default DNS", "interface", tracked.interfaceName, "error", err)
	}
}
