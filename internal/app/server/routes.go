package server

import (
	"context"
	"fmt"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/buildinfo"
	"github.com/damonto/sigmo/internal/app/euicc"
	"github.com/damonto/sigmo/internal/app/mcpserver"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
	appnetwork "github.com/damonto/sigmo/internal/app/network"
	"github.com/damonto/sigmo/internal/app/router"
	appupdate "github.com/damonto/sigmo/internal/app/update"
	"github.com/damonto/sigmo/internal/pkg/message"
	"github.com/damonto/sigmo/internal/pkg/ussd"
)

func configureRoutes(server *echo.Echo, runtime *Runtime, build buildinfo.Info, updateController *appupdate.Controller, cleanups *cleanupStack) error {
	networkService, err := appnetwork.New(appnetwork.Config{
		Registry:              runtime.Registry,
		Preferences:           runtime.NetworkPreferences,
		Store:                 runtime.Storage,
		AirplaneModeLifecycle: runtime.airplaneModeLifecycle,
	})
	if err != nil {
		return fmt.Errorf("configure network service: %w", err)
	}
	cleanups.Add(func(context.Context) error {
		networkService.Close()
		return nil
	})
	modems := appmodem.New(appmodem.Config{
		Store: runtime.Store, Storage: runtime.Storage, Registry: runtime.Registry, Internet: runtime.InternetConnector,
		OverviewExtensions: runtime.modemOverview,
	})
	secureElements := euicc.New(runtime.Registry, runtime.LPAClients)
	messenger := message.New(runtime.Storage, runtime.messageRoute)
	executor := ussd.New(runtime.ussdRoute)
	mcpController, mcpKeys, err := configureMCP(runtime, build.Version, mcpserver.CoreToolsConfig{
		Registry:            runtime.Registry,
		EUICC:               secureElements,
		ESIM:                runtime.ESIM,
		Modems:              modems,
		InternetConnections: runtime.internetConnections,
		Network:             networkService,
		Messages:            messenger,
		USSD:                executor,
	})
	if err != nil {
		return err
	}
	cleanups.Add(func(context.Context) error {
		mcpController.Close()
		return nil
	})
	if err := router.Register(server, router.RegisterConfig{
		Build:               build,
		Store:               runtime.Store,
		Registry:            runtime.Registry,
		InternetConnector:   runtime.InternetConnector,
		LPAClients:          runtime.LPAClients,
		EUICC:               secureElements,
		ESIM:                runtime.ESIM,
		Modems:              modems,
		InternetConnections: runtime.internetConnections,
		Relay:               runtime.Relay,
		Network:             networkService,
		Storage:             runtime.Storage,
		WebPush:             runtime.WebPush,
		Reminders:           runtime.Reminders,
		Messages:            messenger,
		USSD:                executor,
		Features:            runtime.features,
		Policy:              runtime.Policy,
		Extensions:          runtime.routes,
		MCP:                 mcpController,
		MCPKeys:             mcpKeys,
		Updates:             updateController,
		License:             runtime.License,
	}); err != nil {
		return fmt.Errorf("configure router: %w", err)
	}
	return nil
}
