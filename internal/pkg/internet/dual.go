package internet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

const (
	secondaryMux           = 3 // Mux 2 belongs to IMS.
	secondaryDialTimeout   = 20 * time.Second
	secondaryRetryInterval = time.Minute
)

var (
	// ErrDualDialOnline prevents a live transition between bearer formats.
	ErrDualDialOnline = errors.New("disconnect before changing dual dial settings")
	// ErrDualDialUnsupported indicates a missing or occupied QMAP interface.
	ErrDualDialUnsupported = errors.New("dual dial requires an available QMI QMAP interface")
	// ErrSecondaryAPN indicates that the secondary APN is missing or invalid.
	ErrSecondaryAPN = errors.New("enter a valid secondary APN")
	// ErrSecondaryCredentials indicates an overlength secondary username or password.
	ErrSecondaryCredentials = errors.New("secondary APN username and password must each be at most 100 characters")

	apnLabel = regexp.MustCompile("(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
)

func validAPN(value string) bool {
	if len(value) > 100 {
		return false
	}
	for label := range strings.SplitSeq(value, ".") {
		if !apnLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func (c *Connector) supportsDual(m *mmodem.Modem) bool {
	return m != nil && !c.sessions.qualcomm410SelectedFor(m.EquipmentIdentifier) && modemlink.SupportsQMAP(m)
}

func (c *Connector) describeDualDial(access modemAccess, result *Connection) {
	if result == nil {
		return
	}
	result.DualDialSupported = result.DualDial != nil || c.supportsDual(access.modem)
}

// SecondaryAPNProfile explicitly selects the secondary PDN's families and
// authentication. Empty credentials are intentional. Older preferences omit
// the profile and inherit credentials and negotiated families from the primary.
type SecondaryAPNProfile struct {
	IPType      string `json:"ipType" validate:"max=20" jsonschema:"IP family requested for the secondary PDN"`
	APNAuth     string `json:"apnAuth" validate:"max=50" jsonschema:"authentication mode for the secondary APN"`
	APNUsername string `json:"apnUsername" validate:"max=100" jsonschema:"username for secondary APN authentication"`
	APNPassword string `json:"apnPassword" validate:"max=100" jsonschema:"password for secondary APN authentication (redacted from MCP responses)"`
}

func (p *SecondaryAPNProfile) clone() *SecondaryAPNProfile {
	if p == nil {
		return nil
	}
	copy := *p
	return &copy
}

// DialPath contains only connection metadata and interface counters.
type DialPath struct {
	APN           string
	InterfaceName string
	IPv4Addresses []string
	IPv6Addresses []string
	Connected     bool
	RXBytes       uint64
	TXBytes       uint64
}

// DialPolicyStatus describes one address family's local multipath policy.
// The zero value keeps traffic on the existing routes.
type DialPolicyStatus uint8

const (
	DialUnavailable DialPolicyStatus = iota
	DialActive
	DialDefaultConflict
	DialRouteConflict
	DialHashConflict
)

// DualDialStatus reports policy eligibility for each address family separately.
type DualDialStatus struct {
	Primary   DialPath
	Secondary DialPath
	IPv4      DialPolicyStatus
	IPv6      DialPolicyStatus
}

// Shared by QMAP snapshots under the modem operation lock. Watchers only
// publish WDS state and wake the recovery loop, never mutate host routes.
type dualConnection struct {
	apn                  string
	secondary            qmapPDN
	ipv4, ipv6           ecmpPolicy
	revision             uint64
	retry                time.Time
	carriedRX, carriedTX uint64
}

func (d *dualConnection) openSecond(ctx context.Context, c *Connector, q *qmapConnection, p Preferences) {
	// A slow primary call can leave little of the shared activation deadline.
	// Reserve half of the remaining time for host setup and persistence.
	timeout := secondaryDialTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline)/2)
	}
	if timeout <= 0 || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	families, err := secondaryDialFamilies(q.primary.sessions, p.SecondaryProfile)
	if err != nil {
		slog.Warn("resolve secondary PDN families", "error", err)
		return
	}
	p.APN = d.apn
	if profile := p.SecondaryProfile; profile != nil {
		p.APNUsername, p.APNPassword, p.APNAuth = profile.APNUsername, profile.APNPassword, profile.APNAuth
	}
	results, err := c.openMux(ctx, q.modem, p, families, secondaryMux)
	if err != nil {
		slog.Warn("open second Internet PDN", "error", err)
		return
	}
	for _, r := range results {
		if r.err != nil {
			slog.Warn("open second Internet family", "error", r.err)
			continue
		}
		if err := d.addSecondaryFamily(q.primary.sessions, r); err != nil {
			slog.Warn("reject secondary session", "error", errors.Join(err, r.session.Close()))
		}
	}
	d.secondary.link.secondary = true
}

func secondaryDialFamilies(primary []*modemlink.QMAPSession, profile *SecondaryAPNProfile) ([]wds.IPFamilyPreference, error) {
	if profile != nil {
		return qmapIPPreferences(profile.IPType)
	}
	// Legacy profiles only request families negotiated by the primary.
	// Some networks reject the whole batch if either family is unavailable.
	families := make([]wds.IPFamilyPreference, 0, len(primary))
	for _, session := range primary {
		family := wds.IPFamilyPrefIPv6
		if len(session.Info.LocalIPv4) > 0 {
			family = wds.IPFamilyPrefIPv4
		}
		families = append(families, family)
	}
	return families, nil
}

func (d *dualConnection) addSecondaryFamily(primary []*modemlink.QMAPSession, result qmapSessionResult) error {
	s := result.session
	for _, first := range primary {
		if first.InterfaceName == s.InterfaceName {
			return errors.New("both PDNs use the same interface")
		}
		if len(first.Info.LocalIPv4) > 0 && first.Info.LocalIPv4.Equal(s.Info.LocalIPv4) ||
			len(first.Info.LocalIPv6) > 0 && first.Info.LocalIPv6.Equal(s.Info.LocalIPv6) {
			return errors.New("both PDNs use the same address")
		}
	}
	return d.secondary.addFamily(result)
}

func (d *dualConnection) activate(ctx context.Context, c *Connector, q *qmapConnection) {
	q.primary.watch(q.primary.tracked.diagnostics.lifetime, c.recovery.wakeDual)
	d.configureSecond(ctx, c, q)
	d.reconcile(ctx, c, q)
}

func (d *dualConnection) configureSecond(ctx context.Context, c *Connector, q *qmapConnection) {
	d.retry = time.Now().Add(secondaryRetryInterval)
	if len(d.secondary.sessions) > 0 {
		err := d.secondary.configure(ctx, c, q.modem.EquipmentIdentifier, Preferences{APN: d.apn})
		if err == nil {
			tracked := &d.secondary.tracked
			tracked.traffic = c.diagnostics.startConnectionTraffic(tracked.interfaceName)
			d.revision++
			d.secondary.watch(q.primary.tracked.diagnostics.lifetime, c.recovery.wakeDual)
			return
		}
		slog.Warn("configure second Internet PDN", "error", err)
	}
	if err := errors.Join(d.closeSecond(ctx, c), c.removeSecondary(ctx, q.modem)); err != nil {
		slog.Warn("release unused mux", "error", err)
	}
}

func (pdn *qmapPDN) dialPath(apn string, reading trafficReading) DialPath {
	t := pdn.tracked
	p := DialPath{APN: apn, InterfaceName: t.interfaceName, RXBytes: reading.totals.RXBytes, TXBytes: reading.totals.TXBytes}
	if reading.sessionID == "" {
		return p
	}
	v4 := pdn.monitor.online(netlink.FamilyIPv4)
	v6 := pdn.monitor.online(netlink.FamilyIPv6)
	p.Connected = v4 || v6
	for _, a := range t.addresses {
		switch {
		case v4 && a.Addr().Is4():
			p.IPv4Addresses = append(p.IPv4Addresses, a.String())
		case v6 && a.Addr().Is6():
			p.IPv6Addresses = append(p.IPv6Addresses, a.String())
		}
	}
	return p
}

func (d *dualConnection) snapshot(q *qmapConnection, primary, secondary trafficReading) *DualDialStatus {
	status := &DualDialStatus{
		Primary:   q.primary.dialPath(q.primary.tracked.prefs.APN, primary),
		Secondary: d.secondary.dialPath(d.apn, secondary),
		IPv4:      d.ipv4.status,
		IPv6:      d.ipv6.status,
	}
	status.Secondary.RXBytes += d.carriedRX
	status.Secondary.TXBytes += d.carriedTX
	// Link or WDS changes may be visible before route reconciliation runs.
	if len(status.Primary.IPv4Addresses) == 0 || len(status.Secondary.IPv4Addresses) == 0 {
		status.IPv4 = DialUnavailable
	}
	if len(status.Primary.IPv6Addresses) == 0 || len(status.Secondary.IPv6Addresses) == 0 {
		status.IPv6 = DialUnavailable
	}
	return status
}

func (d *dualConnection) release(ctx context.Context, c *Connector, keepInterface string) error {
	return errors.Join(d.ipv4.release(ctx, c), d.ipv6.release(ctx, c), d.secondary.close(ctx, c, keepInterface))
}

// The caller releases the mux separately, either for redial or together
// with the primary mux when restoring the original data format.
func (d *dualConnection) closeSecond(ctx context.Context, c *Connector) error {
	last := c.diagnostics.readTraffic(d.secondary.tracked).totals
	d.carriedRX += last.RXBytes
	d.carriedTX += last.TXBytes
	return d.secondary.close(ctx, c, "")
}

func (c *connectionRecovery) wakeDual() {
	select {
	case c.dualWake <- struct{}{}:
	default:
	}
}

func (c *Connector) refreshDual(ctx context.Context, shutdown bool) {
	c.sessions.mu.Lock()
	var devices []*mmodem.Modem
	for _, s := range c.sessions.modems {
		if s.qmap != nil && s.qmap.dual != nil {
			devices = append(devices, s.qmap.modem)
		}
	}
	c.sessions.mu.Unlock()
	for _, m := range devices {
		lock := c.sessions.modemLock(m.EquipmentIdentifier)
		if shutdown {
			if err := lock.Acquire(ctx, 1); err != nil {
				return
			}
		} else if !lock.TryAcquire(1) {
			// Leave a busy modem for the next pass, so route and DNS
			// recovery for other modems can continue.
			continue
		}
		c.refreshDualLocked(ctx, m, shutdown)
		lock.Release(1)
	}
}

func (c *Connector) refreshDualLocked(ctx context.Context, m *mmodem.Modem, shutdown bool) {
	c.sessions.mu.Lock()
	state := c.sessions.modems[m.EquipmentIdentifier]
	owned := state != nil && state.qmap != nil && state.qmap.modem == m && state.qmap.dual != nil
	c.sessions.mu.Unlock()
	if !owned {
		return
	}
	q := c.sessions.qmapConnection(m)
	if shutdown || q == nil || q.primary.monitor.lost() {
		if err := c.disconnectQMAPLocked(ctx, m); err != nil {
			slog.Warn("release dual dial", "error", err)
		}
		return
	}
	defer c.host.lockRoutes()()
	if current := c.sessions.qmapConnection(m); current != nil {
		current.dual.reconcile(ctx, c, current)
	}
}

// Always On owns redial. A slow WDS call must not stall route or DNS recovery.
// The modem lock protects both PDNs; only host changes need the route lock.
func (d *dualConnection) retrySecond(ctx context.Context, c *Connector, q *qmapConnection) error {
	if !q.primary.monitor.connected() || !d.secondary.monitor.lost() || time.Now().Before(d.retry) {
		return nil
	}
	if d.ipv4.ownsRoutes() || d.ipv6.ownsRoutes() {
		c.recovery.wakeDual()
		return nil
	}
	d.retry = time.Now().Add(secondaryRetryInterval)
	m := q.modem
	target := m.SIMIdentity()
	if !m.MatchesSIMActivation(target) || q.primary.tracked.activation != target {
		return mmodem.ErrSIMChanged
	}
	if err := errors.Join(d.closeSecond(ctx, c), c.removeSecondary(ctx, m)); err != nil {
		return fmt.Errorf("release secondary PDN: %w", err)
	}
	if name, err := c.qmapOperationSet().muxName(m, secondaryMux); err != nil || name != "" {
		return err
	}
	d.openSecond(ctx, c, q, q.primary.tracked.prefs)
	defer c.host.lockRoutes()()
	// A different modem may have changed default route ownership while
	// the call was opening. Use the newly published route snapshot.
	current := c.sessions.qmapConnection(m)
	if current == nil || current.dual != d || !m.MatchesSIMActivation(target) || !current.primary.monitor.connected() || ctx.Err() != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionCleanupTimeout)
		defer cancel()
		return errors.Join(d.closeSecond(cleanup, c), c.removeSecondary(cleanup, m))
	}
	d.configureSecond(ctx, c, current)
	d.reconcile(ctx, c, current)
	return nil
}

func (d *dualConnection) policy(family int) *ecmpPolicy {
	if family == netlink.FamilyIPv4 {
		return &d.ipv4
	}
	return &d.ipv6
}

func (d *dualConnection) reconcile(ctx context.Context, c *Connector, q *qmapConnection) {
	routes, err := c.host.routeOperationSet().defaultRoutes()
	for _, family := range []int{netlink.FamilyIPv4, netlink.FamilyIPv6} {
		policy := d.policy(family)
		primary, secondary, ready := d.paths(q, family)
		previous := policy.status
		switch {
		case !ready:
			policy.suspend(ctx, c, DialUnavailable)
		case err != nil:
			policy.suspend(ctx, c, DialRouteConflict)
		case !routePreferred(primary, routes):
			policy.suspend(ctx, c, DialDefaultConflict)
		default:
			policy.ensure(ctx, c, primary, secondary)
		}
		if policy.status != previous {
			d.revision++
		}
	}
}

func (d *dualConnection) paths(q *qmapConnection, family int) (primary, secondary netlink.DefaultRoute, ready bool) {
	if !q.primary.monitor.online(family) || !d.secondary.monitor.online(family) {
		return primary, secondary, false
	}
	for _, r := range q.primary.tracked.routes {
		if r.Family == family {
			primary = r
			break
		}
	}
	for _, n := range d.secondary.link.networks {
		if n.prefix.Addr().Is4() == (family == netlink.FamilyIPv4) {
			secondary = netlink.DefaultRoute{Family: family, Source: n.prefix.Addr(), Gateway: n.gateway, Interface: d.secondary.tracked.interfaceName}
			break
		}
	}
	return primary, secondary, primary.Source.IsValid() && secondary.Source.IsValid()
}
