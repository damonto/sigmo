package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"golang.org/x/sync/errgroup"

	"github.com/damonto/sigmo/internal/app/automation"
	"github.com/damonto/sigmo/internal/app/buildinfo"
	appesim "github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/app/feature"
	"github.com/damonto/sigmo/internal/app/forwarder"
	"github.com/damonto/sigmo/internal/app/httpapi"
	"github.com/damonto/sigmo/internal/app/mcpauth"
	"github.com/damonto/sigmo/internal/app/mcpserver"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
	appnetwork "github.com/damonto/sigmo/internal/app/network"
	"github.com/damonto/sigmo/internal/app/router"
	appupdate "github.com/damonto/sigmo/internal/app/update"
	"github.com/damonto/sigmo/internal/app/websheet"
	"github.com/damonto/sigmo/internal/pkg/internet"
	"github.com/damonto/sigmo/internal/pkg/license"
	"github.com/damonto/sigmo/internal/pkg/lpa"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modemtask"
	"github.com/damonto/sigmo/internal/pkg/nativepush"
	"github.com/damonto/sigmo/internal/pkg/networkprefs"
	"github.com/damonto/sigmo/internal/pkg/reminder"
	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/sigmo/internal/pkg/storage"
	"github.com/damonto/sigmo/internal/pkg/validator"
	"github.com/damonto/sigmo/internal/pkg/webpush"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

type Config struct {
	Build         buildinfo.Info
	ListenAddress string
	DBPath        string
	Debug         bool
}

var (
	ErrRestart      = errors.New("restart requested")
	errSystemSignal = errors.New("system signal received")
)

const serverShutdownTimeout = 30 * time.Second

func Run(ctx context.Context, cfg Config) (runErr error) {
	if cfg.ListenAddress == "" {
		cfg.ListenAddress = "0.0.0.0:9527"
	}

	appCtx, cancelApp := context.WithCancelCause(ctx)
	signalCh := make(chan os.Signal, 1)
	stopSignalWatcher := make(chan struct{})
	signalWatcherDone := make(chan struct{})
	signal.Notify(signalCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		defer close(signalWatcherDone)
		select {
		case <-signalCh:
			// Restore the default behavior before shutdown so a second signal
			// still terminates a process stuck in cleanup.
			signal.Stop(signalCh)
			cancelApp(errSystemSignal)
		case <-stopSignalWatcher:
		}
	}()
	runners, ctx := errgroup.WithContext(appCtx)
	var (
		cleanups         cleanupStack
		backgroundTasks  sync.WaitGroup
		runnerFailures   []error
		runnerFailuresMu sync.Mutex
	)
	defer func() {
		shutdownCause := context.Cause(ctx)
		cancelApp(context.Canceled)
		close(stopSignalWatcher)
		signal.Stop(signalCh)
		<-signalWatcherDone
		runnerWaitErr := runners.Wait()
		runnerFailuresMu.Lock()
		joinedRunnerFailures := errors.Join(runnerFailures...)
		runnerFailuresMu.Unlock()
		if joinedRunnerFailures != nil {
			runnerWaitErr = joinedRunnerFailures
		}
		runErr = errors.Join(runErr, runnerWaitErr)
		backgroundTasks.Wait()
		cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), serverShutdownTimeout)
		runErr = errors.Join(runErr, cleanups.Close(cleanupCtx))
		cancelCleanup()
		runErr = finalizeRunError(runErr, shutdownCause)
	}()
	restart := func() {
		cancelApp(ErrRestart)
	}
	startRunner := func(name string, runner func(context.Context) error) {
		runners.Go(func() error {
			err := superviseRunner(ctx, name, runner)
			if err != nil {
				runnerFailuresMu.Lock()
				runnerFailures = append(runnerFailures, err)
				runnerFailuresMu.Unlock()
			}
			return err
		})
	}

	resolvedDBPath, err := resolveDBPath(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("configure storage: %w", err)
	}
	db, err := storage.Open(ctx, resolvedDBPath)
	if err != nil {
		return fmt.Errorf("configure storage: %w", err)
	}
	cleanups.Add(func(context.Context) error {
		if err := db.Close(); err != nil {
			return fmt.Errorf("close storage: %w", err)
		}
		return nil
	})

	store, err := settings.NewStore(ctx, db)
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}

	authorization, err := license.New(ctx, license.Config{
		BaseURL: license.WorkerURL, LicensePublicKey: license.LicensePublicKey,
		IdentityPath: filepath.Join(filepath.Dir(resolvedDBPath), "device.identity"), Storage: db,
	})
	if err != nil {
		return fmt.Errorf("configure authorization: %w", err)
	}
	policy := feature.NewPolicy(authorization.Authorized)

	registry, err := modem.NewRegistry()
	if err != nil {
		return fmt.Errorf("connect modem registry: %w", err)
	}
	cleanups.Add(func(context.Context) error {
		if err := registry.Close(); err != nil {
			return fmt.Errorf("close modem registry: %w", err)
		}
		return nil
	})
	err = registry.Start(ctx)
	if err != nil {
		return fmt.Errorf("start modem registry: %w", err)
	}
	unsubscribeSIMProfiles, err := subscribeSIMProfiles(ctx, registry, db)
	if err != nil {
		return err
	}
	cleanups.Add(func(context.Context) error {
		unsubscribeSIMProfiles()
		return nil
	})

	networkPreferences, err := networkprefs.New(db)
	if err != nil {
		return fmt.Errorf("configure network preferences: %w", err)
	}
	enableDisabledPolicy := modemtask.EnableDisabledPolicy(networkprefs.SkipEnableDisabledInAirplaneMode(networkPreferences))
	internetConnector, err := newInternetConnector(internetConnectorConfig{
		settings:           store,
		state:              db,
		networkPreferences: networkPreferences,
		registry:           registry,
	})
	if err != nil {
		return fmt.Errorf("configure internet connector: %w", err)
	}
	// Subscribe before starting IMS so the connector retires the previous
	// connection before the IMS coordinators handle the new activation.
	unsubscribeInternetLifecycle, err := registry.Subscribe(ctx, func(event modem.ModemEvent) error {
		var previous *modem.Modem
		switch event.Type {
		case modem.ModemEventChanged:
			previous = event.Previous
		case modem.ModemEventRemoved, modem.ModemEventSIMChanged:
			previous = event.Modem
		}
		if previous == nil {
			return nil
		}
		return internetConnector.InvalidateModem(ctx, previous)
	})
	if err != nil {
		return fmt.Errorf("subscribe Internet modem lifecycle: %w", err)
	}
	cleanups.Add(func(context.Context) error {
		unsubscribeInternetLifecycle()
		return nil
	})
	startupCtx, cancelStartup := context.WithTimeout(ctx, 15*time.Second)
	if err := modemtask.EnableDisabled(startupCtx, registry, enableDisabledPolicy); err != nil {
		slog.Error("enable disabled modems", "error", err)
	}
	if err := recoverInternetConnections(startupCtx, registry, internetConnector); err != nil {
		slog.Error("recover internet connections", "error", err)
	}
	cancelStartup()
	// Network recovery runs independently of official service authorization.
	startRunner("modem enable", func(ctx context.Context) error {
		return modemtask.RunEnableDisabled(ctx, registry, enableDisabledPolicy)
	})
	startRunner("always-on internet", func(ctx context.Context) error {
		internetConnector.RunAlwaysOn(ctx, registry)
		return nil
	})
	startRunner("default route recovery", internetConnector.RunDefaultRouteRecovery)
	startRunner("network preferences restore", func(ctx context.Context) error {
		return modemtask.Run(ctx, registry, networkPreferences.Restore)
	})
	startRunner("network registration restore", func(ctx context.Context) error {
		return appnetwork.RunRegistrationRestore(ctx, registry, db)
	})

	webPush, err := webpush.New(ctx, db)
	if err != nil {
		return fmt.Errorf("configure web push: %w", err)
	}
	reminderScheduler, err := reminder.New(db, store, webPush)
	if err != nil {
		return fmt.Errorf("configure reminders: %w", err)
	}
	nativePush, err := nativepush.New(nativepush.Config{
		Storage:  db,
		Settings: store,
	})
	if err != nil {
		return fmt.Errorf("configure native push: %w", err)
	}
	slog.Info("server starting", "version", cfg.Build.Version, "channel", cfg.Build.Channel, "listen_address", cfg.ListenAddress, "db_path", resolvedDBPath)

	server := echo.New()
	server.Logger = slog.Default()
	server.HTTPErrorHandler = httpapi.HTTPErrorHandler
	server.Use(httpapi.ResponseHeaders)
	server.Validator, err = validator.New()
	if err != nil {
		return fmt.Errorf("configure request validator: %w", err)
	}
	// Callback queries contain credentials; log only the matched route template.
	requestLogger := middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		LogRoutePath: true, LogMethod: true, LogStatus: true, LogLatency: true,
		HandleError: true,
		LogValuesFunc: func(c *echo.Context, v middleware.RequestLoggerValues) error {
			slog.InfoContext(c.Request().Context(), "http request", "route", v.RoutePath,
				"method", v.Method, "status", v.Status, "duration", v.Latency)
			return nil
		},
	})
	server.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		logged := requestLogger(next)
		return func(c *echo.Context) error {
			if cfg.Debug {
				return logged(c)
			}
			return next(c)
		}
	})
	server.Use(middleware.RequestID())
	server.Use(middleware.Recover())
	lpaClients, err := lpa.NewPool(ctx, store, registry)
	if err != nil {
		return fmt.Errorf("configure LPA client pool: %w", err)
	}
	cleanups.Add(func(ctx context.Context) error {
		if err := lpaClients.Close(ctx); err != nil {
			return fmt.Errorf("close LPA client pool: %w", err)
		}
		return nil
	})
	relay, err := forwarder.New(store, registry, db, webPush)
	if err != nil {
		return fmt.Errorf("configure message relay: %w", err)
	}
	runtime := &Runtime{
		Store:                 store,
		Registry:              registry,
		InternetConnector:     internetConnector,
		LPAClients:            lpaClients,
		internetConnections:   internetConnector,
		Relay:                 relay,
		NetworkPreferences:    networkPreferences,
		Storage:               db,
		WebPush:               webPush,
		Reminders:             reminderScheduler,
		License:               authorization,
		Policy:                policy,
		airplaneModeLifecycle: internetConnector,
	}
	cleanups.Add(func(ctx context.Context) error {
		if err := runtime.close(ctx); err != nil {
			return fmt.Errorf("close extensions: %w", err)
		}
		return nil
	})
	runtime.ESIM, err = appesim.New(appesim.Config{
		Store: store, Storage: db, Registry: registry, Internet: internetConnector,
		LPA: lpaClients, Reminders: reminderScheduler,
	})
	if err != nil {
		return fmt.Errorf("configure eSIM service: %w", err)
	}
	websheets := websheet.New(websheet.Config{PolicyID: func() string { return store.Snapshot().Auth.PolicyID() }})
	runtime.AddRoute(router.WebsheetRoutes(websheets))
	imsConnectivity, calls, err := configureIMS(ctx, runtime, websheets)
	if err != nil {
		return fmt.Errorf("configure IMS: %w", err)
	}
	automations := automation.New(db, automation.NewExecution(db, registry, runtime.ESIM, imsConnectivity, calls, policy))
	runtime.AddRoute(func(group *echo.Group, _ router.RegisterConfig) error {
		automations.RegisterRoutes(group)
		return nil
	})
	configureESIMTransfer(runtime, websheets)
	mdnService := configureMDN(runtime)

	updateController, err := appupdate.NewController(appupdate.ControllerConfig{
		Build:    cfg.Build,
		Settings: store,
		Source:   appupdate.NewGitHubSource(nil, "", cfg.Build.ReleasePublicKey),
		License:  runtime.License,
		Restart:  restart,
	})
	if err != nil {
		return fmt.Errorf("configure updater: %w", err)
	}
	networkService, err := appnetwork.New(appnetwork.Config{
		Registry:              registry,
		Preferences:           networkPreferences,
		Store:                 db,
		AirplaneModeLifecycle: runtime.airplaneModeLifecycle,
	})
	if err != nil {
		return fmt.Errorf("configure network service: %w", err)
	}
	cleanups.Add(func(context.Context) error {
		networkService.Close()
		return nil
	})
	modems := appmodem.New(appmodem.Config{
		Store: store, Storage: db, Registry: registry, Internet: internetConnector,
		Reminders: reminderScheduler, LPA: lpaClients, OverviewExtensions: runtime.modemOverview,
	})
	mcpKeys, err := mcpauth.NewStore(db)
	if err != nil {
		return fmt.Errorf("configure MCP API keys: %w", err)
	}
	mcpCatalog := mcpserver.NewCatalog()
	mcpCatalog.SetFeaturePolicy(policy)
	if err := mcpserver.RegisterCoreTools(mcpCatalog, mcpserver.CoreToolsConfig{
		Registry:            registry,
		LPAClients:          lpaClients,
		ESIM:                runtime.ESIM,
		Modems:              modems,
		InternetConnections: runtime.internetConnections,
		Network:             networkService,
		Storage:             db,
		MessageRoute:        runtime.messageRoute,
		USSDRoute:           runtime.ussdRoute,
	}); err != nil {
		return fmt.Errorf("configure MCP core tools: %w", err)
	}
	for _, extension := range runtime.mcpTools {
		if err := extension(mcpCatalog); err != nil {
			return fmt.Errorf("configure MCP extension: %w", err)
		}
	}
	mcpController, err := mcpserver.New(mcpserver.Config{
		BuildVersion: cfg.Build.Version,
		Settings:     store,
		Keys:         mcpKeys,
		Storage:      db,
		Catalog:      mcpCatalog,
	})
	if err != nil {
		return fmt.Errorf("configure MCP server: %w", err)
	}
	cleanups.Add(func(context.Context) error {
		mcpController.Close()
		return nil
	})
	if err := router.Register(server, router.RegisterConfig{
		Build:               cfg.Build,
		Store:               store,
		Registry:            registry,
		InternetConnector:   internetConnector,
		LPAClients:          lpaClients,
		ESIM:                runtime.ESIM,
		Modems:              modems,
		InternetConnections: runtime.internetConnections,
		Relay:               relay,
		Network:             networkService,
		Storage:             db,
		WebPush:             webPush,
		Reminders:           reminderScheduler,
		MessageRoute:        runtime.messageRoute,
		USSDRoute:           runtime.ussdRoute,
		Features:            runtime.features,
		Policy:              policy,
		Extensions:          runtime.routes,
		MCP:                 mcpController,
		MCPKeys:             mcpKeys,
		Updates:             updateController,
		License:             authorization,
	}); err != nil {
		return fmt.Errorf("configure router: %w", err)
	}

	startRunner("update", updateController.Run)

	startRunner("authorization", authorization.Run)

	startRunner("reminder", reminderScheduler.Run)
	startRunner("SIM automations", automations.Run)
	startRunner("native push", nativePush.Run)
	startRunner("sms storage defaults", func(ctx context.Context) error {
		return modemtask.RunSMSStorageDefaults(ctx, registry, wwanmodem.MessageStorageDevice)
	})
	startRunner("message relay", relay.Run)

	startRunner("IMS connectivity", imsConnectivity.Run)
	startRunner("calls", calls.Run)
	startRunner("call forwarding", func(ctx context.Context) error {
		return forwardCalls(ctx, relay, calls)
	})
	startRunner("missing SIM numbers", mdnService.Run)

	startConfig := echo.StartConfig{
		Address:         cfg.ListenAddress,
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

func resolveDBPath(path string) (string, error) {
	if path != "" {
		if filepath.IsAbs(path) {
			return path, nil
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", fmt.Errorf("resolve db path: %w", err)
		}
		return abs, nil
	}
	dataDir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dataDir, "sigmo", "sigmo.db"), nil
}

func dataDir() (string, error) {
	if value := os.Getenv("XDG_DATA_HOME"); value != "" {
		if !filepath.IsAbs(value) {
			return "", fmt.Errorf("XDG_DATA_HOME %q is relative", value)
		}
		return value, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home dir: %w", err)
	}
	if home == "" {
		return "", errors.New("user home dir is empty")
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("user home dir %q is relative", home)
	}
	return filepath.Join(home, ".local", "share"), nil
}

type internetConnectorConfig struct {
	settings           *settings.Store
	state              *storage.Store
	networkPreferences *networkprefs.Store
	registry           *modem.Registry
}

func newInternetConnector(cfg internetConnectorConfig) (*internet.Connector, error) {
	proxyConfig := cfg.settings.ProxySettings()
	proxy := internet.NewProxy(internet.ProxyConfig{
		ListenAddress: proxyConfig.ListenAddress,
		HTTPPort:      proxyConfig.HTTPPort,
		SOCKS5Port:    proxyConfig.SOCKS5Port,
		Password:      proxyConfig.Password,
	})
	return internet.NewConnector(internet.ConnectorConfig{
		Proxy:              proxy,
		State:              cfg.state,
		NetworkPreferences: cfg.networkPreferences,
		Registry:           cfg.registry,
	})
}

func recoverInternetConnections(ctx context.Context, registry *modem.Registry, connector *internet.Connector) error {
	modemMap, err := registry.Modems(ctx)
	if err != nil {
		return fmt.Errorf("list modems: %w", err)
	}
	return connector.Recover(ctx, slices.Collect(maps.Values(modemMap)))
}
