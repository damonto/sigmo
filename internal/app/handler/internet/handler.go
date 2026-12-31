package internet

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"

	appconnectivity "github.com/damonto/sigmo/internal/app/connectivity"
	"github.com/damonto/sigmo/internal/app/httpapi"
	internetcore "github.com/damonto/sigmo/internal/pkg/internet"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

type Handler struct {
	registry    *mmodem.Registry
	connections appconnectivity.InternetConnections
}

func New(registry *mmodem.Registry, connections appconnectivity.InternetConnections) *Handler {
	return &Handler{
		registry:    registry,
		connections: connections,
	}
}

func (h *Handler) Current(c *echo.Context) error {
	ctx := c.Request().Context()
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, "current_internet_connection_failed")
	}
	response, err := h.connections.Current(ctx, modem)
	if err != nil {
		return internetError(c, err, "current_internet_connection_failed")
	}
	return c.JSON(http.StatusOK, ResponseFromConnection(response))
}

// Traffic serves a lightweight sample for the current managed connection.
func (h *Handler) Traffic(c *echo.Context) error {
	const errorCode = "current_internet_connection_failed"
	ctx := c.Request().Context()
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, errorCode)
	}
	traffic, err := h.connections.Traffic(ctx, modem)
	if err != nil {
		return internetError(c, err, errorCode)
	}
	response := TrafficResponse{
		DualDial:  appconnectivity.DualDialFromStatus(traffic.DualDial),
		Connected: traffic.Connected,
		SessionID: traffic.SessionID,
	}
	if sample := traffic.Sample; sample != nil {
		response.Sample = &TrafficSample{
			ElapsedMilliseconds: sample.ElapsedMilliseconds,
			RXBytes:             sample.RXBytes, TXBytes: sample.TXBytes,
		}
	}
	return c.JSON(http.StatusOK, response)
}

func (h *Handler) Public(c *echo.Context) error {
	ctx := c.Request().Context()
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, "internet_public_failed")
	}
	info, err := h.connections.Public(ctx, modem)
	if err != nil {
		return internetError(c, err, "internet_public_failed")
	}
	return c.JSON(http.StatusOK, ResponseFromPublic(info))
}

// LatestSpeedTest serves a stored result without generating measurement traffic.
func (h *Handler) LatestSpeedTest(c *echo.Context) error {
	const errorCode = "internet_speed_test_failed"
	ctx := c.Request().Context()
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, errorCode)
	}
	status, err := h.connections.LatestSpeedTest(ctx, modem)
	if err != nil {
		return internetError(c, err, errorCode)
	}
	return c.JSON(http.StatusOK, speedTestResponse(status))
}

// RunSpeedTest measures and replaces the current SIM's saved result.
func (h *Handler) RunSpeedTest(c *echo.Context) error {
	const errorCode = "internet_speed_test_failed"
	ctx := c.Request().Context()
	var req SpeedTestRequest
	if err := httpapi.BindAndValidate(c, &req, "invalid_iccid"); err != nil {
		return err
	}
	if !req.Mode.Valid() {
		return httpapi.UnprocessableEntity(c, "invalid_request", errors.New("speed test mode must be single or multi"))
	}
	size, err := req.size()
	if err != nil {
		return httpapi.UnprocessableEntity(c, "invalid_request", err)
	}
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, errorCode)
	}
	status, err := h.connections.RunSpeedTest(ctx, modem, req.ICCID, size, req.Mode)
	if err != nil {
		return internetError(c, err, errorCode)
	}
	return c.JSON(http.StatusOK, speedTestResponse(status))
}

func speedTestResponse(status internetcore.SpeedTestStatus) SpeedTestResponse {
	response := SpeedTestResponse{ICCID: status.ICCID}
	if result := status.Result; result != nil {
		response.Result = &SpeedTestResult{
			Mode: result.Mode, DownloadBPS: result.DownloadBPS, UploadBPS: result.UploadBPS, TestedAt: result.TestedAt.UTC(),
		}
	}
	return response
}

func (h *Handler) Connect(c *echo.Context) error {
	ctx := c.Request().Context()
	var req ConnectRequest
	if err := httpapi.BindAndValidate(c, &req, "connect_internet_invalid_request"); err != nil {
		return err
	}
	prefs := internetcore.Preferences{
		DualDialEnabled:  req.DualDialEnabled,
		SecondaryAPN:     req.SecondaryAPN,
		SecondaryProfile: req.SecondaryProfile,
		APN:              req.APN,
		IPType:           req.IPType,
		APNUsername:      req.APNUsername,
		APNPassword:      req.APNPassword,
		APNAuth:          req.APNAuth,
		CustomDNS:        req.CustomDNS,
		DefaultRoute:     req.DefaultRoute,
		ProxyEnabled:     req.ProxyEnabled,
		AlwaysOn:         req.AlwaysOn,
	}
	if err := internetcore.ValidatePreferences(prefs); err != nil {
		return internetError(c, err, "connect_internet_failed")
	}
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, "connect_internet_failed")
	}
	response, err := h.connections.Connect(ctx, modem, prefs)
	if err != nil {
		return internetError(c, err, "connect_internet_failed")
	}
	httpapi.SetResourceLocation(c, "current")
	return c.JSON(http.StatusCreated, ResponseFromConnection(response))
}

func (h *Handler) UpdatePreferences(c *echo.Context) error {
	ctx := c.Request().Context()
	var req UpdatePreferencesRequest
	if err := httpapi.BindAndValidate(c, &req, "internet_preferences_invalid_request"); err != nil {
		return err
	}
	if req.DualDialEnabled != nil || req.SecondaryAPN != nil || req.SecondaryProfile != nil {
		return internetError(c, internetcore.ErrDualDialOnline, "internet_preferences_update_failed")
	}
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, "internet_preferences_update_failed")
	}
	response, err := h.connections.UpdatePreferences(ctx, modem, internetcore.ConnectionPreferences{
		DefaultRoute: req.DefaultRoute,
		ProxyEnabled: req.ProxyEnabled,
		AlwaysOn:     req.AlwaysOn,
		CustomDNS:    req.CustomDNS,
	})
	if err != nil {
		return internetError(c, err, "internet_preferences_update_failed")
	}
	return c.JSON(http.StatusOK, ResponseFromConnection(response))
}

func (h *Handler) Disconnect(c *echo.Context) error {
	ctx := c.Request().Context()
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, "disconnect_internet_failed")
	}
	if err := h.connections.Disconnect(ctx, modem); err != nil {
		return httpapi.Internal(c, "disconnect_internet_failed", err)
	}
	return c.NoContent(http.StatusNoContent)
}

func internetError(c *echo.Context, err error, internalErrorCode string) error {
	if errors.Is(err, internetcore.ErrDualDialOnline) {
		return httpapi.Error(c, http.StatusConflict, "internet_operation_in_progress", err.Error())
	}
	if errors.Is(err, internetcore.ErrDualDialUnsupported) || errors.Is(err, internetcore.ErrSecondaryAPN) || errors.Is(err, internetcore.ErrSecondaryCredentials) {
		return httpapi.UnprocessableEntity(c, "connect_internet_invalid_request", err)
	}
	if errors.Is(err, mmodem.ErrSIMChanged) {
		return httpapi.Error(c, http.StatusConflict, "sim_target_changed", mmodem.ErrSIMChanged.Error())
	}
	if errors.Is(err, internetcore.ErrOperationInProgress) {
		return httpapi.Error(c, http.StatusConflict, "internet_operation_in_progress", internetcore.ErrOperationInProgress.Error())
	}
	if errors.Is(err, internetcore.ErrAirplaneMode) {
		return httpapi.Error(c, http.StatusConflict, "internet_airplane_mode", internetcore.ErrAirplaneMode.Error())
	}
	if errors.Is(err, internetcore.ErrNotConnected) {
		return httpapi.Error(c, http.StatusConflict, "internet_connection_not_connected", internetcore.ErrNotConnected.Error())
	}
	if errors.Is(err, internetcore.ErrDefaultRouteConflict) {
		return httpapi.Error(c, http.StatusConflict, "internet_default_route_conflict", err.Error())
	}
	if errors.Is(err, internetcore.ErrUnsupportedIPMethod) {
		return httpapi.UnprocessableEntity(c, "internet_connection_unsupported_ip_method", internetcore.ErrUnsupportedIPMethod)
	}
	if errors.Is(err, internetcore.ErrInvalidCustomDNS) {
		return httpapi.UnprocessableEntity(c, "internet_dns_invalid_config", err)
	}
	if errors.Is(err, internetcore.ErrProxyPasswordRequired) {
		return httpapi.UnprocessableEntity(c, "internet_proxy_invalid_config", internetcore.ErrProxyPasswordRequired)
	}
	if errors.Is(err, internetcore.ErrProxyStart) {
		return httpapi.UnprocessableEntity(c, "internet_proxy_start_failed", err)
	}
	if errors.Is(err, internetcore.ErrProfileIDRequired) {
		return httpapi.UnprocessableEntity(c, "internet_profile_id_required", err)
	}
	if errors.Is(err, mmodem.ErrUnsupportedBearerAuth) {
		return httpapi.UnprocessableEntity(c, "internet_auth_invalid_config", err)
	}
	if errors.Is(err, mmodem.ErrUnsupportedBearerIPType) {
		return httpapi.UnprocessableEntity(c, "internet_ip_type_invalid_config", err)
	}
	return httpapi.Internal(c, internalErrorCode, err)
}

func ResponseFromConnection(connection *internetcore.Connection) ConnectionResponse {
	if connection == nil {
		return ConnectionResponse{
			IPv4Addresses: []string{},
			IPv6Addresses: []string{},
			DNS:           []string{},
			CustomDNS:     []string{},
		}
	}
	return ConnectionResponse{
		DualDialEnabled:   connection.DualDialEnabled,
		SecondaryAPN:      connection.SecondaryAPN,
		SecondaryProfile:  connection.SecondaryProfile,
		DualDial:          appconnectivity.DualDialFromStatus(connection.DualDial),
		DualDialSupported: connection.DualDialSupported,
		Status:            connection.Status,
		SessionID:         connection.SessionID,
		APN:               connection.APN,
		IPType:            connection.IPType,
		APNUsername:       connection.APNUsername,
		APNPassword:       connection.APNPassword,
		APNAuth:           connection.APNAuth,
		DefaultRoute:      connection.DefaultRoute,
		ProxyEnabled:      connection.ProxyEnabled,
		AlwaysOn:          connection.AlwaysOn,
		Proxy:             responseFromProxy(connection.Proxy),
		InterfaceName:     connection.InterfaceName,
		Bearer:            connection.Bearer,
		IPv4Addresses:     append([]string{}, connection.IPv4Addresses...),
		IPv6Addresses:     append([]string{}, connection.IPv6Addresses...),
		DNS:               append([]string{}, connection.DNS...),
		CustomDNS:         append([]string{}, connection.CustomDNS...),
		DurationSeconds:   connection.DurationSeconds,
		TXBytes:           connection.TXBytes,
		RXBytes:           connection.RXBytes,
		RouteMetric:       connection.RouteMetric,
	}
}

func responseFromProxy(proxy internetcore.ProxyStatus) Proxy {
	return Proxy{
		Enabled:       proxy.Enabled,
		Username:      proxy.Username,
		Password:      proxy.Password,
		HTTPAddress:   proxy.HTTPAddress,
		SOCKS5Address: proxy.SOCKS5Address,
	}
}

func ResponseFromPublic(info internetcore.PublicIPInfo) PublicResponse {
	return PublicResponse{
		IP:           info.IP,
		Country:      info.Country,
		Organization: info.Organization,
		ISP:          info.ISP,
	}
}
