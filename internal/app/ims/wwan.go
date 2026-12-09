package ims

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/damonto/ims-go/lte"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	wwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
	"github.com/damonto/wwan-go/at"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
	usim "github.com/damonto/wwan-go/sim"
	usimcard "github.com/damonto/wwan-go/sim/card"
)

type volteWWANConfig struct {
	muxDataPort       *qcom.WDSMuxDataPort
	legacyMuxDataPort qcom.WDSSIOPort
	interfaceName     string
	profileIndex      uint8
	dedicatedQMI      bool
}

func openWiFiCallingWWAN(ctx context.Context, modem *mmodem.Modem) (usimcard.Reader, error) {
	return openWiFiCallingWWANWith(ctx, modem, openDeviceWWAN, openATWWAN)
}

type deviceWWANOpener func(context.Context, *mmodem.Modem) (usimcard.Reader, error)
type atWWANOpener func(context.Context, mmodem.ModemPort) (usimcard.Reader, error)

func openWiFiCallingWWANWith(ctx context.Context, modem *mmodem.Modem, openDevice deviceWWANOpener, openAT atWWANOpener) (usimcard.Reader, error) {
	var result error
	reader, err := openDevice(ctx, modem)
	if err == nil {
		return reader, nil
	}
	if !errors.Is(err, wwan.ErrUnsupported) {
		result = errors.Join(result, fmt.Errorf("open modem WWAN: %w", err))
	}

	for _, port := range atReaderPorts(modem) {
		reader, err := openAT(ctx, port)
		if err == nil {
			return reader, nil
		}
		result = errors.Join(result, fmt.Errorf("open AT WWAN on %s: %w", port.Device, err))
	}
	if result == nil {
		return nil, errors.New("Wi-Fi Calling requires modem device or AT modem port")
	}
	return nil, result
}

func atReaderPorts(modem *mmodem.Modem) []mmodem.ModemPort {
	if modem == nil {
		return nil
	}
	var ports []mmodem.ModemPort
	add := func(port mmodem.ModemPort) {
		device := port.Device
		device = strings.TrimSpace(device)
		if device == "" || port.PortType != wwanmodem.PortAT {
			return
		}
		for _, candidate := range ports {
			if candidate.Device == device {
				return
			}
		}
		port.Device = device
		ports = append(ports, port)
	}

	for _, port := range modem.Ports {
		if port.Device == modem.PrimaryPort {
			add(port)
			break
		}
	}
	for _, port := range modem.Ports {
		if port.PortType == wwanmodem.PortAT {
			add(port)
		}
	}
	return ports
}

func openDeviceWWAN(ctx context.Context, modem *mmodem.Modem) (usimcard.Reader, error) {
	device, err := mmodem.OpenDevice(modem)
	if err != nil {
		return nil, err
	}
	return device.USIM(ctx)
}

func openVoLTEWWAN(ctx context.Context, modem *mmodem.Modem, cfg volteWWANConfig) (usimcard.Reader, lte.IMSPDNProvider, error) {
	endpoint, err := voLTEEndpoint(modem)
	if err != nil {
		return nil, nil, err
	}
	switch endpoint.Port.PortType {
	case wwanmodem.PortQMI:
		return openQMIWWAN(ctx, modem, endpoint.SIMSlot, cfg)
	case wwanmodem.PortMBIM:
		interfaceName, err := modem.NetworkInterface(endpoint.Port)
		if err != nil {
			return nil, nil, fmt.Errorf("select MBIM IMS network interface: %w", err)
		}
		client, err := modem.OpenMBIMClient(ctx, endpoint.SIMSlot)
		if err != nil {
			return nil, nil, fmt.Errorf("open MBIM transport: %w", err)
		}
		reader, err := usim.NewMBIM(client)
		if err != nil {
			return nil, nil, errors.Join(err, client.Close())
		}
		return reader, &mbimIMSPDN{modem: modem, network: newPDNNetwork(interfaceName, true)}, nil
	default:
		return nil, nil, ErrUnavailable
	}
}

func openQMIWWAN(ctx context.Context, modem *mmodem.Modem, slot uint8, cfg volteWWANConfig) (usimcard.Reader, lte.IMSPDNProvider, error) {
	client, err := openVoLTEQMIClient(ctx, modem, slot, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("open QMI IMS client: %w", err)
	}
	if err := client.ActivateSlot(ctx); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("activate QMI SIM slot: %w", err), client.Close())
	}

	var network *pdnNetwork
	if cfg.dedicatedQMI {
		if err := ensureVoLTEQMIDataFormat(ctx, client); err != nil {
			return nil, nil, errors.Join(fmt.Errorf("set dedicated QMI raw IP: %w", err), client.Close())
		}
		network = newDedicatedPDNNetwork(mmodem.Qualcomm410IMSInterface)
	} else {
		network = newPDNNetwork(cfg.interfaceName, false)
	}
	reader, err := usim.NewQCOM(client)
	if err != nil {
		return nil, nil, errors.Join(err, client.Close())
	}
	return reader, &qcomIMSPDN{
		client:  client,
		network: network,
		config: qcom.IMSPDNConfig{
			ProfileIndex:      cfg.profileIndex,
			MuxDataPort:       cloneIMSMuxDataPort(cfg.muxDataPort),
			LegacyMuxDataPort: cfg.legacyMuxDataPort,
		},
	}, nil
}

func openVoLTEQMIClient(ctx context.Context, modem *mmodem.Modem, slot uint8, cfg volteWWANConfig) (*qcom.Client, error) {
	hasQMAP := cfg.muxDataPort != nil
	hasLegacy := cfg.legacyMuxDataPort != 0
	switch {
	case cfg.dedicatedQMI && (hasQMAP || hasLegacy):
		return nil, errors.New("dedicated QMI cannot bind a data port")
	case cfg.dedicatedQMI:
		if err := mmodem.ValidateQualcomm410ModemLayout(modem); err != nil {
			return nil, fmt.Errorf("validate Qualcomm 410 layout: %w", err)
		}
		return wwan.OpenQMIClient(ctx, wwan.QMIClientConfig{Device: mmodem.Qualcomm410IMSQMI, Slot: slot})
	case hasQMAP && hasLegacy:
		return nil, errors.New("QMAP and legacy BAM-DMUX data ports are mutually exclusive")
	case !hasQMAP && !hasLegacy:
		return nil, errors.New("QMI VoLTE data path is required")
	default:
		return modem.OpenQMIClient(ctx, slot)
	}
}

func ensureVoLTEQMIDataFormat(ctx context.Context, client *qcom.Client) error {
	format, err := client.WDADataFormat(ctx)
	if err == nil && format.LinkLayerProtocolKnown && format.LinkLayerProtocol == qcom.WDALinkLayerRawIP {
		return nil
	}
	if err := client.SetWDALinkLayerProtocol(ctx, qcom.WDALinkLayerRawIP); err != nil {
		format, readErr := client.WDADataFormat(ctx)
		if readErr == nil && format.LinkLayerProtocolKnown && format.LinkLayerProtocol == qcom.WDALinkLayerRawIP {
			return nil
		}
		return err
	}
	return nil
}

func isIMSCallAlreadyPresent(err error) bool {
	var startErr *qcom.WDSStartNetworkError
	return errors.As(err, &startErr) &&
		startErr.HasVerboseCallEndReason &&
		startErr.VerboseCallEndReason.Type == qcom.WDSVerboseCallEndReasonTypeInternal &&
		startErr.VerboseCallEndReason.Reason == qcom.WDSVerboseCallEndReasonInternalCallAlreadyPresent
}

func voLTEEndpoint(modem *mmodem.Modem) (mmodem.DeviceEndpoint, error) {
	endpoint, err := mmodem.ResolveDeviceEndpoint(modem)
	if errors.Is(err, wwan.ErrUnsupported) {
		return mmodem.DeviceEndpoint{}, ErrUnavailable
	}
	return endpoint, err
}

func voLTEPort(modem *mmodem.Modem) (mmodem.ModemPort, error) {
	port, err := mmodem.ResolveControlPort(modem)
	if errors.Is(err, wwan.ErrUnsupported) {
		return mmodem.ModemPort{}, ErrUnavailable
	}
	return port, err
}

func openATWWAN(_ context.Context, port mmodem.ModemPort) (usimcard.Reader, error) {
	tx, err := at.Open(port.Device, 0)
	if err != nil {
		return nil, err
	}
	reader, err := usim.NewReader(tx)
	if err != nil {
		return nil, errors.Join(err, tx.Close())
	}
	return reader, nil
}
