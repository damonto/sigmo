package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"

	"github.com/damonto/sigmo/internal/app/httpapi"
	appupdate "github.com/damonto/sigmo/internal/app/update"
	"github.com/damonto/sigmo/internal/pkg/validator"
)

func newHTTPServer(debug bool) (*echo.Echo, error) {
	server := echo.New()
	server.Logger = slog.Default()
	server.HTTPErrorHandler = httpapi.HTTPErrorHandler
	server.Use(httpapi.ResponseHeaders)
	v, err := validator.New()
	if err != nil {
		return nil, fmt.Errorf("configure request validator: %w", err)
	}
	server.Validator = v
	if debug {
		// Callback queries contain credentials; log only the matched route template.
		server.Use(middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
			LogRoutePath: true, LogMethod: true, LogStatus: true, LogLatency: true,
			HandleError: true,
			LogValuesFunc: func(c *echo.Context, v middleware.RequestLoggerValues) error {
				slog.InfoContext(c.Request().Context(), "http request", "route", v.RoutePath,
					"method", v.Method, "status", v.Status, "duration", v.Latency)
				return nil
			},
		}))
	}
	server.Use(middleware.RequestID())
	server.Use(middleware.Recover())
	return server, nil
}

func serveHTTP(ctx context.Context, server *echo.Echo, address string, updateController *appupdate.Controller, backgroundTasks *sync.WaitGroup) error {
	startConfig := echo.StartConfig{
		Address:         address,
		HideBanner:      true,
		GracefulTimeout: 5 * time.Second,
		ListenerAddrFunc: func(net.Addr) {
			backgroundTasks.Go(func() {
				confirmUpdateHealthy(ctx, updateController.MarkHealthy)
			})
		},
	}
	if err := startConfig.Start(ctx, server); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("start http server: %w", err)
	}
	return nil
}
