package mcpserver

import (
	"testing"

	"github.com/damonto/sigmo/internal/app/connectivity"
	"github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/app/euicc"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
	"github.com/damonto/sigmo/internal/app/network"
	"github.com/damonto/sigmo/internal/pkg/message"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/ussd"
)

func TestRegisterCoreToolsWithSharedServices(t *testing.T) {
	type internetStub struct {
		connectivity.InternetConnections
	}
	cfg := CoreToolsConfig{
		Registry:            new(modem.Registry),
		EUICC:               new(euicc.Service),
		ESIM:                new(esim.Service),
		Modems:              new(appmodem.Service),
		InternetConnections: internetStub{},
		Network:             new(network.Service),
		Messages:            message.New(nil, nil),
		USSD:                ussd.New(nil),
	}
	if err := RegisterCoreTools(NewCatalog(), cfg); err != nil {
		t.Fatalf("register with shared services: %v", err)
	}
}
