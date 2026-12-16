package websheet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

func parseAllowedURL(ctx context.Context, raw string, allowPrivate bool, lookupNetIP func(context.Context, string, string) ([]netip.Addr, error)) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("%w: URL is required", ErrUnsafeURL)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse websheet URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("%w: scheme %q", ErrUnsafeURL, parsed.Scheme)
	}
	host := parsed.Hostname()
	if host == "" {
		return nil, fmt.Errorf("%w: host is required", ErrUnsafeURL)
	}
	if allowPrivate {
		return parsed, nil
	}
	if _, err := allowedHostAddresses(ctx, host, lookupNetIP); err != nil {
		return nil, err
	}
	return parsed, nil
}

func newWebsheetHTTPClient(base *http.Client, allowPrivate bool, lookupNetIP func(context.Context, string, string) ([]netip.Addr, error)) (*http.Client, error) {
	client := &http.Client{Timeout: defaultClientTimeout}
	if base != nil {
		*client = *base
		if client.Timeout == 0 {
			client.Timeout = defaultClientTimeout
		}
	}
	if allowPrivate {
		return client, nil
	}

	baseTransport := client.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	transport, ok := baseTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("configure websheet HTTP client: transport %T cannot enforce address validation", baseTransport)
	}
	transport = transport.Clone()
	dialContext := transport.DialContext
	if dialContext == nil {
		dialContext = (&net.Dialer{}).DialContext
	}
	transport.Proxy = nil
	transport.DialContext = validatedDialContext(lookupNetIP, dialContext)
	//lint:ignore SA1019 Clear the legacy TLS hook so HTTPS cannot bypass address validation in DialContext.
	transport.DialTLS = nil
	transport.DialTLSContext = nil
	client.Transport = transport
	return client, nil
}

func validatedDialContext(lookupNetIP func(context.Context, string, string) ([]netip.Addr, error), dialContext func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("parse websheet dial address %q: %w", address, err)
		}
		addresses, err := allowedHostAddresses(ctx, host, lookupNetIP)
		if err != nil {
			return nil, err
		}
		var dialErr error
		for _, addr := range addresses {
			conn, err := dialContext(ctx, ipNetwork(network, addr), net.JoinHostPort(addr.String(), port))
			if err == nil {
				return conn, nil
			}
			dialErr = errors.Join(dialErr, err)
			if ctx.Err() != nil {
				break
			}
		}
		return nil, fmt.Errorf("dial websheet host %q: %w", host, dialErr)
	}
}

func allowedHostAddresses(ctx context.Context, host string, lookupNetIP func(context.Context, string, string) ([]netip.Addr, error)) ([]netip.Addr, error) {
	if isLocalHostname(host) {
		return nil, fmt.Errorf("%w: local host %q", ErrUnsafeURL, host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		if unsafeIP(addr) {
			return nil, fmt.Errorf("%w: private address %q", ErrUnsafeURL, host)
		}
		return []netip.Addr{addr}, nil
	}

	var addresses []netip.Addr
	var err error
	if lookupNetIP != nil {
		addresses, err = lookupNetIP(ctx, "ip", host)
	} else {
		addresses, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	if err != nil {
		return nil, fmt.Errorf("resolve websheet host: %w", err)
	}
	result := make([]netip.Addr, 0, len(addresses))
	for _, addr := range addresses {
		if !addr.IsValid() {
			continue
		}
		addr = addr.Unmap()
		if unsafeIP(addr) {
			return nil, fmt.Errorf("%w: private address %q", ErrUnsafeURL, host)
		}
		result = append(result, addr)
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("resolve websheet host %q: no addresses returned", host)
	}
	return result, nil
}

func ipNetwork(network string, addr netip.Addr) string {
	if !strings.HasPrefix(network, "tcp") {
		return network
	}
	if addr.Is6() {
		return "tcp6"
	}
	return "tcp4"
}

func isLocalHostname(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

func unsafeIP(ip netip.Addr) bool {
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}
