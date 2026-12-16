package server

import (
	"context"

	appconnectivity "github.com/damonto/sigmo/internal/app/connectivity"
	appesim "github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/app/feature"
	"github.com/damonto/sigmo/internal/app/forwarder"
	"github.com/damonto/sigmo/internal/app/mcpserver"
	"github.com/damonto/sigmo/internal/app/modemstatus"
	"github.com/damonto/sigmo/internal/app/router"
	"github.com/damonto/sigmo/internal/pkg/internet"
	"github.com/damonto/sigmo/internal/pkg/license"
	"github.com/damonto/sigmo/internal/pkg/lpa"
	"github.com/damonto/sigmo/internal/pkg/message"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/networkprefs"
	"github.com/damonto/sigmo/internal/pkg/reminder"
	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/sigmo/internal/pkg/storage"
	"github.com/damonto/sigmo/internal/pkg/ussd"
	"github.com/damonto/sigmo/internal/pkg/webpush"
)

// Cleanup releases an extension resource during shutdown.
type Cleanup func(context.Context) error

// Runtime holds shared services and extension points for server startup.
type Runtime struct {
	Store               *settings.Store
	Registry            *modem.Registry
	InternetConnector   *internet.Connector
	LPAClients          *lpa.Pool
	internetConnections appconnectivity.InternetConnections
	Relay               *forwarder.Relay
	NetworkPreferences  *networkprefs.Store
	Storage             *storage.Store
	WebPush             *webpush.Client
	Reminders           *reminder.Scheduler
	ESIM                *appesim.Service
	License             *license.Controller
	Policy              feature.Policy

	messageRoute          message.Route
	ussdRoute             ussd.Route
	modemOverview         []modemstatus.Extension
	mcpTools              []mcpserver.Extension
	routes                []router.Extension
	cleanups              cleanupStack
	features              []feature.Name
	airplaneModeLifecycle appconnectivity.AirplaneModeLifecycle
}

func (r *Runtime) SetInternetConnections(connections appconnectivity.InternetConnections) {
	r.internetConnections = connections
}

func (r *Runtime) SetMessageRoute(route message.Route) {
	r.messageRoute = route
}

func (r *Runtime) SetUSSDRoute(route ussd.Route) {
	r.ussdRoute = route
}

func (r *Runtime) SetAirplaneModeLifecycle(lifecycle appconnectivity.AirplaneModeLifecycle) {
	r.airplaneModeLifecycle = lifecycle
}

func (r *Runtime) AddModemOverview(extensions ...modemstatus.Extension) {
	r.modemOverview = append(r.modemOverview, extensions...)
}

func (r *Runtime) AddMCPTools(extensions ...mcpserver.Extension) {
	r.mcpTools = append(r.mcpTools, extensions...)
}

func (r *Runtime) AddRoute(route router.Extension) {
	r.routes = append(r.routes, route)
}

// AddCleanup registers callbacks to run in reverse order once runners stop.
func (r *Runtime) AddCleanup(cleanups ...Cleanup) {
	for _, cleanup := range cleanups {
		r.cleanups.Add(cleanup)
	}
}

// close releases extension-owned resources after all background tasks stop.
func (r *Runtime) close(ctx context.Context) error {
	return r.cleanups.Close(ctx)
}

func (r *Runtime) AddFeatures(features ...feature.Name) {
	r.features = append(r.features, features...)
}
