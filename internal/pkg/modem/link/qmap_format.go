package link

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/common"
	"github.com/damonto/wwan-go/qcom/idl/wda"
)

type wdaDataFormatter interface {
	getFormat(context.Context, *wda.DataEpIDType) (*wda.GetDataFormatResponse, error)
	setFormat(context.Context, *wda.SetDataFormatRequest) error
}

type wdaClient struct{ client *qcom.Client }

func (c wdaClient) getFormat(ctx context.Context, endpoint *wda.DataEpIDType) (*wda.GetDataFormatResponse, error) {
	return qcom.Call(ctx, c.client, &wda.GetDataFormatRequest{EpID: endpoint})
}

func (c wdaClient) setFormat(ctx context.Context, request *wda.SetDataFormatRequest) error {
	_, err := qcom.Call(ctx, c.client, request)
	return err
}

// QMAPParentState identifies the changes a temporary QMAP user must undo.
type QMAPParentState struct {
	WasDown      bool
	RestoreLayer wda.LinkLayerProtocol
}

// ReadQMAPParentState preserves an existing QMAP configuration and the
// parent link's administrative state across dual dial and process restarts.
func ReadQMAPParentState(ctx context.Context, m *mmodem.Modem, parent string) (state QMAPParentState, err error) {
	iface, err := net.InterfaceByName(parent)
	if err != nil {
		return state, err
	}
	state.WasDown = iface.Flags&net.FlagUp == 0
	client, err := m.OpenQMIClient(ctx, 0)
	if err != nil {
		return state, err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	w := wdaClient{client}
	format, err := w.getFormat(ctx, nil)
	if errors.Is(err, qcom.QMIErrorMissingArgument) {
		number, numberErr := qmapInterfaceNumber(parent)
		if numberErr != nil {
			return state, numberErr
		}
		format, err = w.getFormat(ctx, &wda.DataEpIDType{EpType: common.DataEpTypeHsusb, IfaceID: number})
	}
	if errors.Is(err, qcom.QMIErrorInternal) {
		// Some firmware cannot read its already-active QMAP format.
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if !isQMAP(format) {
		if format.LinkProt == nil || !isNonQMAP(format, *format.LinkProt) {
			return state, errors.New("unsupported existing QMI data format")
		}
		state.RestoreLayer = *format.LinkProt
	}
	return state, nil
}

// RestoreUnusedQMAP only undoes the changes made for an exclusive session.
// Other mux users (including IMS) still require the shared data format.
func RestoreUnusedQMAP(ctx context.Context, m *mmodem.Modem, state QMAPParentState) (err error) {
	parent, err := qmapParentInterface(m)
	if err != nil {
		return err
	}
	ids, err := qmapMuxIDs(parent)
	if err != nil || len(ids) > 0 {
		return err
	}
	if state.WasDown {
		if err := netlink.SetDown(parent); err != nil {
			return err
		}
	}
	if state.RestoreLayer == 0 {
		return nil
	}
	client, err := m.OpenQMIClient(ctx, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	number, err := qmapInterfaceNumber(parent)
	if err != nil {
		return err
	}
	return restoreNonQMAPWDADataFormat(ctx, wdaClient{client}, state.RestoreLayer, &wda.DataEpIDType{EpType: common.DataEpTypeHsusb, IfaceID: number})
}

// RestoreNonQMAPDataFormat disables QMAP aggregation and restores the host
// interface link-layer mode expected by a normal bearer.
func RestoreNonQMAPDataFormat(ctx context.Context, modem *mmodem.Modem) error {
	if modem == nil {
		return errModemRequired
	}
	parent, err := qmapParentInterface(modem)
	if err != nil {
		return err
	}
	linkLayer, rawIPSupported, err := nonQMAPLinkLayer(parent)
	if err != nil {
		return err
	}
	client, err := modem.OpenQMIClient(ctx, 0)
	if err != nil {
		return err
	}
	defer func() {
		if err := client.Close(); err != nil {
			slog.Warn("close QMI client after restoring data format", "interface", parent, "error", err)
		}
	}()

	if err := netlink.SetDown(parent); err != nil {
		return fmt.Errorf("set non-QMAP interface down: %w", err)
	}
	var endpoint *wda.DataEpIDType
	interfaceNumber, endpointErr := qmapInterfaceNumber(parent)
	if endpointErr == nil {
		endpoint = &wda.DataEpIDType{EpType: common.DataEpTypeHsusb, IfaceID: interfaceNumber}
	}
	if err := restoreNonQMAPWDADataFormat(ctx, wdaClient{client}, linkLayer, endpoint); err != nil {
		if endpoint == nil && errors.Is(err, qcom.QMIErrorMissingArgument) {
			return errors.Join(err, fmt.Errorf("resolve WDA endpoint: %w", endpointErr))
		}
		return err
	}
	if rawIPSupported {
		if err := syncNonQMAPHostDataFormat(filepath.Join("/sys/class/net", parent, "qmi"), linkLayer); err != nil {
			return err
		}
	}
	return nil
}

func restoreNonQMAPWDADataFormat(ctx context.Context, client wdaDataFormatter, linkLayer wda.LinkLayerProtocol, endpoint *wda.DataEpIDType) error {
	format, err := client.getFormat(ctx, nil)
	var usedEndpoint *wda.DataEpIDType
	if errors.Is(err, qcom.QMIErrorMissingArgument) && endpoint != nil {
		usedEndpoint = endpoint
		format, err = client.getFormat(ctx, usedEndpoint)
	}
	if err != nil {
		return fmt.Errorf("query QMI WDA data format: %w", err)
	}
	if isNonQMAP(format, linkLayer) {
		return nil
	}

	config := &wda.SetDataFormatRequest{
		LinkProt:                  &linkLayer,
		UlDataAggregationProtocol: new(wda.UlDataAggDisabled),
		DlDataAggregationProtocol: new(wda.DlDataAggDisabled),
		EpID:                      usedEndpoint,
	}
	err = client.setFormat(ctx, config)
	if errors.Is(err, qcom.QMIErrorMissingArgument) && usedEndpoint == nil && endpoint != nil {
		usedEndpoint = endpoint
		config.EpID = usedEndpoint
		err = client.setFormat(ctx, config)
	}
	if err != nil {
		current, getErr := client.getFormat(ctx, usedEndpoint)
		if getErr == nil && isNonQMAP(current, linkLayer) {
			return nil
		}
		return fmt.Errorf("set QMI WDA data format: %w", err)
	}

	format, err = client.getFormat(ctx, usedEndpoint)
	if err != nil {
		return fmt.Errorf("verify QMI WDA data format: %w", err)
	}
	if !isNonQMAP(format, linkLayer) {
		return errors.New("QMI WDA data format did not switch to non-QMAP mode")
	}
	return nil
}

func nonQMAPLinkLayer(parent string) (wda.LinkLayerProtocol, bool, error) {
	rawIP, err := os.ReadFile(filepath.Join("/sys/class/net", parent, "qmi", "raw_ip"))
	if err == nil {
		linkLayer, err := nonQMAPLinkLayerForRawIP(string(rawIP))
		return linkLayer, true, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return 0, false, fmt.Errorf("read QMI raw IP mode: %w", err)
	}
	interfaceState, err := net.InterfaceByName(parent)
	if err != nil {
		return 0, false, fmt.Errorf("find non-QMAP interface: %w", err)
	}
	return nonQMAPLinkLayerForFlags(interfaceState.Flags), false, nil
}

func nonQMAPLinkLayerForRawIP(rawIP string) (wda.LinkLayerProtocol, error) {
	switch strings.ToUpper(strings.TrimSpace(rawIP)) {
	case "Y", "N":
		// The sysfs capability means qmi_wwan supports raw IP. Its current
		// value is state, not the preferred format for the next bearer.
		return wda.LinkLayerIPMode, nil
	default:
		return 0, fmt.Errorf("unexpected QMI raw IP mode %q", strings.TrimSpace(rawIP))
	}
}

func nonQMAPLinkLayerForFlags(flags net.Flags) wda.LinkLayerProtocol {
	if flags&net.FlagPointToPoint != 0 {
		return wda.LinkLayerIPMode
	}
	return wda.LinkLayerEthernetMode
}

func syncNonQMAPHostDataFormat(qmiDir string, linkLayer wda.LinkLayerProtocol) error {
	if err := writeOptionalQMIDataFormat(filepath.Join(qmiDir, "pass_through"), "N"); err != nil {
		return fmt.Errorf("disable QMI pass-through mode: %w", err)
	}
	rawIP := "N"
	if linkLayer == wda.LinkLayerIPMode {
		rawIP = "Y"
	}
	rawIPPath := filepath.Join(qmiDir, "raw_ip")
	if err := os.WriteFile(rawIPPath, []byte(rawIP), 0); err != nil {
		return fmt.Errorf("set QMI raw IP mode to %s: %w", rawIP, err)
	}
	current, err := os.ReadFile(rawIPPath)
	if err != nil {
		return fmt.Errorf("verify QMI raw IP mode: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(string(current)), rawIP) {
		return fmt.Errorf("QMI raw IP mode is %q, want %s", strings.TrimSpace(string(current)), rawIP)
	}
	return nil
}

func writeOptionalQMIDataFormat(path, value string) error {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.WriteFile(path, []byte(value), 0)
}

func isNonQMAP(format *wda.GetDataFormatResponse, linkLayer wda.LinkLayerProtocol) bool {
	return format.LinkProt != nil && *format.LinkProt == linkLayer &&
		format.UlDataAggregationProtocol != nil && *format.UlDataAggregationProtocol == wda.UlDataAggDisabled &&
		format.DlDataAggregationProtocol != nil && *format.DlDataAggregationProtocol == wda.DlDataAggDisabled
}

func ensureQMAP(ctx context.Context, client *qcom.Client) error {
	wdaPort := wdaClient{client}
	format, err := wdaPort.getFormat(ctx, nil)
	if err == nil && isQMAP(format) {
		return nil
	}
	err = wdaPort.setFormat(ctx, &wda.SetDataFormatRequest{
		LinkProt:                  new(wda.LinkLayerIPMode),
		UlDataAggregationProtocol: new(wda.UlDataAggQmapEnabled),
		DlDataAggregationProtocol: new(wda.DlDataAggQmapEnabled),
	})
	if err != nil {
		format, getErr := wdaPort.getFormat(ctx, nil)
		if getErr == nil && isQMAP(format) {
			return nil
		}
		// Some Qualcomm firmware keeps QMAP active while WDA starts returning
		// Internal for every new service client. Binding a WDS client to an
		// existing mux remains valid, so let that operation be authoritative.
		if errors.Is(err, qcom.QMIErrorInternal) {
			return nil
		}
	}
	return err
}

func isQMAP(format *wda.GetDataFormatResponse) bool {
	return format.UlDataAggregationProtocol != nil && *format.UlDataAggregationProtocol == wda.UlDataAggQmapEnabled &&
		format.DlDataAggregationProtocol != nil && *format.DlDataAggregationProtocol == wda.DlDataAggQmapEnabled
}
