package router

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/call"
	"github.com/damonto/sigmo/internal/app/esimtransfer"
	"github.com/damonto/sigmo/internal/app/feature"
	"github.com/damonto/sigmo/internal/app/ims"
	appmiddleware "github.com/damonto/sigmo/internal/app/middleware"
	"github.com/damonto/sigmo/internal/app/websheet"
)

// IMSRoutes registers licensed IMS settings and carrier interaction endpoints.
func IMSRoutes(connectivity *ims.Connectivity) Extension {
	return func(group *echo.Group, deps RegisterConfig) error {
		licensed := group.Group("", appmiddleware.RequireFeature(deps.Policy, feature.WiFiCalling))
		h := ims.NewHandler(deps.Registry, connectivity)
		licensed.GET("/modems/:id/ussd/incoming", h.IncomingUSSD)
		licensed.POST("/modems/:id/ussd/incoming/:prompt/replies", h.RespondUSSD)
		licensed.GET("/wifi-calling/proxies", h.ListWiFiProxies)
		licensed.POST("/wifi-calling/proxies", h.CreateWiFiProxy)
		licensed.PUT("/wifi-calling/proxies/:proxyId", h.UpdateWiFiProxy)
		licensed.POST("/modems/:id/wifi-calling/connectivity-checks", h.CheckWiFiProxy)
		licensed.GET("/modems/:id/wifi-calling/settings", h.WiFiCallingSettings)
		licensed.PUT("/modems/:id/wifi-calling/settings", h.UpdateWiFiCallingSettings)
		licensed.POST("/modems/:id/wifi-calling/sessions", h.CreateWiFiCallingSession)
		licensed.DELETE("/modems/:id/wifi-calling/sessions/current", h.DeleteWiFiCallingSession)
		licensed.POST("/modems/:id/wifi-calling/websheets", h.CreateWiFiCallingWebsheet)
		licensed.POST("/modems/:id/wifi-calling/emergency-address-websheets", h.CreateWiFiCallingEmergencyAddressWebsheet)
		licensed.GET("/modems/:id/volte/settings", h.VoLTESettings)
		licensed.PUT("/modems/:id/volte/settings", h.UpdateVoLTESettings)

		return nil
	}
}

// CallRoutes registers base call resources independently of licensed IMS settings.
func CallRoutes(calls *call.Calls, media *call.Media) Extension {
	return func(group *echo.Group, deps RegisterConfig) error {
		history := call.NewHistoryHandler(call.NewHistory(deps.Storage))
		mediaHandler := call.NewMediaHandler(deps.Registry, media)
		callHandler := call.NewHandler(deps.Registry, calls)
		group.GET("/calls", history.History)
		group.DELETE("/calls/:callID", history.DeleteHistory)
		group.GET("/call-media/ice-servers", mediaHandler.WebRTCICEServers)
		group.GET("/modems/:id/calls", callHandler.List)
		group.POST("/modems/:id/calls", callHandler.Dial)
		group.GET("/modems/:id/calls/events", callHandler.Events)
		group.GET("/modems/:id/calls/:callID", callHandler.Get)
		group.GET("/modems/:id/calls/:callID/webrtc/sessions", mediaHandler.WebRTCSession)
		group.POST("/modems/:id/calls/:callID/dtmf-events", callHandler.SendDTMF)
		group.PATCH("/modems/:id/calls/:callID", callHandler.Update)
		return nil
	}
}

// WebsheetRoutes registers capability URLs outside UI login while retaining Access checks.
func WebsheetRoutes(broker *websheet.Broker) Extension {
	return func(_ *echo.Group, deps RegisterConfig) error {
		h := websheet.NewHandler(broker)
		group := deps.ResourceRoutes.Group("", appmiddleware.RequireFeature(deps.Policy, feature.WiFiCalling), h.Capability)
		proxyMethods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
		preflight := func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) }
		group.GET("/websheets/:id", h.Bootstrap)
		group.Match(proxyMethods, "/websheets/:id/proxy", h.Proxy)
		group.Match(proxyMethods, "/websheets/:id/proxy/*", h.Proxy)
		group.POST("/websheets/:id/callback", h.Callback)
		group.OPTIONS("/websheets/:id/callback", preflight)
		group.OPTIONS("/websheets/:id/proxy", preflight)
		group.OPTIONS("/websheets/:id/proxy/*", preflight)
		return nil
	}
}

// ESIMTransferRoutes keeps peer approvals behind UI login and remote grants capability-scoped.
func ESIMTransferRoutes(service *esimtransfer.Service) Extension {
	return func(group *echo.Group, deps RegisterConfig) error {
		h := esimtransfer.NewHandler(service)
		licensed := group.Group("", appmiddleware.RequireFeature(deps.Policy, feature.ESIMTransfer))
		licensed.GET("/modems/:id/esim-transfers/sources", h.Sources)
		licensed.POST("/modems/:id/esim-transfers/source-profiles", h.Profiles)
		licensed.GET("/modems/:id/esim-transfers/sessions", h.Transfer)
		licensed.GET("/esim-transfer-requests/events", h.PeerEvents)
		licensed.POST("/esim-transfer-requests/:id/decisions", h.PeerDecision)

		resources := deps.ResourceRoutes.Group("", appmiddleware.RequireFeature(deps.Policy, feature.ESIMTransfer))
		resources.GET("/esim-transfers/remote-sessions", h.RemoteSession)
		return nil
	}
}
