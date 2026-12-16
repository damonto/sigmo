package router

import (
	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/handler/mcpadmin"
	hnativepush "github.com/damonto/sigmo/internal/app/handler/nativepush"
	hsettings "github.com/damonto/sigmo/internal/app/handler/settings"
	hupdate "github.com/damonto/sigmo/internal/app/handler/update"
	hwebpush "github.com/damonto/sigmo/internal/app/handler/webpush"
)

func (deps *RegisterConfig) registerSettings(protected *echo.Group, authSettings *hsettings.AuthHandler) {
	subscriptions := hnativepush.New(deps.Storage)
	protected.GET("/push-subscriptions", subscriptions.List)
	protected.POST("/push-subscriptions", subscriptions.Register)

	settingsReader := hsettings.NewReader(deps.Store)
	proxySettings := hsettings.NewProxyHandler(deps.Store, deps.InternetConnector)
	notificationSettings := hsettings.NewNotificationHandler(deps.Store, deps.Relay)
	protected.GET("/settings", settingsReader.Get)
	protected.POST("/settings/auth-tests", authSettings.TestAuth)
	protected.POST("/settings/auth-tests/oidc", authSettings.CreateOIDCTest)
	protected.GET("/settings/auth-tests/oidc/:id", authSettings.GetOIDCTest)
	protected.POST("/settings/auth-tests/cloudflare-access", authSettings.TestCloudflareAccess)
	protected.PUT("/settings/auth", authSettings.UpdateAuth)
	protected.PUT("/settings/proxy", proxySettings.UpdateProxy)
	protected.POST("/settings/channels", notificationSettings.CreateNotificationChannel)
	protected.PUT("/settings/channels/:id", notificationSettings.UpdateNotificationChannel)
	protected.PATCH("/settings/channels/:id", notificationSettings.SetNotificationChannelEnabled)
	protected.DELETE("/settings/channels/:id", notificationSettings.DeleteNotificationChannel)
	protected.PUT("/settings/notifications", notificationSettings.UpdateNotifications)

	if deps.Updates != nil {
		h := hupdate.New(deps.Updates)
		protected.GET("/settings/updates", h.GetSettings)
		protected.PUT("/settings/updates", h.UpdateSettings)
		protected.POST("/update-checks", h.CreateCheck)
		protected.POST("/update-installations", h.CreateInstallation)
		protected.GET("/update-installations/current", h.CurrentInstallation)
	}

	if deps.MCP != nil && deps.MCPKeys != nil {
		h := mcpadmin.New(mcpadmin.Config{Settings: deps.Store, Keys: deps.MCPKeys, Storage: deps.Storage, Controller: deps.MCP})
		protected.GET("/settings/mcp", h.GetSettings)
		protected.PUT("/settings/mcp", h.UpdateSettings)
		protected.GET("/settings/mcp/api-keys", h.ListAPIKeys)
		protected.POST("/settings/mcp/api-keys", h.CreateAPIKey)
		protected.DELETE("/settings/mcp/api-keys/:id", h.RevokeAPIKey)
		protected.GET("/settings/mcp/audit-events", h.ListAuditEvents)
		protected.GET("/settings/mcp/skills/sigmo-control", h.DownloadSkill)
	}
}

func (deps *RegisterConfig) registerWebPush(protected *echo.Group) {
	h := hwebpush.New(deps.WebPush)
	protected.GET("/web-push", h.Get)
	protected.PUT("/web-push", h.Update)
	protected.POST("/web-push/subscriptions", h.Register)
	protected.PATCH("/web-push/subscriptions/:subscriptionId", h.Rename)
	protected.DELETE("/web-push/subscriptions/:subscriptionId", h.Delete)
}
