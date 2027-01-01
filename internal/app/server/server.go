package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/automation"
	"github.com/damonto/sigmo/internal/app/buildinfo"
	appesim "github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/app/forwarder"
	"github.com/damonto/sigmo/internal/app/router"
	"github.com/damonto/sigmo/internal/app/simprofile"
	appupdate "github.com/damonto/sigmo/internal/app/update"
	"github.com/damonto/sigmo/internal/app/websheet"
	"github.com/damonto/sigmo/internal/pkg/lpa"
	"github.com/damonto/sigmo/internal/pkg/modemtask"
	"github.com/damonto/sigmo/internal/pkg/nativepush"
	"github.com/damonto/sigmo/internal/pkg/reminder"
	"github.com/damonto/sigmo/internal/pkg/webpush"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

// Config supplies the build and process settings for Run.
type Config struct {
	Build         buildinfo.Info
	ListenAddress string
	DBPath        string
	Debug         bool
}

// ErrRestart requests a restart after a clean shutdown.
var ErrRestart = errors.New("restart requested")

var errSystemSignal = errors.New("system signal received")

// Run starts Sigmo and waits for all services to stop before releasing resources.
func Run(ctx context.Context, cfg Config) (runErr error) {
	if cfg.ListenAddress == "" {
		cfg.ListenAddress = "0.0.0.0:9527"
	}

	ctx, cancelApp := context.WithCancelCause(ctx)
	stopSignals := watchSignals(cancelApp)
	tasks := &serverTasks{cancel: cancelApp}
	defer func() {
		cause := context.Cause(ctx)
		cancelApp(context.Canceled)
		stopSignals()
		runErr = finalizeRunError(errors.Join(runErr, tasks.close(ctx)), cause)
	}()

	resolvedDBPath, err := resolveDBPath(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("configure storage: %w", err)
	}
	runtime, err := openRuntime(ctx, resolvedDBPath, &tasks.cleanups)
	if err != nil {
		return err
	}
	if err := configureConnectivity(ctx, runtime, tasks); err != nil {
		return err
	}
	nativePush, err := configurePush(ctx, runtime)
	if err != nil {
		return err
	}
	slog.Info("server starting", "version", cfg.Build.Version, "channel", cfg.Build.Channel, "listen_address", cfg.ListenAddress, "db_path", resolvedDBPath)

	server, err := newHTTPServer(cfg.Debug)
	if err != nil {
		return err
	}
	if err := configureSIMServices(ctx, runtime, &tasks.cleanups); err != nil {
		return err
	}
	tasks.cleanups.Add(func(ctx context.Context) error {
		if err := runtime.close(ctx); err != nil {
			return fmt.Errorf("close extensions: %w", err)
		}
		return nil
	})

	websheets := websheet.New(websheet.Config{PolicyID: func() string { return runtime.Store.Snapshot().Auth.PolicyID() }})
	runtime.AddRoute(router.WebsheetRoutes(websheets))
	imsConnectivity, calls, err := configureIMS(ctx, runtime, websheets)
	if err != nil {
		return fmt.Errorf("configure IMS: %w", err)
	}
	execution := automation.NewExecution(runtime.Storage, runtime.Registry, runtime.ESIM, imsConnectivity, calls, runtime.Policy)
	automations := automation.New(runtime.Storage, execution)
	runtime.AddRoute(func(group *echo.Group, _ router.RegisterConfig) error {
		automations.RegisterRoutes(group)
		return nil
	})
	configureESIMTransfer(runtime, websheets)
	mdnService := configureMDN(runtime)

	updateController, err := appupdate.NewController(appupdate.ControllerConfig{
		Build:    cfg.Build,
		Settings: runtime.Store,
		Source:   appupdate.NewGitHubSource(nil, "", cfg.Build.ReleasePublicKey),
		License:  runtime.License,
		Restart:  func() { cancelApp(ErrRestart) },
	})
	if err != nil {
		return fmt.Errorf("configure updater: %w", err)
	}

	if err := configureRoutes(server, runtime, cfg.Build, updateController, &tasks.cleanups); err != nil {
		return err
	}

	tasks.start(ctx, "update", updateController.Run)
	tasks.start(ctx, "authorization", runtime.License.Run)
	tasks.start(ctx, "reminder", runtime.Reminders.Run)
	tasks.start(ctx, "SIM automations", automations.Run)
	tasks.start(ctx, "native push", nativePush.Run)
	tasks.start(ctx, "sms storage defaults", func(ctx context.Context) error {
		return modemtask.RunSMSStorageDefaults(ctx, runtime.Registry, wwanmodem.MessageStorageDevice)
	})
	tasks.start(ctx, "message relay", runtime.Relay.Run)
	tasks.start(ctx, "IMS connectivity", imsConnectivity.Run)
	tasks.start(ctx, "calls", calls.Run)
	tasks.start(ctx, "call forwarding", func(ctx context.Context) error {
		return forwardCalls(ctx, runtime.Relay, calls)
	})
	tasks.start(ctx, "missing SIM numbers", mdnService.Run)
	tasks.start(ctx, "SIM display refresh", func(ctx context.Context) error {
		return simprofile.RunDisplayRefresh(ctx, runtime.Registry, runtime.Storage, runtime.LPAClients)
	})

	return serveHTTP(ctx, server, cfg.ListenAddress, updateController, &tasks.wg)
}

func configurePush(ctx context.Context, runtime *Runtime) (*nativepush.Dispatcher, error) {
	db, store := runtime.Storage, runtime.Store
	webPush, err := webpush.New(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("configure web push: %w", err)
	}
	reminderScheduler, err := reminder.New(db, store, webPush)
	if err != nil {
		return nil, fmt.Errorf("configure reminders: %w", err)
	}
	nativePush, err := nativepush.New(nativepush.Config{
		Storage:  db,
		Settings: store,
	})
	if err != nil {
		return nil, fmt.Errorf("configure native push: %w", err)
	}
	runtime.WebPush = webPush
	runtime.Reminders = reminderScheduler
	return nativePush, nil
}

func configureSIMServices(ctx context.Context, runtime *Runtime, cleanups *cleanupStack) error {
	lpaClients, err := lpa.NewPool(ctx, runtime.Store, runtime.Registry)
	if err != nil {
		return fmt.Errorf("configure LPA client pool: %w", err)
	}
	cleanups.Add(func(ctx context.Context) error {
		if err := lpaClients.Close(ctx); err != nil {
			return fmt.Errorf("close LPA client pool: %w", err)
		}
		return nil
	})
	relay, err := forwarder.New(runtime.Store, runtime.Registry, runtime.Storage, runtime.WebPush)
	if err != nil {
		return fmt.Errorf("configure message relay: %w", err)
	}
	runtime.LPAClients = lpaClients
	runtime.Relay = relay
	runtime.ESIM, err = appesim.New(appesim.Config{
		Store: runtime.Store, Storage: runtime.Storage, Registry: runtime.Registry, Internet: runtime.InternetConnector,
		LPA: runtime.LPAClients, Reminders: runtime.Reminders,
	})
	if err != nil {
		return fmt.Errorf("configure eSIM service: %w", err)
	}
	return nil
}
