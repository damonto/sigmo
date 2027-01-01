package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/damonto/sigmo/internal/app/mcpauth"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
	appnetwork "github.com/damonto/sigmo/internal/app/network"
)

func (t *coreTools) registerNetworkStatus(c *Catalog) error {
	return AddTool(c, "network.read", ReadTool("get_network_status", "Get current network registration, operator, signal and radio technology"), modemID, t.getNetworkStatus)
}

func (t *coreTools) registerNetwork(c *Catalog) error {
	if err := AddTool(c, "network.read", ReadOpenWorldTool("list_networks", "Scan mobile networks"), modemID, t.listNetworks); err != nil {
		return err
	}
	if err := AddTool(c, "network.read", ReadTool("get_network_registration", "Get network registration mode"), modemID, t.getNetworkRegistration); err != nil {
		return err
	}
	if err := AddTool(c, "network.read", ReadTool("get_network_modes", "Get network modes"), modemID, t.getNetworkModes); err != nil {
		return err
	}
	if err := AddTool(c, "network.read", ReadTool("get_network_bands", "Get network bands"), modemID, t.getNetworkBands); err != nil {
		return err
	}
	if err := AddTool(c, "network.read", ReadTool("get_airplane_mode", "Get airplane mode"), modemID, t.getAirplaneMode); err != nil {
		return err
	}
	if err := AddGuardedTool(c, "network.register", WriteTool("set_network_registration", "Set network registration mode", false, true), networkRegistrationModemIDs, t.setNetworkRegistrationPolicy(), t.setNetworkRegistration); err != nil {
		return err
	}
	return AddGuardedTool(c, "network.power", WriteTool("set_airplane_mode", "Set airplane mode", true, true), airplaneModeModemIDs, t.airplaneModePolicy(), t.setAirplaneMode)
}

type networkStatusOutput struct {
	Switching          bool                                `json:"switching,omitempty" jsonschema:"a SIM change is in progress and the fields describe the last stable state"`
	RegistrationState  string                              `json:"registrationState" jsonschema:"current network registration state, including Idle, Searching, Home, Roaming, or Denied"`
	RegisteredOperator appmodem.RegisteredOperatorResponse `json:"registeredOperator" jsonschema:"registered operator; empty when not registered"`
	SignalQuality      uint32                              `json:"signalQuality" jsonschema:"signal quality as a percentage"`
	AccessTechnology   string                              `json:"accessTechnology" jsonschema:"current radio access technology"`
}

func (t *coreTools) getNetworkStatus(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (networkStatusOutput, error) {
	value, err := t.modems.Snapshot(ctx, input.ModemID)
	if err != nil {
		return networkStatusOutput{}, OperationError("get network status", err)
	}
	return networkStatusOutput{
		Switching:          value.Switching,
		RegistrationState:  value.RegistrationState,
		RegisteredOperator: value.RegisteredOperator,
		SignalQuality:      value.SignalQuality,
		AccessTechnology:   value.AccessTechnology,
	}, nil
}

type networksOutput struct {
	Networks []appnetwork.NetworkResponse `json:"networks" jsonschema:"mobile networks visible to the modem"`
}

func (t *coreTools) listNetworks(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (networksOutput, error) {
	values, err := t.network.ListNetworks(ctx, input.ModemID)
	if err != nil {
		return networksOutput{}, OperationError("list networks", err)
	}
	return networksOutput{Networks: append([]appnetwork.NetworkResponse{}, values...)}, nil
}

func (t *coreTools) getNetworkRegistration(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (*appnetwork.RegistrationResponse, error) {
	value, err := t.network.NetworkRegistration(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("get network registration", err)
	}
	return value, nil
}

func (t *coreTools) getNetworkModes(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (*appnetwork.ModesResponse, error) {
	value, err := t.network.NetworkModes(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("get network modes", err)
	}
	return value, nil
}

func (t *coreTools) getNetworkBands(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (*appnetwork.BandsResponse, error) {
	value, err := t.network.NetworkBands(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("get network bands", err)
	}
	return value, nil
}

func (t *coreTools) getAirplaneMode(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (*appnetwork.AirplaneModeResponse, error) {
	value, err := t.network.AirplaneModeValue(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("get airplane mode", err)
	}
	return value, nil
}

type networkRegistrationInput struct {
	ModemID      string                      `json:"modemId"`
	Mode         appnetwork.RegistrationMode `json:"mode" jsonschema:"automatic lets the modem choose its network; manual pins operatorCode"`
	OperatorCode string                      `json:"operatorCode,omitempty" jsonschema:"operator code from list_networks; required for manual mode"`
}

func (input networkRegistrationInput) request() appnetwork.SetRegistrationRequest {
	return appnetwork.SetRegistrationRequest{
		Mode:         appnetwork.RegistrationMode(strings.TrimSpace(string(input.Mode))),
		OperatorCode: strings.TrimSpace(input.OperatorCode),
	}
}

func networkRegistrationModemIDs(input networkRegistrationInput) []string {
	return []string{input.ModemID}
}

func (t *coreTools) setNetworkRegistrationPolicy() GuardedToolPolicy[networkRegistrationInput] {
	return GuardedToolPolicy[networkRegistrationInput]{
		Validate: func(ctx context.Context, input networkRegistrationInput) error {
			req := input.request()
			switch req.Mode {
			case appnetwork.RegistrationModeManual:
				if req.OperatorCode == "" {
					return NewToolError("invalid_request", "operatorCode is required for manual mode", nil)
				}
			case appnetwork.RegistrationModeAutomatic:
			default:
				return NewToolError("invalid_request", "mode must be automatic or manual", nil)
			}
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input networkRegistrationInput) string {
			req := input.request()
			if req.Mode == appnetwork.RegistrationModeAutomatic {
				return fmt.Sprintf("Let modem %q select its network automatically? This can interrupt mobile service.", input.ModemID)
			}
			return fmt.Sprintf("Register modem %q with operator %q? This can interrupt mobile service.", input.ModemID, req.OperatorCode)
		},
	}
}

func (t *coreTools) setNetworkRegistration(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input networkRegistrationInput) (successOutput, error) {
	if err := t.network.SetNetworkRegistration(ctx, input.ModemID, input.request()); err != nil {
		return successOutput{}, OperationError("set network registration", err)
	}
	return successOutput{Success: true}, nil
}

type airplaneModeInput struct {
	ModemID string `json:"modemId"`
	Enabled bool   `json:"enabled"`
}

func airplaneModeModemIDs(input airplaneModeInput) []string { return []string{input.ModemID} }

func (t *coreTools) airplaneModePolicy() GuardedToolPolicy[airplaneModeInput] {
	return GuardedToolPolicy[airplaneModeInput]{
		Validate: func(ctx context.Context, input airplaneModeInput) error {
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input airplaneModeInput) string {
			return fmt.Sprintf("Set airplane mode on modem %q to %t? This can interrupt mobile network, SMS, and IMS services.", input.ModemID, input.Enabled)
		},
	}
}

func (t *coreTools) setAirplaneMode(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input airplaneModeInput) (successOutput, error) {
	if err := t.network.UpdateAirplaneMode(ctx, input.ModemID, input.Enabled); err != nil {
		return successOutput{}, OperationError("set airplane mode", err)
	}
	return successOutput{Success: true}, nil
}
