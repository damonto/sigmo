package euicc

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/httpapi"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

// Handler adapts secure-element inventory to HTTP.
type Handler struct {
	service *Service
}

// NewHandler creates secure-element endpoints from an application service.
func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

func (h *Handler) Get(c *echo.Context) error {
	response, err := h.service.SecureElements(c.Request().Context(), c.Param("id"))
	if errors.Is(err, mmodem.ErrNotFound) {
		return httpapi.ModemLookupError(c, err, "get_euicc_failed")
	}
	if err != nil {
		return httpapi.LPAError(c, err, "get_euicc_failed")
	}
	return c.JSON(http.StatusOK, response)
}
