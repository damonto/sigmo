package server

import (
	"context"
	"fmt"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/buildinfo"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
	appnetwork "github.com/damonto/sigmo/internal/app/network"
	"github.com/damonto/sigmo/internal/app/router"
	appupdate "github.com/damonto/sigmo/internal/app/update"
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
		Reminders: runtime.Reminders, LPA: runtime.LPAClients, OverviewExtensions: runtime.modemOverview,
	})
	mcpController, mcpKeys, err := configureMCP(runtime, build.Version, modems, networkService)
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
		ESIM:                runtime.ESIM,
		Modems:              modems,
		InternetConnections: runtime.internetConnections,
		Relay:               runtime.Relay,
		Network:             networkService,
		Storage:             runtime.Storage,
		WebPush:             runtime.WebPush,
		Reminders:           runtime.Reminders,
		MessageRoute:        runtime.messageRoute,
		USSDRoute:           runtime.ussdRoute,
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
