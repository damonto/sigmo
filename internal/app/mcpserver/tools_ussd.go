package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/damonto/sigmo/internal/app/mcpauth"
)

func (t *coreTools) registerUSSD(c *Catalog) error {
	return AddGuardedTool(c, "ussd.execute", WriteTool("execute_ussd", "Execute USSD", false, true), ussdModemIDs, t.ussdPolicy(), t.executeUSSD)
}

type ussdOutput struct {
	Reply string `json:"reply" jsonschema:"text returned by the carrier USSD session"`
}

type ussdInput struct {
	ModemID        string `json:"modemId"`
	Action         string `json:"action" jsonschema:"initialize or reply"`
	Code           string `json:"code"`
	IdempotencyKey string `json:"idempotencyKey" jsonschema:"unique key for this intended USSD action; reuse only when retrying the same action"`
}

func ussdModemIDs(input ussdInput) []string { return []string{input.ModemID} }

func (t *coreTools) ussdPolicy() GuardedToolPolicy[ussdInput] {
	return GuardedToolPolicy[ussdInput]{
		Validate: func(ctx context.Context, input ussdInput) error {
			action := strings.TrimSpace(input.Action)
			if action != "initialize" && action != "reply" {
				return NewToolError("invalid_request", "USSD action must be initialize or reply", nil)
			}
			if strings.TrimSpace(input.Code) == "" {
				return NewToolError("invalid_request", "USSD code is required", nil)
			}
			return t.validateModem(ctx, input.ModemID)
		},
		Confirmation: func(input ussdInput) string {
			return fmt.Sprintf("Execute USSD action %q with code %q on modem %q? USSD can change carrier services or incur charges.", input.Action, input.Code, input.ModemID)
		},
		RateLimit:      RateLimit{Requests: 5, Window: time.Minute},
		IdempotencyKey: func(input ussdInput) string { return input.IdempotencyKey },
	}
}

func (t *coreTools) executeUSSD(ctx context.Context, _ *mcp.CallToolRequest, _ mcpauth.Grant, input ussdInput) (ussdOutput, error) {
	device, err := t.registry.Find(ctx, input.ModemID)
	if err != nil {
		return ussdOutput{}, OperationError("find modem", err)
	}
	requestCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	reply, err := t.ussd.Execute(requestCtx, device, input.Action, input.Code)
	if err != nil {
		return ussdOutput{}, OperationError("execute USSD", err)
	}
	return ussdOutput{Reply: reply}, nil
}
