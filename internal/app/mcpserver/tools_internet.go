package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	appconnectivity "github.com/damonto/sigmo/internal/app/connectivity"
	"github.com/damonto/sigmo/internal/app/mcpauth"
	internetcore "github.com/damonto/sigmo/internal/pkg/internet"
)

func (t *coreTools) registerInternet(c *Catalog) error {
	if err := AddTool(c, "internet.read", ReadTool("get_internet_connection", "Get Internet connection"), modemID, t.getInternetConnection); err != nil {
		return err
	}
	if err := AddTool(c, "internet.read", ReadOpenWorldTool("get_public_ip", "Get public IP"), modemID, t.getPublicIP); err != nil {
		return err
	}
	if err := AddGuardedTool(c, "internet.connect", WriteTool("connect_internet", "Connect mobile Internet", false, true), connectInternetModemIDs, t.connectInternetPolicy(), t.connectInternet); err != nil {
		return err
	}
	if err := AddGuardedTool(c, "internet.connect", WriteTool("disconnect_internet", "Disconnect mobile Internet", true, false), modemID, t.disconnectInternetPolicy(), t.disconnectInternet); err != nil {
		return err
	}
	return AddGuardedTool(c, "internet.configure", WriteTool("set_internet_preferences", "Set Internet preferences", true, true), internetPreferencesModemIDs, t.internetPreferencesPolicy(), t.setInternetPreferences)
}

type connectionOutput struct {
	DualDialEnabled   bool                              `json:"dualDialEnabled,omitempty" jsonschema:"whether two Internet PDNs are requested on this SIM"`
	SecondaryAPN      string                            `json:"secondaryAPN,omitempty" jsonschema:"user-supplied secondary APN, required for dual dial"`
	SecondaryProfile  *internetcore.SecondaryAPNProfile `json:"secondaryProfile,omitempty" jsonschema:"explicit secondary PDN settings with the password redacted"`
	DualDial          *appconnectivity.DualDialResponse `json:"dualDial,omitempty" jsonschema:"runtime status of both data paths and local multipath routing"`
	DualDialSupported bool                              `json:"dualDialSupported" jsonschema:"whether this modem supports USB QMAP dual dial"`

	Status          string      `json:"status" jsonschema:"connection state: connected or disconnected"`
	SessionID       string      `json:"sessionId" jsonschema:"identifier of the tracked Internet connection session; empty while disconnected"`
	APN             string      `json:"apn" jsonschema:"access point name used by the mobile data connection"`
	IPType          string      `json:"ipType" jsonschema:"requested bearer IP family, such as ipv4, ipv6, or ipv4v6"`
	APNUsername     string      `json:"apnUsername" jsonschema:"username configured for APN authentication; empty when unused"`
	APNPassword     string      `json:"apnPassword" jsonschema:"password configured for APN authentication; MCP responses redact this value"`
	APNAuth         string      `json:"apnAuth" jsonschema:"APN authentication method; empty when automatic or unused"`
	DefaultRoute    bool        `json:"defaultRoute" jsonschema:"whether this connection installs the system default route"`
	ProxyEnabled    bool        `json:"proxyEnabled" jsonschema:"whether Sigmo's local HTTP and SOCKS5 proxy is enabled for this connection"`
	AlwaysOn        bool        `json:"alwaysOn" jsonschema:"whether Sigmo should automatically restore this connection"`
	Proxy           proxyOutput `json:"proxy" jsonschema:"local proxy status and endpoints; MCP responses redact the password"`
	InterfaceName   string      `json:"interfaceName" jsonschema:"Linux network interface carrying the connection; empty while disconnected"`
	Bearer          uint64      `json:"bearer" jsonschema:"process-owned modem bearer identifier; zero while disconnected"`
	IPv4Addresses   []string    `json:"ipv4Addresses" jsonschema:"assigned IPv4 addresses in CIDR notation"`
	IPv6Addresses   []string    `json:"ipv6Addresses" jsonschema:"assigned IPv6 addresses in CIDR notation"`
	DNS             []string    `json:"dns" jsonschema:"DNS server addresses selected for the active connection"`
	CustomDNS       []string    `json:"customDNS" jsonschema:"configured DNS override; empty selects carrier DNS"`
	DurationSeconds uint32      `json:"durationSeconds" jsonschema:"elapsed connection duration in seconds"`
	TXBytes         uint64      `json:"txBytes" jsonschema:"bytes transmitted through this connection"`
	RXBytes         uint64      `json:"rxBytes" jsonschema:"bytes received through this connection"`
	RouteMetric     int         `json:"routeMetric" jsonschema:"metric used for routes installed by this connection"`
}

type proxyOutput struct {
	Enabled       bool   `json:"enabled" jsonschema:"whether the local proxy is running"`
	Username      string `json:"username" jsonschema:"username required by the local proxy; empty when the proxy is disabled"`
	Password      string `json:"password" jsonschema:"password required by the local proxy; MCP responses redact this value"`
	HTTPAddress   string `json:"httpAddress" jsonschema:"local HTTP proxy listen address; empty when unavailable"`
	SOCKS5Address string `json:"socks5Address" jsonschema:"local SOCKS5 proxy listen address; empty when unavailable"`
}

type publicIPOutput struct {
	IP           string `json:"ip" jsonschema:"public IP address observed for this modem connection"`
	Country      string `json:"country" jsonschema:"country associated with the public IP; empty when unavailable"`
	Organization string `json:"organization" jsonschema:"network organization associated with the public IP; empty when unavailable"`
	ISP          string `json:"isp,omitempty" jsonschema:"internet service provider associated with the public IP"`
}

// safeConnection copies only fields intended for MCP. Keep the password fields
// empty for compatibility with clients that expect them in the output schema.
func safeConnection(value *internetcore.Connection) *connectionOutput {
	if value == nil {
		value = &internetcore.Connection{}
	}
	var secondary *internetcore.SecondaryAPNProfile
	if profile := value.SecondaryProfile; profile != nil {
		secondary = &internetcore.SecondaryAPNProfile{
			IPType: profile.IPType, APNAuth: profile.APNAuth, APNUsername: profile.APNUsername,
		}
	}
	return &connectionOutput{
		DualDialEnabled:   value.DualDialEnabled,
		SecondaryAPN:      value.SecondaryAPN,
		SecondaryProfile:  secondary,
		DualDial:          appconnectivity.DualDialFromStatus(value.DualDial),
		DualDialSupported: value.DualDialSupported,
		Status:            value.Status,
		SessionID:         value.SessionID,
		APN:               value.APN,
		IPType:            value.IPType,
		APNUsername:       value.APNUsername,
		APNAuth:           value.APNAuth,
		DefaultRoute:      value.DefaultRoute,
		ProxyEnabled:      value.ProxyEnabled,
		AlwaysOn:          value.AlwaysOn,
		Proxy: proxyOutput{
			Enabled:       value.Proxy.Enabled,
			Username:      value.Proxy.Username,
			HTTPAddress:   value.Proxy.HTTPAddress,
			SOCKS5Address: value.Proxy.SOCKS5Address,
		},
		InterfaceName:   value.InterfaceName,
		Bearer:          value.Bearer,
		IPv4Addresses:   append([]string{}, value.IPv4Addresses...),
		IPv6Addresses:   append([]string{}, value.IPv6Addresses...),
		DNS:             append([]string{}, value.DNS...),
		CustomDNS:       append([]string{}, value.CustomDNS...),
		DurationSeconds: value.DurationSeconds,
		TXBytes:         value.TXBytes,
		RXBytes:         value.RXBytes,
		RouteMetric:     value.RouteMetric,
	}
}

func (t *coreTools) getInternetConnection(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (*connectionOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("find modem", err)
	}
	value, err := t.internet.Current(ctx, device)
	if err != nil {
		return nil, OperationError("get Internet connection", err)
	}
	return safeConnection(value), nil
}

func (t *coreTools) getPublicIP(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (publicIPOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return publicIPOutput{}, OperationError("find modem", err)
	}
	value, err := t.internet.Public(ctx, device)
	if err != nil {
		return publicIPOutput{}, OperationError("get public IP", err)
	}
	return publicIPOutput{IP: value.IP, Country: value.Country, Organization: value.Organization, ISP: value.ISP}, nil
}

type connectInternetInput struct {
	DualDialEnabled  bool                              `json:"dualDialEnabled,omitempty" jsonschema:"whether two Internet PDNs are requested on this SIM"`
	SecondaryAPN     string                            `json:"secondaryAPN,omitempty" jsonschema:"user-supplied secondary APN, required for dual dial"`
	SecondaryProfile *internetcore.SecondaryAPNProfile `json:"secondaryProfile,omitempty" jsonschema:"independent secondary PDN settings; omit to inherit primary settings"`

	ModemID      string   `json:"modemId"`
	APN          string   `json:"apn,omitempty"`
	IPType       string   `json:"ipType,omitempty"`
	APNUsername  string   `json:"apnUsername,omitempty"`
	APNPassword  string   `json:"apnPassword,omitempty"`
	APNAuth      string   `json:"apnAuth,omitempty"`
	CustomDNS    []string `json:"customDNS,omitzero" jsonschema:"DNS server IP addresses. Omit to keep the saved list, or pass an empty list to use carrier DNS."`
	DefaultRoute bool     `json:"defaultRoute"`
	ProxyEnabled bool     `json:"proxyEnabled"`
	AlwaysOn     bool     `json:"alwaysOn"`
}

func connectInternetModemIDs(input connectInternetInput) []string { return []string{input.ModemID} }

func connectPreferences(input connectInternetInput) internetcore.Preferences {
	return internetcore.Preferences{
		DualDialEnabled: input.DualDialEnabled, SecondaryAPN: input.SecondaryAPN,
		SecondaryProfile: input.SecondaryProfile,
		APN:              input.APN, IPType: input.IPType, APNUsername: input.APNUsername, APNPassword: input.APNPassword,
		APNAuth: input.APNAuth, DefaultRoute: input.DefaultRoute, ProxyEnabled: input.ProxyEnabled, AlwaysOn: input.AlwaysOn,
		CustomDNS: input.CustomDNS,
	}
}

func (t *coreTools) connectInternetPolicy() GuardedToolPolicy[connectInternetInput] {
	return GuardedToolPolicy[connectInternetInput]{
		Validate: func(ctx context.Context, input connectInternetInput) error {
			if err := internetcore.ValidatePreferences(connectPreferences(input)); err != nil {
				if errors.Is(err, internetcore.ErrInvalidCustomDNS) || errors.Is(err, internetcore.ErrSecondaryAPN) || errors.Is(err, internetcore.ErrSecondaryCredentials) {
					return NewToolError("invalid_request", err.Error(), err)
				}
				return NewToolError("invalid_request", "IP type or APN authentication method is unsupported", err)
			}
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input connectInternetInput) string {
			return fmt.Sprintf("Connect modem %q to the Internet using APN %q (dual dial: %t, secondary APN: %q, default route: %t, proxy: %t, DNS: %s)?", input.ModemID, input.APN, input.DualDialEnabled, input.SecondaryAPN, input.DefaultRoute, input.ProxyEnabled, dnsConfirmation(input.CustomDNS))
		},
	}
}

func (t *coreTools) connectInternet(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input connectInternetInput) (*connectionOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("find modem", err)
	}
	value, err := t.internet.Connect(ctx, device, connectPreferences(input))
	if err != nil {
		return nil, OperationError("connect Internet", err)
	}
	return safeConnection(value), nil
}

func (t *coreTools) disconnectInternetPolicy() GuardedToolPolicy[modemInput] {
	return GuardedToolPolicy[modemInput]{
		Validate: func(ctx context.Context, input modemInput) error {
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input modemInput) string {
			return fmt.Sprintf("Disconnect modem %q from the Internet? This can interrupt network access.", input.ModemID)
		},
	}
}

func (t *coreTools) disconnectInternet(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (successOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return successOutput{}, OperationError("find modem", err)
	}
	if err := t.internet.Disconnect(ctx, device); err != nil {
		return successOutput{}, OperationError("disconnect Internet", err)
	}
	return successOutput{Success: true}, nil
}

type internetPreferencesInput struct {
	ModemID      string   `json:"modemId"`
	DefaultRoute bool     `json:"defaultRoute"`
	ProxyEnabled bool     `json:"proxyEnabled"`
	AlwaysOn     bool     `json:"alwaysOn"`
	CustomDNS    []string `json:"customDNS,omitzero" jsonschema:"DNS server IP addresses. Omit to keep the saved list, or pass an empty list to use carrier DNS."`
}

func dnsConfirmation(servers []string) string {
	if servers == nil {
		return "saved settings"
	}
	if len(servers) == 0 {
		return "carrier DNS"
	}
	return strings.Join(servers, ", ")
}

func internetPreferencesModemIDs(input internetPreferencesInput) []string {
	return []string{input.ModemID}
}

func (t *coreTools) internetPreferencesPolicy() GuardedToolPolicy[internetPreferencesInput] {
	return GuardedToolPolicy[internetPreferencesInput]{
		Validate: func(ctx context.Context, input internetPreferencesInput) error {
			if _, err := internetcore.NormalizeCustomDNS(input.CustomDNS); err != nil {
				return NewToolError("invalid_request", err.Error(), err)
			}
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input internetPreferencesInput) string {
			return fmt.Sprintf("Update Internet preferences for modem %q (default route: %t, proxy: %t, always-on: %t, DNS: %s)? This can affect host connectivity.", input.ModemID, input.DefaultRoute, input.ProxyEnabled, input.AlwaysOn, dnsConfirmation(input.CustomDNS))
		},
	}
}

func (t *coreTools) setInternetPreferences(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input internetPreferencesInput) (*connectionOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("find modem", err)
	}
	value, err := t.internet.UpdatePreferences(ctx, device, internetcore.ConnectionPreferences{
		DefaultRoute: input.DefaultRoute, ProxyEnabled: input.ProxyEnabled, AlwaysOn: input.AlwaysOn, CustomDNS: input.CustomDNS,
	})
	if err != nil {
		return nil, OperationError("set Internet preferences", err)
	}
	return safeConnection(value), nil
}
