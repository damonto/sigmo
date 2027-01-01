package server

import (
	"fmt"

	"github.com/damonto/sigmo/internal/app/mcpauth"
	"github.com/damonto/sigmo/internal/app/mcpserver"
)

func configureMCP(runtime *Runtime, version string, core mcpserver.CoreToolsConfig) (*mcpserver.Controller, *mcpauth.Store, error) {
	mcpKeys, err := mcpauth.NewStore(runtime.Storage)
	if err != nil {
		return nil, nil, fmt.Errorf("configure MCP API keys: %w", err)
	}
	mcpCatalog := mcpserver.NewCatalog()
	mcpCatalog.SetFeaturePolicy(runtime.Policy)
	if err := mcpserver.RegisterCoreTools(mcpCatalog, core); err != nil {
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
