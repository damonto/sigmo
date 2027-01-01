package internet

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/netlink"
)

// TrafficStatus reports whether a managed Internet connection is active and can be sampled.
type TrafficStatus struct {
	DualDial  *DualDialStatus
	Connected bool
	SessionID string
	Sample    *TrafficSample
}

// TrafficSample counts interface bytes since Sigmo established or recovered the connection.
type TrafficSample struct {
	ElapsedMilliseconds int64
	RXBytes             uint64
	TXBytes             uint64
}

// Connection details can show the last known totals even when a live rate
// cannot be calculated. Only a fresh reading is published as a traffic sample.
type trafficReading struct {
	sessionID string
	totals    TrafficSample
	fresh     bool
	dualDial  *DualDialStatus
}

func (r trafficReading) status() TrafficStatus {
	if r.sessionID == "" {
		return TrafficStatus{}
	}
	status := TrafficStatus{Connected: true, SessionID: r.sessionID, DualDial: r.dualDial}
	if r.fresh {
		status.Sample = &r.totals
	}
	return status
}

// The modem operation lock protects sampling and replacement of this meter.
type connectionTraffic struct {
	id      string
	started time.Time
	last    netlink.LinkBytes
	rx      uint64
	tx      uint64
}

func (c *diagnosticMonitor) linkBytes(name string) (netlink.LinkBytes, error) {
	if c.readLinkBytes != nil {
		return c.readLinkBytes(name)
	}
	return netlink.ReadLinkBytes(name)
}

func (c *diagnosticMonitor) startConnectionTraffic(name string) *connectionTraffic {
	// A failed read leaves the first successful sample to establish the baseline.
	baseline, _ := c.linkBytes(name)
	return &connectionTraffic{id: rand.Text(), started: time.Now(), last: baseline}
}

func (tracked trackedConnection) sessionID() string {
	if tracked.traffic == nil {
		return ""
	}
	return tracked.traffic.id
}

func (meter *connectionTraffic) record(current netlink.LinkBytes) bool {
	if meter.last.Index != 0 && current.Index != meter.last.Index {
		return false
	}
	if meter.last.Index != 0 {
		// A driver reset may clear either counter. Retain the bytes already
		// measured and include the bytes counted since the reset.
		meter.rx += counterAdvance(meter.last.RXBytes, current.RXBytes)
		meter.tx += counterAdvance(meter.last.TXBytes, current.TXBytes)
	}
	meter.last = current
	return true
}

func counterAdvance(previous, current uint64) uint64 {
	if current < previous {
		return current
	}
	return current - previous
}

// Traffic reads the active data interface without invoking modem statistics commands.
func (c *Connector) Traffic(ctx context.Context, modem *mmodem.Modem) (TrafficStatus, error) {
	if modem == nil {
		return TrafficStatus{}, ErrModemRequired
	}
	if err := ctx.Err(); err != nil {
		return TrafficStatus{}, err
	}
	access := modemAccess{modem: modem}
	lock := c.sessions.modemLock(access.id())
	if !lock.TryAcquire(1) {
		return TrafficStatus{}, ErrOperationInProgress
	}
	defer lock.Release(1)
	if enabled, _ := c.sessions.airplaneModeState(access.id()); enabled || modem.Snapshot().AirplaneMode() {
		return TrafficStatus{}, nil
	}
	return c.trafficLocked(ctx, access)
}

func (c *Connector) trafficLocked(ctx context.Context, modem internetModem) (TrafficStatus, error) {
	target := modem.simIdentity()
	if qmap := c.sessions.qmapConnectionFor(modem.id(), modem.generation(), target); qmap != nil {
		return c.diagnostics.readQMAPTraffic(qmap).status(), nil
	}
	tracked, ok := c.sessions.connection(modem.id())
	if !ok || tracked.modemGeneration != modem.generation() || tracked.activation != target {
		return TrafficStatus{}, nil
	}
	bearer, err := modem.bearer(ctx, tracked.bearerPath)
	if errors.Is(err, mmodem.ErrNotFound) {
		return TrafficStatus{}, nil
	}
	if err != nil {
		return TrafficStatus{}, err
	}
	connected, err := bearer.Connected(ctx)
	if err != nil || !connected {
		return TrafficStatus{}, err
	}
	return c.diagnostics.readTraffic(tracked).status(), nil
}

func (c *diagnosticMonitor) readQMAPTraffic(q *qmapConnection) trafficReading {
	reading := c.readTraffic(q.primary.tracked)
	d := q.dual
	if d == nil {
		return reading
	}
	secondary := c.readTraffic(d.secondary.tracked)
	reading.dualDial = d.snapshot(q, reading, secondary)
	reading.totals.RXBytes += reading.dualDial.Secondary.RXBytes
	reading.totals.TXBytes += reading.dualDial.Secondary.TXBytes
	// A missing mux can contribute only its retained bytes. An unreadable
	// counter on a live mux can still advance before the next sample.
	if !secondary.fresh && secondary.sessionID != "" && !d.secondary.monitor.lost() {
		reading.fresh = false
	}
	return reading
}

func (c *diagnosticMonitor) readTraffic(tracked trackedConnection) trafficReading {
	meter := tracked.traffic
	if meter == nil {
		return trafficReading{}
	}
	current, err := c.linkBytes(tracked.interfaceName)
	reading := trafficReading{sessionID: meter.id}
	switch {
	case err == nil:
		reading.fresh = meter.record(current)
		if !reading.fresh {
			reading.sessionID = "" // The name now belongs to a different link.
		}
	case errors.Is(err, netlink.ErrInterfaceNotFound):
		reading.sessionID = ""
	}
	reading.totals = TrafficSample{
		ElapsedMilliseconds: time.Since(meter.started).Milliseconds(),
		RXBytes:             meter.rx,
		TXBytes:             meter.tx,
	}
	return reading
}
