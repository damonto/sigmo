package router

import (
	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/euicc"
	"github.com/damonto/sigmo/internal/app/handler/esim"
	hinternet "github.com/damonto/sigmo/internal/app/handler/internet"
	"github.com/damonto/sigmo/internal/app/handler/notification"
	"github.com/damonto/sigmo/internal/app/handler/simapp"
	hmodem "github.com/damonto/sigmo/internal/app/modem"
	"github.com/damonto/sigmo/internal/app/network"
)

func (deps *RegisterConfig) registerModems(protected *echo.Group) {
	h := hmodem.NewHandler(deps.Modems)
	sim := hmodem.NewSIMHandler(deps.Modems)
	modemSettings := hmodem.NewSettingsHandler(deps.Modems)
	modemReminders := hmodem.NewReminderHandler(deps.Registry, deps.Reminders)
	protected.GET("/modems", h.List)
	protected.GET("/modems/:id", h.Get)
	protected.POST("/modems/:id/sim-unlocks", sim.UnlockSIM)
	protected.GET("/modems/:id/sim-pin", sim.SIMPINStatus)
	protected.PUT("/modems/:id/sim-pin/protection", sim.SetSIMPINProtection)
	protected.POST("/modems/:id/sim-pin-changes", sim.ChangeSIMPIN)
	protected.PUT("/modems/:id/sim-slot-selection", sim.SetSIMSlot)
	protected.PUT("/modems/:id/msisdn", sim.UpdateMSISDN)
	protected.PUT("/modems/:id/sims/:iccid/reminder", modemReminders.UpdateReminder)
	protected.DELETE("/modems/:id/sims/:iccid/reminder", modemReminders.DeleteReminder)
	protected.GET("/modems/:id/settings", modemSettings.Settings)
	protected.PUT("/modems/:id/settings", modemSettings.UpdateSettings)

	application := simapp.New(deps.Registry)
	protected.GET("/modems/:id/sim-application/sessions", application.Session)
}

func (deps *RegisterConfig) registerNetwork(protected *echo.Group) {
	mobile := network.NewHandler(deps.Network)
	protected.POST("/modems/:id/network-scans", mobile.StartNetworkScan)
	protected.GET("/modems/:id/network-scans/:scanID", mobile.GetNetworkScan)
	protected.GET("/modems/:id/network-settings/airplane-mode", mobile.AirplaneMode)
	protected.PUT("/modems/:id/network-settings/airplane-mode", mobile.SetAirplaneMode)
	protected.GET("/modems/:id/network-settings/registration", mobile.Registration)
	protected.PUT("/modems/:id/network-settings/registration", mobile.SetRegistration)
	protected.GET("/modems/:id/network-settings/modes", mobile.Modes)
	protected.PUT("/modems/:id/network-settings/modes", mobile.SetCurrentModes)
	protected.GET("/modems/:id/network-settings/bands", mobile.Bands)
	protected.PUT("/modems/:id/network-settings/bands", mobile.SetCurrentBands)

	connections := hinternet.New(deps.Registry, deps.InternetConnections)
	protected.GET("/modems/:id/internet-connections/current", connections.Current)
	protected.GET("/modems/:id/internet-connections/current/traffic", connections.Traffic)
	protected.GET("/modems/:id/internet-connections/public", connections.Public)
	protected.GET("/modems/:id/internet-connections/speed-tests/latest", connections.LatestSpeedTest)
	protected.POST("/modems/:id/internet-connections/speed-tests", connections.RunSpeedTest)
	protected.POST("/modems/:id/internet-connections", connections.Connect)
	protected.PUT("/modems/:id/internet-connections/current/preferences", connections.UpdatePreferences)
	protected.DELETE("/modems/:id/internet-connections/current", connections.Disconnect)
}

func (deps *RegisterConfig) registerSecureElements(protected *echo.Group) {
	elements := euicc.NewHandler(euicc.New(deps.Registry, deps.LPAClients))
	protected.GET("/modems/:id/secure-elements", elements.Get)
}

func (deps *RegisterConfig) registerESIM(protected *echo.Group) {
	protected.GET("/esim-download-records/:iccid", esim.DownloadRecord(deps.Storage))
	h := esim.New(deps.Registry, deps.ESIM)
	downloads := esim.NewDownloadHandler(deps.Registry, deps.ESIM)
	protected.GET("/modems/:id/esim-profiles", h.List)
	protected.POST("/modems/:id/secure-elements/:seId/esim-discoveries", h.Discovery)
	protected.GET("/modems/:id/esim-downloads/sessions", downloads.Download)
	protected.PUT("/modems/:id/secure-elements/:seId/active-esim-profile", h.SetActiveProfile)
	protected.PUT("/modems/:id/secure-elements/:seId/esim-profiles/:iccid/nickname", h.UpdateNickname)
	protected.DELETE("/modems/:id/secure-elements/:seId/esim-profiles/:iccid", h.Delete)
	reminders := esim.NewReminderHandler(deps.Registry, deps.ESIM, deps.Reminders)
	protected.PUT("/modems/:id/secure-elements/:seId/esim-profiles/:iccid/reminder", reminders.UpdateReminder)
	protected.DELETE("/modems/:id/secure-elements/:seId/esim-profiles/:iccid/reminder", reminders.DeleteReminder)

	notifications := notification.New(deps.Registry, deps.LPAClients)
	protected.GET("/modems/:id/notifications", notifications.List)
	protected.POST("/modems/:id/secure-elements/:seId/notifications/:sequence/deliveries", notifications.Resend)
	protected.DELETE("/modems/:id/secure-elements/:seId/notifications/:sequence", notifications.Delete)
}
