package esim

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/httpapi"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

// DownloadRecord serves the last successful installation for the requested ICCID.
func DownloadRecord(store *storage.Store) echo.HandlerFunc {
	return func(c *echo.Context) error {
		record, err := store.ESIMDownloadRecord(c.Request().Context(), c.Param("iccid"))
		if err != nil {
			return httpapi.Internal(c, "internal_server_error", err)
		}
		if record == nil {
			return httpapi.NotFound(c, "esim_download_record_not_found", errors.New("no download record for this ICCID on this server"))
		}
		return c.JSON(http.StatusOK, record)
	}
}
