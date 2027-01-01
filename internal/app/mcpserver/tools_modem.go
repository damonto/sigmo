package mcpserver

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	appeuicc "github.com/damonto/sigmo/internal/app/euicc"
	"github.com/damonto/sigmo/internal/app/mcpauth"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
)

func (t *coreTools) registerModems(c *Catalog) error {
	if err := AddTool(c, "", ReadTool("list_authorized_modems", "List authorized modems"), nil, t.listAuthorizedModems); err != nil {
		return err
	}
	if err := AddTool(c, "modem.read", ReadTool("get_modem_status", "Get modem status"), modemID, t.getModemStatus); err != nil {
		return err
	}
	if err := AddTool(c, "sim.read", ReadTool("list_sim_cards", "List SIM cards"), modemID, t.listSIMCards); err != nil {
		return err
	}
	if err := AddTool(c, "sim.read", ReadTool("list_secure_elements", "List secure elements"), modemID, t.listSecureElements); err != nil {
		return err
	}
	if err := AddGuardedTool(c, "sim.switch", WriteTool("switch_sim_slot", "Switch SIM slot", true, false), simSlotModemIDs, t.switchSIMPolicy(), t.switchSIMSlot); err != nil {
		return err
	}
	return AddTool(c, "sim.update", WriteTool("update_msisdn", "Update locally stored SIM phone number", false, false), updateMSISDNModemIDs, t.updateMSISDN)
}

type authorizedModem struct {
	ID   string `json:"id" jsonschema:"modem IMEI; use this exact value as modemId in other tools"`
	Name string `json:"name" jsonschema:"configured modem alias, or the modem model when no alias is set"`
}

type modemsOutput struct {
	Modems []authorizedModem `json:"modems" jsonschema:"currently available modems within this API key grant"`
}

type modemStatus struct {
	Switching        bool   `json:"switching,omitempty" jsonschema:"a SIM change is in progress and the fields describe the last stable state"`
	ID               string `json:"id" jsonschema:"modem IMEI"`
	Name             string `json:"name" jsonschema:"configured modem alias, or the modem model when no alias is set"`
	Manufacturer     string `json:"manufacturer" jsonschema:"modem manufacturer reported by the device"`
	FirmwareRevision string `json:"firmwareRevision" jsonschema:"firmware revision reported by the modem"`
	HardwareRevision string `json:"hardwareRevision" jsonschema:"hardware revision reported by the modem"`
	State            string `json:"state" jsonschema:"current modem lifecycle state such as locked, registered, connected, or disabled"`
	UnlockRequired   string `json:"unlockRequired" jsonschema:"lock type currently preventing modem use; none when no unlock is required"`
	UnlockSupported  bool   `json:"unlockSupported" jsonschema:"whether Sigmo can unlock the current SIM PIN lock"`
}

type modemOutput struct {
	Modem modemStatus `json:"modem" jsonschema:"current device status of the requested modem"`
}

func (t *coreTools) listAuthorizedModems(ctx context.Context, _ *mcp.CallToolRequest, grant mcpauth.Grant, _ struct{}) (modemsOutput, error) {
	values, err := t.modems.ListIdentities(ctx)
	if err != nil {
		return modemsOutput{}, OperationError("list modems", err)
	}
	filtered := make([]authorizedModem, 0, len(values))
	for _, value := range values {
		if grant.AllowsModem(value.ID) {
			filtered = append(filtered, authorizedModem{ID: value.ID, Name: value.Name})
		}
	}
	return modemsOutput{Modems: filtered}, nil
}

func (t *coreTools) getModemStatus(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (modemOutput, error) {
	value, err := t.modems.Snapshot(ctx, input.ModemID)
	if err != nil {
		return modemOutput{}, OperationError("get modem status", err)
	}
	return modemOutput{Modem: modemStatus{
		Switching:        value.Switching,
		ID:               value.ID,
		Name:             value.Name,
		Manufacturer:     value.Manufacturer,
		FirmwareRevision: value.FirmwareRevision,
		HardwareRevision: value.HardwareRevision,
		State:            value.State,
		UnlockRequired:   value.UnlockRequired,
		UnlockSupported:  value.UnlockSupported,
	}}, nil
}

type simCardsOutput struct {
	Switching bool                    `json:"switching,omitempty" jsonschema:"a SIM change is in progress and the slots describe the last stable state"`
	SIMs      []appmodem.SlotResponse `json:"sims" jsonschema:"SIM cards reported by the modem"`
}

func (t *coreTools) listSIMCards(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (simCardsOutput, error) {
	value, err := t.modems.Modem(ctx, input.ModemID)
	if err != nil {
		return simCardsOutput{}, OperationError("list SIM cards", err)
	}
	sims := value.Slots
	if len(sims) == 0 && value.SIM.Identifier != "" {
		sims = []appmodem.SlotResponse{value.SIM}
	} else if sims == nil {
		sims = []appmodem.SlotResponse{}
	}
	return simCardsOutput{SIMs: sims, Switching: value.Switching}, nil
}

func (t *coreTools) listSecureElements(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (*appeuicc.SEsResponse, error) {
	value, err := t.euicc.SecureElements(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("list secure elements", err)
	}
	return value, nil
}

type simSlotInput struct {
	ModemID string `json:"modemId"`
	Slot    uint32 `json:"slot"`
}

func simSlotModemIDs(input simSlotInput) []string { return []string{input.ModemID} }

func (t *coreTools) switchSIMPolicy() GuardedToolPolicy[simSlotInput] {
	return GuardedToolPolicy[simSlotInput]{
		Validate: func(ctx context.Context, input simSlotInput) error {
			if input.Slot == 0 {
				return NewToolError("invalid_request", "SIM slot is required", nil)
			}
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input simSlotInput) string {
			return fmt.Sprintf("Switch modem %q to SIM slot %d? This can interrupt mobile network, SMS, and IMS services.", input.ModemID, input.Slot)
		},
	}
}

func (t *coreTools) switchSIMSlot(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input simSlotInput) (successOutput, error) {
	if err := t.modems.SwitchSIM(ctx, input.ModemID, input.Slot); err != nil {
		return successOutput{}, OperationError("switch SIM slot", err)
	}
	return successOutput{Success: true}, nil
}

type updateMSISDNInput struct {
	ModemID string `json:"modemId"`
	Number  string `json:"number"`
}

func updateMSISDNModemIDs(input updateMSISDNInput) []string { return []string{input.ModemID} }

func (t *coreTools) updateMSISDN(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input updateMSISDNInput) (successOutput, error) {
	if err := t.modems.UpdateNumber(ctx, input.ModemID, input.Number); err != nil {
		return successOutput{}, OperationError("update SIM phone number", err)
	}
	return successOutput{Success: true}, nil
}
