package modem

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/httpapi"
)

// Handler serves modem inventory and detailed observations.
type Handler struct {
	service *Service
}

// NewHandler creates modem inventory endpoints.
func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

func (h *Handler) List(c *echo.Context) error {
	ctx := c.Request().Context()
	if c.QueryParam("view") == "identity" {
		modems, err := h.service.ListIdentities(ctx)
		if err != nil {
			return httpapi.Internal(c, "list_modems_failed", err)
		}
		return c.JSON(http.StatusOK, modems)
	}
	response, err := h.service.ListModems(ctx)
	if err != nil {
		return httpapi.Internal(c, "list_modems_failed", err)
	}
	return c.JSON(http.StatusOK, response)
}

func (h *Handler) Get(c *echo.Context) error {
	ctx := c.Request().Context()
	response, err := h.service.Modem(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, "get_modem_failed")
	}
	return c.JSON(http.StatusOK, response)
}
