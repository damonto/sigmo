package server

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	appnetwork "github.com/damonto/sigmo/internal/app/network"
	"github.com/damonto/sigmo/internal/app/simprofile"
	"github.com/damonto/sigmo/internal/pkg/internet"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modemtask"
	"github.com/damonto/sigmo/internal/pkg/networkprefs"
)

func configureConnectivity(ctx context.Context, runtime *Runtime, tasks *serverTasks) error {
	db := runtime.Storage
	registry, err := modem.NewRegistry()
	if err != nil {
		return fmt.Errorf("connect modem registry: %w", err)
	}
	tasks.cleanups.Add(func(context.Context) error {
		if err := registry.Close(); err != nil {
			return fmt.Errorf("close modem registry: %w", err)
		}
		return nil
	})
	if err := registry.Start(ctx); err != nil {
		return fmt.Errorf("start modem registry: %w", err)
	}
	unsubscribeSIMProfiles, err := simprofile.Subscribe(ctx, registry, db)
	if err != nil {
		return err
	}
	tasks.cleanups.Add(func(context.Context) error {
		unsubscribeSIMProfiles()
		return nil
	})

	networkPreferences, err := networkprefs.New(db)
	if err != nil {
		return fmt.Errorf("configure network preferences: %w", err)
	}
	runtime.Registry = registry
	runtime.NetworkPreferences = networkPreferences
	internetConnector, err := newInternetConnector(runtime)
	if err != nil {
		return fmt.Errorf("configure internet connector: %w", err)
	}
	// Subscribe before starting IMS so the connector retires the previous
	// connection before the IMS coordinators handle the new activation.
	unsubscribeInternetLifecycle, err := registry.Subscribe(ctx, func(event modem.ModemEvent) error {
		switch event.Type {
		case modem.ModemEventChanged:
			return internetConnector.InvalidateModem(ctx, event.Previous)
		case modem.ModemEventRemoved:
			return internetConnector.InvalidateModem(ctx, event.Modem)
		case modem.ModemEventSIMChanged:
			return internetConnector.ReconcileSIMChange(ctx, event.Modem)
		default:
			return nil
		}
	})
	if err != nil {
		return fmt.Errorf("subscribe Internet modem lifecycle: %w", err)
	}
	tasks.cleanups.Add(func(context.Context) error {
		unsubscribeInternetLifecycle()
		return nil
	})

	runtime.InternetConnector = internetConnector
	runtime.SetInternetConnections(internetConnector)
	runtime.SetAirplaneModeLifecycle(internetConnector)

	startNetworkRecovery(ctx, runtime, tasks)
	return nil
}

func startNetworkRecovery(ctx context.Context, runtime *Runtime, tasks *serverTasks) {
	registry, internetConnector := runtime.Registry, runtime.InternetConnector
	enableDisabledPolicy := modemtask.EnableDisabledPolicy(networkprefs.SkipEnableDisabledInAirplaneMode(runtime.NetworkPreferences))
	startupCtx, cancelStartup := context.WithTimeout(ctx, 15*time.Second)
	if err := modemtask.EnableDisabled(startupCtx, registry, enableDisabledPolicy); err != nil {
		slog.Error("enable disabled modems", "error", err)
	}
	if err := recoverInternetConnections(startupCtx, registry, internetConnector); err != nil {
		slog.Error("recover internet connections", "error", err)
	}
	cancelStartup()
	// Network recovery runs independently of official service authorization.
	tasks.start(ctx, "modem enable", func(ctx context.Context) error {
		return modemtask.RunEnableDisabled(ctx, registry, enableDisabledPolicy)
	})
	tasks.start(ctx, "always-on internet", func(ctx context.Context) error {
		internetConnector.RunAlwaysOn(ctx, registry)
		return nil
	})
	tasks.start(ctx, "default route recovery", internetConnector.RunDefaultRouteRecovery)
	tasks.start(ctx, "network preferences restore", func(ctx context.Context) error {
		return modemtask.Run(ctx, registry, runtime.NetworkPreferences.Restore)
	})
	tasks.start(ctx, "network registration restore", func(ctx context.Context) error {
		return appnetwork.RunRegistrationRestore(ctx, registry, runtime.Storage)
	})
}

func newInternetConnector(runtime *Runtime) (*internet.Connector, error) {
	proxyConfig := runtime.Store.ProxySettings()
	proxy := internet.NewProxy(internet.ProxyConfig{
		ListenAddress: proxyConfig.ListenAddress,
		HTTPPort:      proxyConfig.HTTPPort,
		SOCKS5Port:    proxyConfig.SOCKS5Port,
		Password:      proxyConfig.Password,
	})
	return internet.NewConnector(internet.ConnectorConfig{
		Proxy:              proxy,
		State:              runtime.Storage,
		NetworkPreferences: runtime.NetworkPreferences,
		Registry:           runtime.Registry,
	})
}

func recoverInternetConnections(ctx context.Context, registry *modem.Registry, connector *internet.Connector) error {
	modemMap, err := registry.Modems(ctx)
	if err != nil {
		return fmt.Errorf("list modems: %w", err)
	}
	return connector.Recover(ctx, slices.Collect(maps.Values(modemMap)))
}
