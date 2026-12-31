package internet

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

func TestPDNState(t *testing.T) {
	for _, ip := range []string{"10.1.0.2", "2001:db8::2"} {
		t.Run(ip, func(t *testing.T) {
			info := qcom.PDNInfo{}
			status := qcom.WDSPacketServiceStatus{ConnectionStatus: wds.ConnectionStatusConnected}
			addr := net.ParseIP(ip)
			if addr.To4() != nil {
				info.LocalIPv4, info.IPv4Gateway = addr, net.ParseIP("10.1.0.1")
				status.Runtime.LocalIPv4, status.Runtime.IPv4Gateway = info.LocalIPv4, info.IPv4Gateway
			} else {
				info.LocalIPv6, info.IPv6Gateway = addr, net.ParseIP("2001:db8::1")
				status.Runtime.LocalIPv6, status.Runtime.IPv6Gateway = info.LocalIPv6, info.IPv6Gateway
			}
			if got := pdnState(info, status, nil); got != pdnOnline {
				t.Fatal("matching runtime must be online")
			}
			if got := pdnState(info, status, context.DeadlineExceeded); got != pdnUnknown {
				t.Fatal("a failed runtime refresh must suspend routing without tearing down the call")
			}
			status.Runtime.IPv4Gateway = net.ParseIP("10.1.0.3")
			status.Runtime.LocalIPv6 = net.ParseIP("2001:db8::3")
			if got := pdnState(info, status, nil); got != pdnOffline {
				t.Fatal("renumbered PDN reused its old configuration")
			}
		})
	}
	var m pdnMonitor
	m.ipv4.Store(pdnOnline)
	m.ipv6.Store(pdnUnknown)
	if m.lost() || !m.connected() {
		t.Fatal("a single connected family should keep the PDN online")
	}
	m.ipv4.Store(pdnOffline)
	if m.lost() || m.connected() {
		t.Fatal("unknown WDS status must not cause a redial or enable ECMP")
	}
}

type interruptedPDN struct {
	events          chan qcom.WDSPacketServiceEvent
	polling, exited chan struct{}
}

func (s interruptedPDN) WatchStatus(context.Context) (<-chan qcom.WDSPacketServiceEvent, error) {
	if s.events == nil {
		return nil, errors.New("indications unavailable")
	}
	return s.events, nil
}

func (s interruptedPDN) Status(ctx context.Context) (qcom.WDSPacketServiceStatus, error) {
	close(s.polling)
	<-ctx.Done()
	close(s.exited)
	return qcom.WDSPacketServiceStatus{}, ctx.Err()
}

func TestPDNMonitorJoinsFallbackPollBeforeRedial(t *testing.T) {
	for _, tc := range []struct {
		name   string
		closed bool
	}{{"unsupported", false}, {"closed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			reader := interruptedPDN{polling: make(chan struct{}), exited: make(chan struct{})}
			if tc.closed {
				reader.events = make(chan qcom.WDSPacketServiceEvent)
				close(reader.events)
			}
			var m pdnMonitor
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			m.cancel = cancel
			m.wg.Go(func() { watchPDN(ctx, reader, qcom.PDNInfo{}, m.ipv4.Store) })
			select {
			case <-reader.polling:
			case <-ctx.Done():
				t.Fatal("no immediate poll after subscription failure")
			}
			m.stop()
			select {
			case <-reader.exited:
			default:
				t.Fatal("WDS request still in progress after stop")
			}
			if !m.lost() {
				t.Fatal("old monitor retained stale WDS state")
			}
		})
	}
}
