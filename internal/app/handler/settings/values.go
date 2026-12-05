package settings

import (
	"maps"
	"slices"
	"strings"

	"github.com/damonto/sigmo/internal/pkg/internet"
	"github.com/damonto/sigmo/internal/pkg/notify"
	appsettings "github.com/damonto/sigmo/internal/pkg/settings"
)

func applyAuthSettings(current *appsettings.Settings, auth appsettings.Auth) error {
	current.Auth = auth
	return validateSettings(*current)
}

func responseFromSettings(current appsettings.Settings) Response {
	return Response{
		Schema: settingsSchema(),
		Values: valuesFromSettings(current),
	}
}

func valuesFromSettings(current appsettings.Settings) Values {
	return Values{
		Auth:          authValuesFromSettings(current.Auth),
		Notifications: current.Notifications,
		Proxy:         proxyValuesFromSettings(current.ProxySettings()),
		Channels:      channelValuesFromSettings(current.Channels),
	}
}

func normalizeAuthValues(auth UpdateAuthRequest) UpdateAuthRequest {
	auth.Mode = strings.TrimSpace(auth.Mode)
	auth.OTPChannels = normalizeNames(trimStringSlice(auth.OTPChannels))
	// The issuer is an exact identifier; a trailing slash can be significant.
	auth.OIDCIssuer = strings.TrimSpace(auth.OIDCIssuer)
	auth.OIDCClientID = strings.TrimSpace(auth.OIDCClientID)
	auth.OIDCAllowedSubjects = normalizeNames(trimStringSlice(auth.OIDCAllowedSubjects))
	auth.AccessTeamDomain = strings.TrimRight(strings.TrimSpace(auth.AccessTeamDomain), "/")
	auth.AccessAudience = strings.TrimSpace(auth.AccessAudience)
	auth.AccessAllowedSubjects = normalizeNames(trimStringSlice(auth.AccessAllowedSubjects))
	return auth
}

func authSettingsFromRequest(current appsettings.Auth, req UpdateAuthRequest) appsettings.Auth {
	secret := req.OIDCClientSecret
	if secret == "" && current.OIDC.Issuer == req.OIDCIssuer && current.OIDC.ClientID == req.OIDCClientID {
		secret = current.OIDC.ClientSecret
	}
	return appsettings.Auth{
		Mode: req.Mode, SessionMaxDays: req.SessionMaxDays,
		OTP:              appsettings.OTP{Channels: req.OTPChannels},
		OIDC:             appsettings.OIDC{Issuer: req.OIDCIssuer, ClientID: req.OIDCClientID, ClientSecret: secret, AllowedSubjects: req.OIDCAllowedSubjects},
		CloudflareAccess: appsettings.CloudflareAccess{TeamDomain: req.AccessTeamDomain, Audience: req.AccessAudience, AllowedSubjects: req.AccessAllowedSubjects},
	}
}

func authValuesFromSettings(auth appsettings.Auth) AuthValues {
	return AuthValues{Mode: auth.Mode, SessionMaxDays: auth.SessionMaxDays,
		OTPChannels: slices.Clone(auth.OTP.Channels), OIDCIssuer: auth.OIDC.Issuer, OIDCClientID: auth.OIDC.ClientID, OIDCAllowedSubjects: slices.Clone(auth.OIDC.AllowedSubjects),
		AccessTeamDomain: auth.CloudflareAccess.TeamDomain, AccessAudience: auth.CloudflareAccess.Audience, AccessAllowedSubjects: slices.Clone(auth.CloudflareAccess.AllowedSubjects)}
}

func normalizeProxyValues(proxy ProxyValues) ProxyValues {
	proxy.ListenAddress = strings.TrimSpace(proxy.ListenAddress)
	return proxy
}

func proxySettingsFromValues(proxy ProxyValues) *appsettings.Proxy {
	return &appsettings.Proxy{
		ListenAddress: proxy.ListenAddress,
		HTTPPort:      proxy.HTTPPort,
		SOCKS5Port:    proxy.SOCKS5Port,
		Password:      proxy.Password,
	}
}

func proxyValuesFromSettings(proxy appsettings.Proxy) ProxyValues {
	return ProxyValues{
		ListenAddress: proxy.ListenAddress,
		HTTPPort:      proxy.HTTPPort,
		SOCKS5Port:    proxy.SOCKS5Port,
		Password:      proxy.Password,
	}
}

func normalizeChannelValue(channel ChannelValues) ChannelValues {
	channel.Endpoint = strings.TrimSpace(channel.Endpoint)
	channel.BotToken = strings.TrimSpace(channel.BotToken)
	channel.Recipients = trimStringSlice(channel.Recipients)
	channel.Headers = trimHeaders(channel.Headers)
	channel.SMTPHost = strings.TrimSpace(channel.SMTPHost)
	channel.SMTPUsername = strings.TrimSpace(channel.SMTPUsername)
	channel.SMTPPassword = strings.TrimSpace(channel.SMTPPassword)
	channel.From = strings.TrimSpace(channel.From)
	channel.TLSPolicy = strings.ToLower(strings.TrimSpace(channel.TLSPolicy))
	return channel
}

// providerFields keeps the same field allowlist for requests and responses.
func (c ChannelValues) providerFields(kind string) ChannelValues {
	switch kind {
	case "telegram":
		return ChannelValues{Endpoint: c.Endpoint, BotToken: c.BotToken, Recipients: c.Recipients}
	case "bark":
		return ChannelValues{Endpoint: c.Endpoint, Recipients: c.Recipients}
	case "gotify":
		return ChannelValues{Endpoint: c.Endpoint, Recipients: c.Recipients, Priority: c.Priority}
	case "sc3", "lark", "wecom":
		return ChannelValues{Endpoint: c.Endpoint}
	case "http":
		return ChannelValues{Endpoint: c.Endpoint, Headers: c.Headers}
	case "email":
		return ChannelValues{
			SMTPHost: c.SMTPHost, SMTPPort: c.SMTPPort,
			SMTPUsername: c.SMTPUsername, SMTPPassword: c.SMTPPassword,
			From: c.From, Recipients: c.Recipients, TLSPolicy: c.TLSPolicy, SSL: c.SSL,
		}
	default:
		return ChannelValues{}
	}
}

func (c ChannelValues) settings(kind, name string, enabled bool) appsettings.Channel {
	return appsettings.Channel{
		Type: kind, Name: name, Enabled: enabled,
		Endpoint: c.Endpoint, BotToken: c.BotToken, Recipients: normalizeRecipients(c.Recipients),
		Headers: c.Headers, Priority: c.Priority,
		SMTPHost: c.SMTPHost, SMTPPort: c.SMTPPort,
		SMTPUsername: c.SMTPUsername, SMTPPassword: c.SMTPPassword,
		From: c.From, TLSPolicy: c.TLSPolicy, SSL: c.SSL,
	}
}

func channelValuesFromSettings(channels map[string]appsettings.Channel) map[string]ChannelResource {
	values := make(map[string]ChannelResource, len(channels))
	for id, channel := range channels {
		values[id] = ChannelResource{
			Type: channel.Type, Name: channel.Name, Enabled: channel.Enabled,
			ChannelValues: channelSettingsValues(channel),
		}
	}
	return values
}

func channelSettingsValues(channel appsettings.Channel) ChannelValues {
	values := ChannelValues{
		Endpoint: channel.Endpoint, BotToken: channel.BotToken, Recipients: channel.Recipients.Strings(),
		Headers: maps.Clone(channel.Headers), Priority: channel.Priority,
		SMTPHost: channel.SMTPHost, SMTPPort: channel.SMTPPort,
		SMTPUsername: channel.SMTPUsername, SMTPPassword: channel.SMTPPassword,
		From: channel.From, TLSPolicy: channel.TLSPolicy, SSL: channel.SSL,
	}
	return values.providerFields(channel.Type)
}

func normalizeNames(names []string) []string {
	seen := make(map[string]struct{}, len(names))
	var normalized []string
	for _, name := range names {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		normalized = append(normalized, name)
	}
	slices.Sort(normalized)
	return normalized
}

func trimStringSlice(values []string) []string {
	trimmed := slices.Clone(values)
	for i := range trimmed {
		trimmed[i] = strings.TrimSpace(trimmed[i])
	}
	return trimmed
}

func normalizeRecipients(recipients []string) appsettings.Recipients {
	normalized := make(appsettings.Recipients, 0, len(recipients))
	for _, recipient := range recipients {
		normalized = append(normalized, appsettings.Recipient(recipient))
	}
	return normalized
}

func trimHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	trimmed := make(map[string]string, len(headers))
	for key, value := range headers {
		trimmed[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return trimmed
}

func validateSettings(current appsettings.Settings) error {
	return validateSettingsWithOptions(current, appsettings.ValidationOptions{})
}

func validateSettingsWithOptions(current appsettings.Settings, options appsettings.ValidationOptions) error {
	if err := current.ValidateWithOptions(options); err != nil {
		return err
	}
	targets := append(slices.Clone(current.Notifications.Channels), current.Auth.OTP.Channels...)
	_, err := notify.ForChannels(&current, targets)
	return err
}

func internetProxyConfig(current appsettings.Settings) internet.ProxyConfig {
	proxy := current.ProxySettings()
	return internet.ProxyConfig{
		ListenAddress: proxy.ListenAddress,
		HTTPPort:      proxy.HTTPPort,
		SOCKS5Port:    proxy.SOCKS5Port,
		Password:      proxy.Password,
	}
}
