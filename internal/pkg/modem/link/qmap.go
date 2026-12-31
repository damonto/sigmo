package link

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/common"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

// PreparedQMAP identifies a prepared mux data port and its host interface.
type PreparedQMAP struct {
	MuxDataPort   *qcom.WDSMuxDataPort
	InterfaceName string
}

var errQMAPMuxNotFound = errors.New("QMAP mux is unavailable")
var errModemRequired = errors.New("modem is required")

// IMSQMAPMuxID is the mux reserved for the IMS PDN.
const IMSQMAPMuxID = 2

// PrepareQMAP enables QMAP and creates the requested mux interface without
// opening a packet-data session.
func PrepareQMAP(ctx context.Context, modem *mmodem.Modem, muxID uint8) (PreparedQMAP, error) {
	client, prepared, err := openPreparedQMAP(ctx, modem, muxID, nil)
	if err != nil {
		return PreparedQMAP{}, err
	}
	if err := client.Close(); err != nil {
		slog.Warn("close QMI client after preparing QMAP", "error", err)
	}
	return prepared, nil
}

func openPreparedQMAP(ctx context.Context, modem *mmodem.Modem, muxID uint8, onCreated func(string) error) (*qcom.Client, PreparedQMAP, error) {
	if modem == nil {
		return nil, PreparedQMAP{}, errModemRequired
	}
	if muxID == 0 {
		return nil, PreparedQMAP{}, errors.New("QMAP mux ID is required")
	}
	if muxID > 8 {
		return nil, PreparedQMAP{}, fmt.Errorf("QMAP mux ID %d is outside supported range 1-8", muxID)
	}
	parent, err := qmapParentInterface(modem)
	if err != nil {
		return nil, PreparedQMAP{}, err
	}
	interfaceNumber, err := qmapInterfaceNumber(parent)
	if err != nil {
		return nil, PreparedQMAP{}, err
	}
	client, err := modem.OpenQMIClient(ctx, 0)
	if err != nil {
		return nil, PreparedQMAP{}, err
	}
	if err := ensureQMAP(ctx, client); err != nil {
		return nil, PreparedQMAP{}, errors.Join(fmt.Errorf("enable QMAP: %w", err), client.Close())
	}
	interfaceName, created, err := ensureQMIMux(parent, muxID)
	if err != nil {
		return nil, PreparedQMAP{}, errors.Join(err, client.Close(), removeNewQMAPMux(parent, muxID, created))
	}
	if onCreated != nil {
		if !created {
			return nil, PreparedQMAP{}, errors.Join(fmt.Errorf("QMAP mux %d is busy", muxID), client.Close())
		}
		if err := onCreated(interfaceName); err != nil {
			return nil, PreparedQMAP{}, errors.Join(err, client.Close(), removeNewQMAPMux(parent, muxID, created))
		}
	}
	if err := netlink.SetUp(parent); err != nil {
		return nil, PreparedQMAP{}, errors.Join(
			fmt.Errorf("set QMAP parent up: %w", err), client.Close(), removeNewQMAPMux(parent, muxID, created),
		)
	}
	return client, PreparedQMAP{
		MuxDataPort: &qcom.WDSMuxDataPort{
			Endpoint: &wds.DataEpIDType{EpType: common.DataEpTypeHsusb, IfaceID: interfaceNumber},
			MuxID:    muxID,
		},
		InterfaceName: interfaceName,
	}, nil
}
