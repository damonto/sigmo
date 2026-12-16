package server

import (
	"fmt"

	"github.com/damonto/sigmo/internal/app/mcpauth"
	"github.com/damonto/sigmo/internal/app/mcpserver"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
	appnetwork "github.com/damonto/sigmo/internal/app/network"
)

func configureMCP(runtime *Runtime, version string, modems *appmodem.Service, networkService *appnetwork.Service) (*mcpserver.Controller, *mcpauth.Store, error) {
	mcpKeys, err := mcpauth.NewStore(runtime.Storage)
	if err != nil {
		return nil, nil, fmt.Errorf("configure MCP API keys: %w", err)
	}
	mcpCatalog := mcpserver.NewCatalog()
	mcpCatalog.SetFeaturePolicy(runtime.Policy)
	if err := mcpserver.RegisterCoreTools(mcpCatalog, mcpserver.CoreToolsConfig{
		Registry:            runtime.Registry,
		LPAClients:          runtime.LPAClients,
		ESIM:                runtime.ESIM,
		Modems:              modems,
		InternetConnections: runtime.internetConnections,
		Network:             networkService,
		Storage:             runtime.Storage,
		MessageRoute:        runtime.messageRoute,
		USSDRoute:           runtime.ussdRoute,
	}); err != nil {
		return nil, nil, fmt.Errorf("configure MCP core tools: %w", err)
	}
	for _, extension := range runtime.mcpTools {
		if err := extension(mcpCatalog); err != nil {
			return nil, nil, fmt.Errorf("configure MCP extension: %w", err)
		}
	}
	mcpController, err := mcpserver.New(mcpserver.Config{
		BuildVersion: version,
		Settings:     runtime.Store,
		Keys:         mcpKeys,
		Storage:      runtime.Storage,
		Catalog:      mcpCatalog,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("configure MCP server: %w", err)
	}
	return mcpController, mcpKeys, nil
}
