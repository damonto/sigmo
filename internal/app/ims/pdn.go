package ims

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/damonto/ims-go/lte"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/wwan-go/mbim"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

type qcomIMSPDN struct {
	client  *qcom.Client
	network *pdnNetwork
	config  qcom.IMSPDNConfig
}

func (p *qcomIMSPDN) OpenIMSPDN(ctx context.Context, req lte.PDNRequest) (lte.PDNSession, error) {
	cfg := p.config
	cfg.APN = req.APN
	switch lte.PDNType(req.PDNType) {
	case lte.PDNTypeIPv4:
		cfg.IPPreference = wds.IPFamilyPrefIPv4
	case lte.PDNTypeIPv6:
		cfg.IPPreference = wds.IPFamilyPrefIPv6
	case lte.PDNTypeIPv4v6:
		// Let WDS negotiate the family and retry on a network restriction.
		cfg.IPPreference = qcom.WDSIPPreferenceDefault
	default:
		return nil, fmt.Errorf("open QMI IMS PDN: unsupported PDN type %q", req.PDNType)
	}
	session, err := p.client.OpenIMSPDN(ctx, cfg)
	if err != nil {
		return nil, err
	}
	info := session.Info()
	return configureIMSPDNSession(ctx, p.network, session, imsPDNInfo{
		PDN: lte.PDNInfo{
			LocalIPv4:     info.LocalIPv4,
			LocalIPv6:     info.LocalIPv6,
			PCSCFIPs:      info.PCSCFIPs,
			VoPSKnown:     info.VoPSKnown,
			VoPSSupported: info.VoPSSupported,
		},
		IPv4Gateway: info.IPv4Gateway,
		IPv6Gateway: info.IPv6Gateway,
	})
}

func cloneIMSMuxDataPort(port *qcom.WDSMuxDataPort) *qcom.WDSMuxDataPort {
	if port == nil {
		return nil
	}
	cloned := *port
	if port.Endpoint != nil {
		endpoint := *port.Endpoint
		cloned.Endpoint = &endpoint
	}
	return &cloned
}

type mbimIMSPDN struct {
	modem   *mmodem.Modem
	network *pdnNetwork
}

func (p *mbimIMSPDN) OpenIMSPDN(ctx context.Context, req lte.PDNRequest) (lte.PDNSession, error) {
	cfg := mbim.IMSPDNConfig{APN: req.APN}
	switch lte.PDNType(req.PDNType) {
	case lte.PDNTypeIPv4:
		cfg.IPType = mbim.ContextIPTypeIPv4
	case lte.PDNTypeIPv6:
		cfg.IPType = mbim.ContextIPTypeIPv6
	case lte.PDNTypeIPv4v6:
		cfg.IPType = mbim.ContextIPTypeIPv4v6
	default:
		return nil, fmt.Errorf("open MBIM IMS PDN: unsupported PDN type %q", req.PDNType)
	}
	session, err := p.modem.OpenMBIMIMSPDN(ctx, cfg)
	if err != nil {
		return nil, err
	}
	info := session.Info()
	return configureIMSPDNSession(ctx, p.network, session, imsPDNInfo{
		PDN: lte.PDNInfo{
			LocalIPv4:     info.LocalIPv4,
			LocalIPv6:     info.LocalIPv6,
			PCSCFIPs:      info.PCSCFIPs,
			VoPSKnown:     info.VoPSKnown,
			VoPSSupported: info.VoPSSupported,
		},
		SessionID: uint32(info.SessionID),
	})
}

type imsPDNInfo struct {
	PDN         lte.PDNInfo
	SessionID   uint32
	IPv4Gateway net.IP
	IPv6Gateway net.IP
}

type imsPDNSession struct {
	network   *pdnNetwork
	modem     io.Closer
	info      lte.PDNInfo
	closeOnce sync.Once
	closeErr  error
}

func configureIMSPDNSession(ctx context.Context, network *pdnNetwork, modem io.Closer, info imsPDNInfo) (lte.PDNSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, modem.Close())
	}
	session := &imsPDNSession{network: network, modem: modem}
	name, err := network.Replace(ctx, info)
	if err != nil {
		return nil, errors.Join(err, session.Close())
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, session.Close())
	}
	info.PDN.InterfaceName = name
	session.info = info.PDN
	return session, nil
}

func (s *imsPDNSession) Info() lte.PDNInfo {
	return s.info.Clone()
}

func (s *imsPDNSession) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = errors.Join(s.network.Close(), s.modem.Close())
	})
	return s.closeErr
}
