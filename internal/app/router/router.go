package router

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"

	"github.com/damonto/sigmo/apps/web"
	"github.com/damonto/sigmo/internal/app/auth"
	"github.com/damonto/sigmo/internal/app/buildinfo"
	appconnectivity "github.com/damonto/sigmo/internal/app/connectivity"
	appesim "github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/app/euicc"
	"github.com/damonto/sigmo/internal/app/feature"
	"github.com/damonto/sigmo/internal/app/forwarder"
	"github.com/damonto/sigmo/internal/app/handler/appinfo"
	hauth "github.com/damonto/sigmo/internal/app/handler/auth"
	"github.com/damonto/sigmo/internal/app/handler/capability"
	hsettings "github.com/damonto/sigmo/internal/app/handler/settings"
	"github.com/damonto/sigmo/internal/app/mcpauth"
	"github.com/damonto/sigmo/internal/app/mcpserver"
	appmiddleware "github.com/damonto/sigmo/internal/app/middleware"
	hmodem "github.com/damonto/sigmo/internal/app/modem"
	"github.com/damonto/sigmo/internal/app/network"
	appupdate "github.com/damonto/sigmo/internal/app/update"
	pinternet "github.com/damonto/sigmo/internal/pkg/internet"
	"github.com/damonto/sigmo/internal/pkg/license"
	"github.com/damonto/sigmo/internal/pkg/lpa"
	pmessage "github.com/damonto/sigmo/internal/pkg/message"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/reminder"
	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/sigmo/internal/pkg/storage"
	pussd "github.com/damonto/sigmo/internal/pkg/ussd"
	"github.com/damonto/sigmo/internal/pkg/webpush"
)

// Extension registers feature routes on the authenticated API group.
type Extension func(*echo.Group, RegisterConfig) error

// RegisterConfig holds the services shared by the API routes.
type RegisterConfig struct {
	// ResourceRoutes is for short-lived capability URLs validated by their owner.
	// Actual requests retain the Access boundary; OPTIONS returns only CORS metadata.
	ResourceRoutes      *echo.Group
	Build               buildinfo.Info
	Store               *settings.Store
	Registry            *modem.Registry
	InternetConnector   *pinternet.Connector
	LPAClients          *lpa.Pool
	EUICC               *euicc.Service
	ESIM                *appesim.Service
	Modems              *hmodem.Service
	InternetConnections appconnectivity.InternetConnections
	Relay               *forwarder.Relay
	Network             *network.Service
	Storage             *storage.Store
	WebPush             *webpush.Client
	Reminders           *reminder.Scheduler
	Messages            *pmessage.Messenger
	USSD                *pussd.Executor
	Features            []feature.Name
	Policy              feature.Policy
	Extensions          []Extension
	MCP                 *mcpserver.Controller
	MCPKeys             *mcpauth.Store
	Updates             *appupdate.Controller
	License             *license.Controller
}

// Register mounts the web client, MCP and the versioned HTTP API.
func Register(e *echo.Echo, deps RegisterConfig) error {
	if deps.Modems == nil {
		return errors.New("configure modem routes: modem service is required")
	}
	if deps.Network == nil {
		return errors.New("configure network routes: network service is required")
	}
	if deps.EUICC == nil || deps.Messages == nil || deps.USSD == nil {
		return errors.New("configure modem routes: eUICC, SMS and USSD services are required")
	}
	e.Use(middleware.StaticWithConfig(middleware.StaticConfig{
		Filesystem: web.Root(),
		Index:      "index.html",
		HTML5:      true,
		Skipper: func(c *echo.Context) bool {
			path := c.Request().URL.Path
			return strings.HasPrefix(path, "/api/") || path == mcpserver.EndpointPath || strings.HasPrefix(path, mcpserver.EndpointPath+"/")
		},
	}))

	authStore, err := auth.NewStore(deps.Storage)
	if err != nil {
		return fmt.Errorf("configure auth store: %w", err)
	}
	if deps.MCP != nil {
		e.Match(
			[]string{http.MethodGet, http.MethodPost, http.MethodDelete},
			mcpserver.EndpointPath,
			echo.WrapHandler(deps.MCP.Handler()),
			appmiddleware.AccessBoundary(authStore, deps.Store),
		)
	}

	v1 := e.Group("/api/v1", appmiddleware.AccessBoundary(authStore, deps.Store))
	deps.ResourceRoutes = e.Group("/api/v1", appmiddleware.ResourceAccessBoundary(authStore, deps.Store))

	appInfoHandler := appinfo.New(deps.Build)
	v1.GET("/app", appInfoHandler.Get)

	capabilityHandler := capability.New(deps.Features, deps.Policy)
	v1.GET("/capabilities", capabilityHandler.List)

	authHandler := hauth.New(deps.Store, authStore)
	v1.GET("/auth/methods", authHandler.Methods)
	v1.POST("/auth/otp/challenges", authHandler.CreateOTPChallenge)
	v1.POST("/auth/sessions", authHandler.CreateSession)
	v1.POST("/auth/session-refreshes", authHandler.RefreshSession)
	v1.POST("/auth/browser-sessions", authHandler.CreateBrowserSession)
	v1.GET("/auth/browser-sessions/:id", authHandler.StartBrowserSession)
	v1.GET("/auth/oidc/callback", authHandler.OIDCCallback)
	authSettings := hsettings.NewAuthHandler(deps.Store, authStore)
	v1.GET("/settings/auth-tests/oidc/:id/browser", authSettings.StartOIDCTest)
	protected := v1.Group("")
	protected.Use(appmiddleware.Auth(authStore, deps.Store), appmiddleware.Locale(deps.Store))
	if deps.License != nil {
		protected.GET("/license", deps.License.GetLicense)
		protected.POST("/license/pairings", deps.License.CreatePairing)
		protected.GET("/license/pairings/:id", deps.License.GetPairing)
	}
	protected.GET("/auth/sessions/current", authHandler.CurrentSession)
	protected.DELETE("/auth/sessions/current", authHandler.DeleteSession)

	deps.registerSettings(protected, authSettings)
	deps.registerModems(protected)
	deps.registerMessages(protected)
	deps.registerNetwork(protected)
	deps.registerSecureElements(protected)
	deps.registerHistory(protected)
	deps.registerESIM(protected)
	deps.registerWebPush(protected)

	for _, extension := range deps.Extensions {
		if err := extension(protected, deps); err != nil {
			return err
		}
	}
	return nil
}
