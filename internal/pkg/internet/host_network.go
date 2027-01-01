package internet

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/damonto/sigmo/internal/pkg/netlink"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

// hostNetwork owns process-wide proxy bindings and the host routing and DNS
// configuration. Interface cleanup is serialized with default route handoff.
type hostNetwork struct {
	routeMu     sync.Mutex
	routes      defaultRouteOps
	systemDNS   systemDNSResolver
	state       *storage.Store
	persistence connectionStateStore

	proxyMu sync.Mutex
	proxy   *Proxy
}

// lockRoutes protects host-wide route changes and their tracked ownership.
// Callers acquire the modem lock first and never hold this lock across PDN setup.
func (c *hostNetwork) lockRoutes() func() {
	c.routeMu.Lock()
	return c.routeMu.Unlock
}

func (c *hostNetwork) proxyInstance() *Proxy {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()

	return c.proxy
}

func (c *hostNetwork) routeOperationSet() defaultRouteOps {
	if c == nil {
		return defaultRouteOperations()
	}
	return c.routes.withDefaults()
}

func (c *hostNetwork) updateProxyConfig(cfg ProxyConfig) error {
	c.proxyMu.Lock()
	if c.proxy == nil {
		c.proxy = NewProxy(cfg)
		c.proxyMu.Unlock()
		return nil
	}
	proxy := c.proxy
	c.proxyMu.Unlock()
	return proxy.UpdateConfig(cfg)
}

func (c *hostNetwork) syncProxyPreference(ctx context.Context, modemID string, interfaceName string, dns []string, prefs Preferences) error {
	proxy := c.proxyInstance()
	if proxy == nil {
		if prefs.ProxyEnabled {
			return ErrProxyNotConfigured
		}
		return nil
	}
	if !prefs.ProxyEnabled {
		return c.cleanupProxy(ctx, modemID, interfaceName)
	}
	_, err := proxy.Register(ProxyBinding{Username: modemID, InterfaceName: interfaceName, DNS: dns})
	return err
}

func (c *hostNetwork) cleanupProxy(ctx context.Context, modemID string, interfaceNames ...string) error {
	var err error
	for _, name := range interfaceNames {
		err = errors.Join(err, c.persistence.deleteProxyStateForModem(ctx, modemID, name))
	}
	if proxy := c.proxyInstance(); proxy != nil {
		err = errors.Join(err, proxy.Unregister(modemID))
	}
	return err
}

// A SIM handoff can leave the original interface behind after the modem's
// proxy has already moved to the new primary interface.
func (c *hostNetwork) cleanupSupersededProxy(ctx context.Context, modemID, previous, current string) error {
	if previous == "" || previous == current {
		return nil
	}
	err := c.persistence.deleteProxyStateForModem(ctx, modemID, previous)
	if proxy := c.proxyInstance(); proxy != nil {
		if binding, ok := proxy.bindingForUser(modemID); ok && binding.InterfaceName == previous {
			err = errors.Join(err, proxy.Unregister(modemID))
		}
	}
	return err
}

func (c *hostNetwork) cleanupProxyForModem(ctx context.Context, modemID string, observed ...string) error {
	names, err := c.persistence.proxyInterfacesForModem(ctx, modemID)
	if err != nil {
		names = observed
	}
	return errors.Join(err, c.cleanupProxy(ctx, modemID, names...))
}

func (c *hostNetwork) cleanupStaleConnectionState(ctx context.Context, modemID string, interfaceNames ...string) error {
	err := c.cleanupProxyForModem(ctx, modemID, interfaceNames...)
	routeErr := restoreStaleDefaultRouteStatesWithStore(ctx, c.persistence, routeStateRestoreTarget{modemID: modemID, interfaceNames: interfaceNames}, c.routeOperationSet())
	if routeErr == nil {
		c.releaseModemSystemDNS(ctx, modemID)
	}
	err = errors.Join(err, routeErr)
	for _, interfaceName := range interfaceNames {
		if strings.TrimSpace(interfaceName) == "" {
			continue
		}
		err = errors.Join(err, netlink.FlushAddresses(interfaceName))
	}
	return err
}
