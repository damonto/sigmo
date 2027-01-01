package httpapi

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/pkg/lpa"
	"github.com/damonto/sigmo/internal/pkg/modem"
)

// LPAError maps secure-element lookup failures and writes exactly one response.
func LPAError(c *echo.Context, err error, internalErrorCode string) error {
	switch {
	case errors.Is(err, modem.ErrReaderNotReady):
		return Error(c, http.StatusServiceUnavailable, "service_unavailable", "eUICC temporarily unavailable")
	case errors.Is(err, lpa.ErrSERequired):
		return BadRequest(c, "se_required", lpa.ErrSERequired)
	case errors.Is(err, lpa.ErrSENotFound):
		return NotFound(c, "se_not_found", lpa.ErrSENotFound)
	case errors.Is(err, lpa.ErrNoSupportedAID):
		return NotFound(c, "euicc_not_supported", lpa.ErrNoSupportedAID)
	default:
		return Internal(c, internalErrorCode, err)
	}
}
