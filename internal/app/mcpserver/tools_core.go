package mcpserver

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/damonto/wwan-go/qcom"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	appconnectivity "github.com/damonto/sigmo/internal/app/connectivity"
	appesim "github.com/damonto/sigmo/internal/app/esim"
	appeuicc "github.com/damonto/sigmo/internal/app/euicc"
	appmodem "github.com/damonto/sigmo/internal/app/modem"
	appnetwork "github.com/damonto/sigmo/internal/app/network"
	internetcore "github.com/damonto/sigmo/internal/pkg/internet"
	"github.com/damonto/sigmo/internal/pkg/lpa"
	messagecore "github.com/damonto/sigmo/internal/pkg/message"
	modemcore "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
	ussdcore "github.com/damonto/sigmo/internal/pkg/ussd"
)

// CoreToolsConfig supplies services shared by the core tools.
type CoreToolsConfig struct {
	Registry            *modemcore.Registry
	LPAClients          *lpa.Pool
	ESIM                *appesim.Service
	Modems              *appmodem.Service
	InternetConnections appconnectivity.InternetConnections
	Network             *appnetwork.Service
	Storage             *storage.Store
	MessageRoute        messagecore.Route
	USSDRoute           ussdcore.Route
}

type coreTools struct {
	registry *modemcore.Registry
	modems   *appmodem.Service
	network  *appnetwork.Service
	euicc    *appeuicc.Service
	esim     *appesim.Service
	internet appconnectivity.InternetConnections
	messages *messagecore.Messenger
	ussd     *ussdcore.Executor
}

// RegisterCoreTools installs the core permissions and tool handlers.
func RegisterCoreTools(catalog *Catalog, cfg CoreToolsConfig) error {
	if catalog == nil || cfg.Registry == nil || cfg.LPAClients == nil || cfg.InternetConnections == nil || cfg.Network == nil || cfg.Storage == nil || cfg.ESIM == nil || cfg.Modems == nil {
		return errors.New("MCP core tool dependencies are required")
	}
	tools := &coreTools{
		registry: cfg.Registry,
		modems:   cfg.Modems,
		network:  cfg.Network,
		euicc:    appeuicc.New(cfg.Registry, cfg.LPAClients),
		esim:     cfg.ESIM,
		internet: cfg.InternetConnections,
		messages: messagecore.New(cfg.Storage, cfg.MessageRoute),
		ussd:     ussdcore.New(cfg.USSDRoute),
	}
	for _, permission := range corePermissions() {
		if err := catalog.AddPermission(permission); err != nil {
			return err
		}
	}
	return tools.register(catalog)
}

func corePermissions() []Permission {
	return []Permission{
		{Name: "modem.read", Module: "modem"},
		{Name: "sim.read", Module: "sim"},
		{Name: "sim.switch", Module: "sim"},
		{Name: "sim.update", Module: "sim"},
		{Name: "sim.pin", Module: "sim"},
		{Name: "esim.read", Module: "esim"},
		{Name: "esim.download", Module: "esim"},
		{Name: "esim.manage", Module: "esim"},
		{Name: "esim.delete", Module: "esim"},
		{Name: "sms.read", Module: "sms"},
		{Name: "sms.send", Module: "sms"},
		{Name: "sms.delete", Module: "sms"},
		{Name: "ussd.execute", Module: "ussd"},
		{Name: "network.read", Module: "network"},
		{Name: "network.register", Module: "network"},
		{Name: "network.power", Module: "network"},
		{Name: "internet.read", Module: "internet"},
		{Name: "internet.connect", Module: "internet"},
		{Name: "internet.configure", Module: "internet"},
	}
}

type modemInput struct {
	ModemID string `json:"modemId" jsonschema:"exact modem IMEI returned by list_authorized_modems"`
}

type successOutput struct {
	Success bool `json:"success" jsonschema:"whether Sigmo completed the requested operation"`
}

func (t *coreTools) register(c *Catalog) error {
	for _, register := range []func(*Catalog) error{
		t.registerSIMPIN,
		t.registerNetworkStatus,
		t.registerModems,
		t.registerESIM,
		t.registerSMS,
		t.registerUSSD,
		t.registerNetwork,
		t.registerInternet,
	} {
		if err := register(c); err != nil {
			return err
		}
	}
	return nil
}

// ReadTool describes a read-only tool without external side effects.
func ReadTool(name string, title string) *mcp.Tool {
	closed := false
	return &mcp.Tool{Name: name, Title: title, Description: title + " for an authorized Sigmo modem.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closed}}
}

// ReadOpenWorldTool describes a read-only tool that queries external services.
func ReadOpenWorldTool(name string, title string) *mcp.Tool {
	tool := ReadTool(name, title)
	open := true
	tool.Annotations.OpenWorldHint = &open
	return tool
}

// WriteTool describes a tool that can change device state.
func WriteTool(name string, title string, idempotent bool, openWorld bool) *mcp.Tool {
	destructive := true
	return &mcp.Tool{Name: name, Title: title, Description: title + " for an authorized Sigmo modem.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive, IdempotentHint: idempotent, OpenWorldHint: &openWorld}}
}

func modemID(input modemInput) []string { return []string{input.ModemID} }

func (t *coreTools) validateModem(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return NewToolError("invalid_request", "modemId is required", nil)
	}
	if _, err := t.registry.Find(ctx, id); err != nil {
		return OperationError("find modem", err)
	}
	return nil
}

// OperationError maps service errors to MCP tool failures.
func OperationError(action string, err error) error {
	if errors.Is(err, internetcore.ErrOperationInProgress) {
		return NewToolError("operation_in_progress", "a modem Internet operation is in progress; retry shortly", err)
	}
	if errors.Is(err, modemcore.ErrNotFound) {
		return NewToolError("modem_not_found", "the requested modem is not available", err)
	}
	if errors.Is(err, context.Canceled) {
		return NewToolError("cancelled", action+" was cancelled", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NewToolError("deadline_exceeded", action+" timed out", err)
	}
	var rejected *qcom.WDSStartNetworkError
	if errors.As(err, &rejected) && errors.Is(rejected, qcom.QMIErrorCallFailed) {
		// Copy only protocol cause fields; never expose arbitrary backend text
		// that might contain APN credentials or subscriber identifiers.
		reason := qcom.WDSStartNetworkError{
			CallEndReason: rejected.CallEndReason, HasCallEndReason: rejected.HasCallEndReason,
			VerboseCallEndReason: rejected.VerboseCallEndReason, HasVerboseCallEndReason: rejected.HasVerboseCallEndReason,
		}
		return NewToolError("network_rejected", action+": "+reason.Error(), err)
	}
	slog.Error("MCP tool operation", "action", action, "error", err)
	return NewToolError("operation_failed", action+" could not be completed", err)
}
