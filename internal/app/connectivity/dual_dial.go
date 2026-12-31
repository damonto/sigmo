package connectivity

import "github.com/damonto/sigmo/internal/pkg/internet"

// DialPathResponse contains only connection metadata and interface counters.
type DialPathResponse struct {
	APN           string   `json:"apn" jsonschema:"negotiated access point name"`
	InterfaceName string   `json:"interfaceName" jsonschema:"Linux mux device"`
	IPv4Addresses []string `json:"ipv4Addresses" jsonschema:"IPv4 addresses in CIDR notation"`
	IPv6Addresses []string `json:"ipv6Addresses" jsonschema:"IPv6 addresses in CIDR notation"`
	Connected     bool     `json:"connected" jsonschema:"whether the tracked mux has a connected WDS family"`
	RXBytes       uint64   `json:"rxBytes" jsonschema:"received session bytes"`
	TXBytes       uint64   `json:"txBytes" jsonschema:"transmitted session bytes"`
}

// DualDialResponse reports policy eligibility for each address family separately.
type DualDialResponse struct {
	Primary   DialPathResponse `json:"primary" jsonschema:"primary Internet PDN"`
	Secondary DialPathResponse `json:"secondary" jsonschema:"secondary Internet PDN"`
	IPv4      string           `json:"ipv4" jsonschema:"IPv4 multipath status or fallback reason"`
	IPv6      string           `json:"ipv6" jsonschema:"IPv6 multipath status or fallback reason"`
}

// DualDialFromStatus exposes the same credential-free path details to HTTP and MCP.
func DualDialFromStatus(status *internet.DualDialStatus) *DualDialResponse {
	if status == nil {
		return nil
	}
	return &DualDialResponse{
		Primary:   dialPathResponse(status.Primary),
		Secondary: dialPathResponse(status.Secondary),
		IPv4:      dialPolicyName(status.IPv4),
		IPv6:      dialPolicyName(status.IPv6),
	}
}

func dialPolicyName(status internet.DialPolicyStatus) string {
	switch status {
	case internet.DialUnavailable:
		return "unavailable"
	case internet.DialActive:
		return "active"
	case internet.DialDefaultConflict:
		return "defaultConflict"
	case internet.DialRouteConflict:
		return "routeConflict"
	case internet.DialHashConflict:
		return "hashConflict"
	default:
		return "unknown"
	}
}

func dialPathResponse(path internet.DialPath) DialPathResponse {
	return DialPathResponse{
		APN:           path.APN,
		InterfaceName: path.InterfaceName,
		IPv4Addresses: append([]string{}, path.IPv4Addresses...),
		IPv6Addresses: append([]string{}, path.IPv6Addresses...),
		Connected:     path.Connected,
		RXBytes:       path.RXBytes,
		TXBytes:       path.TXBytes,
	}
}
