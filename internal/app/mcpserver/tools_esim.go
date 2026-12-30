package mcpserver

import (
	"context"
	"fmt"
	"strings"

	elpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	appesim "github.com/damonto/sigmo/internal/app/esim"
	"github.com/damonto/sigmo/internal/app/mcpauth"
	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
)

func (t *coreTools) registerESIM(c *Catalog) error {
	if err := AddTool(c, "esim.read", ReadTool("list_esim_profiles", "List eSIM profiles"), modemID, t.listESIMProfiles); err != nil {
		return err
	}
	if err := AddTool(c, "esim.read", ReadOpenWorldTool("discover_esim_profiles", "Discover eSIM profiles"), esimSEModemIDs, t.discoverESIMProfiles); err != nil {
		return err
	}
	if err := AddTool(c, "esim.download", WriteTool("download_esim_profile", "Download eSIM profile", false, true), downloadESIMModemIDs, t.downloadESIMProfile); err != nil {
		return err
	}
	if err := AddGuardedTool(c, "esim.manage", WriteTool("enable_esim_profile", "Enable eSIM profile", true, false), esimProfileModemIDs, t.enableESIMPolicy(), t.enableESIMProfile); err != nil {
		return err
	}
	if err := AddTool(c, "esim.manage", WriteTool("rename_esim_profile", "Rename eSIM profile", true, false), renameESIMModemIDs, t.renameESIMProfile); err != nil {
		return err
	}
	return AddGuardedTool(c, "esim.delete", WriteTool("delete_esim_profile", "Delete eSIM profile", true, false), esimProfileModemIDs, t.deleteESIMPolicy(), t.deleteESIMProfile)
}

func (t *coreTools) listESIMProfiles(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input modemInput) (*appesim.Inventory, error) {
	value, err := t.esim.Profiles(ctx, input.ModemID)
	if err != nil {
		return nil, OperationError("list eSIM profiles", err)
	}
	return value, nil
}

type esimSEInput struct {
	ModemID string `json:"modemId"`
	SEID    string `json:"seId"`
}

func esimSEModemIDs(input esimSEInput) []string { return []string{input.ModemID} }

type discoveriesOutput struct {
	Profiles []appesim.Discovery `json:"profiles" jsonschema:"profiles advertised by the eSIM discovery service"`
}

func (t *coreTools) discoverESIMProfiles(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input esimSEInput) (discoveriesOutput, error) {
	values, err := t.esim.DiscoverProfiles(ctx, input.ModemID, input.SEID)
	if err != nil {
		return discoveriesOutput{}, OperationError("discover eSIM profiles", err)
	}
	return discoveriesOutput{Profiles: append([]appesim.Discovery{}, values...)}, nil
}

type downloadESIMInput struct {
	ModemID    string `json:"modemId"`
	SEID       string `json:"seId"`
	SMDP       string `json:"smdp"`
	MatchingID string `json:"matchingId,omitempty"`
}

func downloadESIMModemIDs(input downloadESIMInput) []string { return []string{input.ModemID} }

type downloadESIMOutput struct {
	Success             bool `json:"success" jsonschema:"whether the profile was installed"`
	NotificationPending bool `json:"notificationPending,omitempty" jsonschema:"the carrier still needs to receive the installation notification"`
	RecordNotSaved      bool `json:"recordNotSaved,omitempty" jsonschema:"the eSIM was installed but its download information could not be saved"`
}

func (t *coreTools) downloadESIMProfile(ctx context.Context, req *mcp.CallToolRequest, _ mcpauth.Grant, input downloadESIMInput) (downloadESIMOutput, error) {
	activationCode, err := t.esim.ActivationCode(ctx, input.ModemID, input.SMDP, input.MatchingID)
	if err != nil {
		return downloadESIMOutput{}, OperationError("prepare eSIM download", err)
	}
	var interactionErr error
	opts := elpa.DownloadOptions{
		Confirm: func(ctx context.Context, info *sgp22.ProfileInfo, strong bool) error {
			if strong {
				interactionErr = NewToolError("interaction_required", "this profile requires strong user confirmation", nil)
				return elpa.ErrPostponed
			}
			message := fmt.Sprintf("Install eSIM profile %q from %q with ICCID %s?", info.ProfileName, info.ServiceProviderName, info.ICCID.String())
			result, elicitErr := req.Session.Elicit(ctx, &mcp.ElicitParams{Message: message, RequestedSchema: booleanSchema("accept", "Confirm profile installation")})
			if elicitErr != nil {
				interactionErr = NewToolError("interaction_required", "the MCP client must support form elicitation for eSIM download", elicitErr)
				return elpa.ErrPostponed
			}
			if result == nil {
				interactionErr = NewToolError("interaction_required", "the MCP client returned no eSIM download confirmation", nil)
				return elpa.ErrPostponed
			}
			accepted, _ := result.Content["accept"].(bool)
			if result.Action != "accept" || !accepted {
				interactionErr = NewToolError("cancelled", "eSIM download was not confirmed", nil)
				if result.Action == "decline" || result.Action == "accept" {
					return elpa.ErrRejected
				}
				return elpa.ErrPostponed
			}
			return nil
		},
		GetConfirmationCode: func(ctx context.Context) (string, error) {
			result, elicitErr := req.Session.Elicit(ctx, &mcp.ElicitParams{Message: "Enter the eSIM confirmation code.", RequestedSchema: stringSchema("code", "Confirmation code")})
			if elicitErr != nil {
				interactionErr = NewToolError("interaction_required", "the MCP client must support form elicitation for confirmation codes", elicitErr)
				return "", interactionErr
			}
			if result == nil {
				interactionErr = NewToolError("interaction_required", "the MCP client returned no confirmation code response", nil)
				return "", interactionErr
			}
			if result.Action != "accept" {
				interactionErr = NewToolError("cancelled", "confirmation code entry was cancelled", nil)
				return "", interactionErr
			}
			code, _ := result.Content["code"].(string)
			code = strings.TrimSpace(code)
			if code == "" {
				interactionErr = NewToolError("interaction_required", "a non-empty eSIM confirmation code is required", nil)
			}
			return code, interactionErr
		},
	}
	result, downloadErr := t.esim.DownloadProfile(ctx, input.ModemID, input.SEID, activationCode, appesim.DownloadOptions{Interaction: opts})
	if interactionErr != nil {
		return downloadESIMOutput{}, interactionErr
	}
	if downloadErr != nil {
		return downloadESIMOutput{}, OperationError("download eSIM profile", downloadErr)
	}
	return downloadESIMOutput{
		Success:             true,
		NotificationPending: result.NotificationError != nil,
		RecordNotSaved:      result.RecordNotSaved,
	}, nil
}

func booleanSchema(name string, description string) map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{name: map[string]any{"type": "boolean", "description": description}}, "required": []string{name}}
}

func stringSchema(name string, description string) map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{name: map[string]any{"type": "string", "description": description, "minLength": 1}}, "required": []string{name}}
}

type esimProfileInput struct {
	ModemID string `json:"modemId"`
	SEID    string `json:"seId"`
	ICCID   string `json:"iccid"`
}

func esimProfileModemIDs(input esimProfileInput) []string { return []string{input.ModemID} }

func (t *coreTools) validateESIMProfile(ctx context.Context, input esimProfileInput) error {
	if strings.TrimSpace(input.SEID) == "" {
		return NewToolError("invalid_request", "seId is required", nil)
	}
	if _, err := sgp22.NewICCID(strings.TrimSpace(input.ICCID)); err != nil {
		return NewToolError("invalid_request", "a valid ICCID is required", err)
	}
	return t.validateModem(ctx, input.ModemID)
}

func (t *coreTools) enableESIMPolicy() GuardedToolPolicy[esimProfileInput] {
	return GuardedToolPolicy[esimProfileInput]{
		Validate: t.validateESIMProfile,
		Confirmation: func(input esimProfileInput) string {
			return fmt.Sprintf("Enable eSIM profile %q on modem %q? This can interrupt the current mobile connection.", input.ICCID, input.ModemID)
		},
	}
}

func (t *coreTools) enableESIMProfile(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input esimProfileInput) (successOutput, error) {
	if err := t.esim.ActivateProfile(ctx, input.ModemID, input.SEID, input.ICCID); err != nil {
		return successOutput{}, OperationError("enable eSIM profile", err)
	}
	return successOutput{Success: true}, nil
}

func (t *coreTools) deleteESIMPolicy() GuardedToolPolicy[esimProfileInput] {
	return GuardedToolPolicy[esimProfileInput]{
		Validate: t.validateESIMProfile,
		Confirmation: func(input esimProfileInput) string {
			return fmt.Sprintf("Permanently delete eSIM profile %q from modem %q? This cannot be undone.", input.ICCID, input.ModemID)
		},
	}
}

func (t *coreTools) deleteESIMProfile(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input esimProfileInput) (successOutput, error) {
	// The guarded tool has obtained confirmation for this ICCID.
	ctx = ilpa.WithDeletionApproval(ctx, strings.TrimSpace(input.ICCID))
	if err := t.esim.RemoveProfile(ctx, input.ModemID, input.SEID, input.ICCID); err != nil {
		return successOutput{}, OperationError("delete eSIM profile", err)
	}
	return successOutput{Success: true}, nil
}

type renameESIMInput struct {
	ModemID  string `json:"modemId"`
	SEID     string `json:"seId"`
	ICCID    string `json:"iccid"`
	Nickname string `json:"nickname"`
}

func renameESIMModemIDs(input renameESIMInput) []string { return []string{input.ModemID} }

func (t *coreTools) renameESIMProfile(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input renameESIMInput) (successOutput, error) {
	if err := t.esim.RenameProfile(ctx, input.ModemID, input.SEID, input.ICCID, input.Nickname); err != nil {
		return successOutput{}, OperationError("rename eSIM profile", err)
	}
	return successOutput{Success: true}, nil
}
