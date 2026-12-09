package modem

import (
	"errors"
	"testing"

	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

func TestModemNetworkInterface(t *testing.T) {
	qmi := ModemPort{PortType: wwanmodem.PortQMI, Device: "/dev/cdc-wdm1"}
	mbim := ModemPort{PortType: wwanmodem.PortMBIM, Device: "/dev/cdc-wdm0"}
	qmiNetwork := ModemPort{PortType: wwanmodem.PortNetwork, Device: "wwan1", ControlPath: qmi.Device}
	mbimNetwork := ModemPort{PortType: wwanmodem.PortNetwork, Device: "wwan0", ControlPath: mbim.Device}
	unassigned := ModemPort{PortType: wwanmodem.PortNetwork, Device: "/dev/wwan2"}
	for _, tt := range []struct {
		name    string
		control ModemPort
		ports   []ModemPort
		want    string
	}{
		{"selects the requested QMI parent", qmi, []ModemPort{mbim, qmi, mbimNetwork, qmiNetwork}, "wwan1"},
		{"selects the requested MBIM parent", mbim, []ModemPort{qmi, mbim, qmiNetwork, mbimNetwork}, "wwan0"},
		{"supports a single unassigned interface", mbim, []ModemPort{mbim, unassigned}, "wwan2"},
		{"rejects an interface owned by a different control port", mbim, []ModemPort{mbim, qmiNetwork}, ""},
		{"rejects an unassigned interface for an unknown control port", mbim, []ModemPort{qmi, unassigned}, ""},
		{"rejects an unassigned interface with mixed control ports", mbim, []ModemPort{mbim, qmi, unassigned}, ""},
		{"rejects a missing interface", qmi, []ModemPort{qmi}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := &Modem{Ports: tt.ports}
			got, err := m.NetworkInterface(tt.control)
			if tt.want == "" {
				if !errors.Is(err, wwan.ErrUnsupported) {
					t.Fatalf("NetworkInterface() error = %v, want ErrUnsupported", err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("NetworkInterface() = (%q, %v), want (%q, nil)", got, err, tt.want)
			}
		})
	}
}

func TestModemNetworkInterfaceQualcomm410UsesFixedPair(t *testing.T) {
	data5 := ModemPort{PortType: wwanmodem.PortQMI, Device: Qualcomm410InternetQMI}
	data6 := ModemPort{PortType: wwanmodem.PortQMI, Device: Qualcomm410IMSQMI}
	m := &Modem{
		deviceInfo: wwanmodem.Device{Bus: wwanmodem.BusPlatform},
		Ports: []ModemPort{
			data6, data5,
			{PortType: wwanmodem.PortNetwork, Device: Qualcomm410IMSInterface, ControlPath: data6.Device},
			{PortType: wwanmodem.PortNetwork, Device: Qualcomm410InternetInterface, ControlPath: data6.Device},
		},
	}
	for _, tt := range []struct {
		port ModemPort
		want string
	}{
		{data5, Qualcomm410InternetInterface},
		{data6, Qualcomm410IMSInterface},
	} {
		if got, err := m.NetworkInterface(tt.port); err != nil || got != tt.want {
			t.Errorf("NetworkInterface(%s) = (%q, %v), want (%q, nil)", tt.port.Device, got, err, tt.want)
		}
	}
}
