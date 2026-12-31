package link

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

// QMAPConfig describes one IP-family packet-data call on a QMAP mux.
type QMAPConfig struct {
	Username       string
	Password       string
	Authentication uint8
	APN            string
	IPPreference   wds.IPFamilyPreference
	ProfileIndex   uint8
	MuxID          uint8
	// OnMuxCreated, when set on the first configuration, requires a new
	// mux. Record its ownership before starting any WDS calls.
	OnMuxCreated func(name string) error
}

// QMAPSession owns one WDS packet-data session on a shared QMI client. Copies
// of a QMAPSession share the same close lifecycle, and Close is idempotent.
type QMAPSession struct {
	state         *qmapSessionState
	InterfaceName string
	Info          qcom.PDNInfo
}

type qmapSessionState struct {
	pdn         *qcom.PDNSession
	closeClient func() error
	closeOnce   sync.Once
	closeErr    error
}

// QMAPSessionResult reports one configuration from OpenQMAPSessions. Exactly
// one of Session and Err is set, and results preserve configuration order.
type QMAPSessionResult struct {
	Session *QMAPSession
	Err     error
}

type qmapClientOwner struct {
	remaining   atomic.Int32
	closeClient func() error
}

// OpenQMAPSessions opens one QMAP session per configuration. Start Network
// requests are dispatched in configuration order after all WDS clients have
// been prepared, matching Qualcomm's dual-stack call sequence. Results preserve
// configuration order and contain exactly one of Session and Err. A returned
// error means preparation failed or no configuration opened successfully;
// individual family failures accompany successful sessions in the result slice.
func OpenQMAPSessions(ctx context.Context, modem *mmodem.Modem, configs []QMAPConfig) ([]QMAPSessionResult, error) {
	profileIndex, err := validateQMAPConfigs(configs)
	if err != nil {
		return nil, err
	}
	client, prepared, err := openPreparedQMAP(ctx, modem, configs[0].MuxID, configs[0].OnMuxCreated)
	if err != nil {
		return nil, err
	}
	pdnConfigs, err := qmapPDNConfigs(ctx, client, prepared.MuxDataPort, configs, profileIndex)
	if err != nil {
		return nil, errors.Join(err, client.Close())
	}
	results, err := client.OpenPDNs(ctx, pdnConfigs)
	if err == nil && len(results) != len(configs) {
		err = fmt.Errorf("open QMAP sessions returned %d results, want %d", len(results), len(configs))
	}
	if err != nil {
		for _, result := range results {
			if result.Session != nil {
				err = errors.Join(err, result.Session.Close())
			}
		}
		return nil, errors.Join(err, client.Close())
	}
	return adoptQMAPSessions(prepared.InterfaceName, configs, results, client.Close)
}

// validateQMAPConfigs resolves the shared profile before opening a QMI client.
func validateQMAPConfigs(configs []QMAPConfig) (uint8, error) {
	if len(configs) == 0 {
		return 0, errors.New("QMAP session configurations are required")
	}
	muxID := configs[0].MuxID
	apn := strings.TrimSpace(configs[0].APN)
	profileIndex := configs[0].ProfileIndex
	var hasIPv4, hasIPv6 bool
	for i, cfg := range configs {
		if cfg.MuxID != muxID {
			return 0, fmt.Errorf("QMAP session %d uses mux ID %d, want %d", i, cfg.MuxID, muxID)
		}
		if !strings.EqualFold(strings.TrimSpace(cfg.APN), apn) {
			return 0, fmt.Errorf("QMAP session %d uses APN %q, want %q", i, strings.TrimSpace(cfg.APN), apn)
		}
		if cfg.ProfileIndex != 0 {
			if profileIndex != 0 && cfg.ProfileIndex != profileIndex {
				return 0, fmt.Errorf("QMAP session %d uses profile %d, want %d", i, cfg.ProfileIndex, profileIndex)
			}
			profileIndex = cfg.ProfileIndex
		}
		switch cfg.IPPreference {
		case wds.IPFamilyPrefIPv4:
			if hasIPv4 {
				return 0, errors.New("QMAP IPv4 session is duplicated")
			}
			hasIPv4 = true
		case wds.IPFamilyPrefIPv6:
			if hasIPv6 {
				return 0, errors.New("QMAP IPv6 session is duplicated")
			}
			hasIPv6 = true
		default:
			return 0, fmt.Errorf("QMAP session %d IP preference is required", i)
		}
	}

	return profileIndex, nil
}

func qmapPDNConfigs(ctx context.Context, client *qcom.Client, port *qcom.WDSMuxDataPort, configs []QMAPConfig, profileIndex uint8) ([]qcom.PDNConfig, error) {
	apn := strings.TrimSpace(configs[0].APN)
	if profileIndex == 0 && apn != "" {
		var profileErr error
		if len(configs) == 2 {
			profileIndex, profileErr = wdsDualStackProfileIndex(ctx, client, apn)
		} else {
			profileIndex, profileErr = wdsProfileIndex(ctx, client, apn, configs[0].IPPreference)
		}
		if profileErr != nil && !errors.Is(profileErr, errWDSProfileNotFound) {
			return nil, fmt.Errorf("find QMAP profile: %w", profileErr)
		}
	}
	pdnConfigs := make([]qcom.PDNConfig, len(configs))
	for i, cfg := range configs {
		pdnConfigs[i] = qcom.PDNConfig{
			Username:       cfg.Username,
			Password:       cfg.Password,
			Authentication: cfg.Authentication,
			APN:            apn,
			IPPreference:   cfg.IPPreference,
			ProfileIndex:   profileIndex,
			MuxDataPort:    port,
		}
	}
	return pdnConfigs, nil
}

// Only successfully opened families keep the shared client alive.
func adoptQMAPSessions(iface string, configs []QMAPConfig, opened []qcom.PDNOpenResult, closeClient func() error) ([]QMAPSessionResult, error) {
	owner := &qmapClientOwner{closeClient: closeClient}
	results := make([]QMAPSessionResult, len(opened))
	for i, result := range opened {
		switch {
		case result.Session != nil && result.Err != nil:
			results[i].Err = errors.Join(
				fmt.Errorf("opened PDN session %d returned both session and error: %w", i, result.Err),
				result.Session.Close(),
			)
		case result.Err != nil:
			results[i].Err = result.Err
		case result.Session == nil:
			results[i].Err = errors.New("opened PDN session is nil")
		default:
			owner.remaining.Add(1)
			results[i].Session = &QMAPSession{
				state:         &qmapSessionState{pdn: result.Session, closeClient: owner.release},
				InterfaceName: iface,
				Info:          result.Session.Info(),
			}
		}
	}
	if owner.remaining.Load() > 0 {
		return results, nil
	}
	var openErr error
	for i, result := range results {
		openErr = errors.Join(openErr, fmt.Errorf("%s: %w", configs[i].IPPreference, result.Err))
	}
	return nil, errors.Join(openErr, closeClient())
}

// WatchStatus reports network indications for this session until canceled.
func (s *QMAPSession) WatchStatus(ctx context.Context) (<-chan qcom.WDSPacketServiceEvent, error) {
	if s.state == nil {
		return nil, errors.New("missing QMAP session")
	}
	return s.state.pdn.WatchStatus(ctx)
}

// Status refreshes WDS state without sending IP traffic.
func (s *QMAPSession) Status(ctx context.Context) (qcom.WDSPacketServiceStatus, error) {
	if s.state == nil {
		return qcom.WDSPacketServiceStatus{}, errors.New("missing QMAP session")
	}
	return s.state.pdn.Status(ctx)
}

// Close stops the packet-data session and releases the shared QMI client after
// the final session closes.
func (s *QMAPSession) Close() error {
	if s == nil || s.state == nil {
		return nil
	}
	state := s.state
	state.closeOnce.Do(func() {
		var pdnErr, clientErr error
		if state.pdn != nil {
			pdnErr = state.pdn.Close()
		}
		if state.closeClient != nil {
			clientErr = state.closeClient()
		}
		state.closeErr = errors.Join(pdnErr, clientErr)
	})
	return state.closeErr
}

// Each session releases once through qmapSessionState.closeOnce. Only the
// final release owns the underlying client's close and its error.
func (o *qmapClientOwner) release() error {
	if o.remaining.Add(-1) == 0 {
		return o.closeClient()
	}
	return nil
}
