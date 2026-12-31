package internet

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

const (
	pdnOffline int32 = iota // Also used when a family was never negotiated.
	pdnOnline
	pdnUnknown
)

// A PDN owns its WDS readers. Stop both before closing the sessions or
// reusing their mux, independently of the other PDN's lifetime.
type pdnMonitor struct {
	ipv4, ipv6 atomic.Int32
	cancel     context.CancelFunc
	wg         sync.WaitGroup
}

func (m *pdnMonitor) state(family int) *atomic.Int32 {
	if family == netlink.FamilyIPv4 {
		return &m.ipv4
	}
	return &m.ipv6
}

func (m *pdnMonitor) lost() bool {
	return m == nil || m.ipv4.Load() == pdnOffline && m.ipv6.Load() == pdnOffline
}

func (m *pdnMonitor) connected() bool {
	return m.online(netlink.FamilyIPv4) || m.online(netlink.FamilyIPv6)
}

func (m *pdnMonitor) online(family int) bool {
	return m != nil && m.state(family).Load() == pdnOnline
}

func (p *qmapPDN) watch(ctx context.Context, wake func()) {
	m := &pdnMonitor{}
	p.monitor = m
	ctx, m.cancel = context.WithCancel(ctx)
	for _, s := range p.sessions {
		family := netlink.FamilyIPv6
		if len(s.Info.LocalIPv4) > 0 {
			family = netlink.FamilyIPv4
		}
		state := m.state(family)
		state.Store(pdnOnline)
		m.wg.Go(func() {
			watchPDN(ctx, s, s.Info, func(next int32) {
				if state.Swap(next) != next {
					wake()
				}
			})
		})
	}
}

func (m *pdnMonitor) stop() {
	if m == nil {
		return
	}
	if m.cancel != nil {
		m.cancel()
		m.wg.Wait()
		m.cancel = nil
	}
	m.ipv4.Store(pdnOffline)
	m.ipv6.Store(pdnOffline)
}

type pdnStatusReader interface {
	WatchStatus(context.Context) (<-chan qcom.WDSPacketServiceEvent, error)
	Status(context.Context) (qcom.WDSPacketServiceStatus, error)
}

// WDS indications can be unsupported or stop mid-session. Refresh immediately
// on loss of the subscription and continue polling without sending IP traffic.
func watchPDN(ctx context.Context, reader pdnStatusReader, info qcom.PDNInfo, publish func(int32)) {
	poll := func() {
		if ctx.Err() != nil {
			return
		}
		query, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		status, err := reader.Status(query)
		publish(pdnState(info, status, err))
	}
	events, err := reader.WatchStatus(ctx)
	if err != nil {
		events = nil
		poll()
	}
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				events = nil
				poll()
				continue
			}
			publish(pdnState(info, event.Status, event.RefreshError))
		case <-ticker.C:
			poll()
		}
	}
}

func pdnState(info qcom.PDNInfo, status qcom.WDSPacketServiceStatus, err error) int32 {
	if status.ConnectionStatus == wds.ConnectionStatusDisconnected {
		return pdnOffline
	}
	// A transient read failure suspends ECMP without tearing down the PDN.
	if err != nil || status.ConnectionStatus != wds.ConnectionStatusConnected {
		return pdnUnknown
	}
	// Never re-admit a stale source after the modem renumbers a PDN.
	r := status.Runtime
	if len(info.LocalIPv4) > 0 && (!info.LocalIPv4.Equal(r.LocalIPv4) || !info.IPv4Gateway.Equal(r.IPv4Gateway)) {
		return pdnOffline
	}
	if len(info.LocalIPv6) > 0 && (!info.LocalIPv6.Equal(r.LocalIPv6) || !info.IPv6Gateway.Equal(r.IPv6Gateway)) {
		return pdnOffline
	}
	return pdnOnline
}
