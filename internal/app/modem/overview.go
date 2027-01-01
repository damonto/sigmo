package modem

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	wwanmodem "github.com/damonto/wwan-go/modem"

	"github.com/damonto/sigmo/internal/app/modemstatus"
	"github.com/damonto/sigmo/internal/pkg/carrier"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/phonenumber"
	"github.com/damonto/sigmo/internal/pkg/reminder"
	"github.com/damonto/sigmo/internal/pkg/settings"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

type catalog struct {
	storage            *storage.Store
	store              *settings.Store
	registry           *mmodem.Registry
	internet           internetStatusReader
	overviewExtensions []modemstatus.Extension
}

type internetStatusReader interface {
	ConnectedSnapshot(*mmodem.Modem) bool
}

func newCatalog(store *settings.Store, registry *mmodem.Registry, overviewExtensions ...modemstatus.Extension) *catalog {
	return &catalog{
		store:              store,
		registry:           registry,
		overviewExtensions: slices.Clone(overviewExtensions),
	}
}

func (c *catalog) List(ctx context.Context) ([]*ModemResponse, error) {
	entries, err := c.registry.Inventory(ctx)
	if err != nil {
		return nil, fmt.Errorf("list modems: %w", err)
	}
	return c.buildListResponse(ctx, entries)
}

type profileMetadata struct {
	summaries map[string]storage.SIMProfileSummary
	reminders map[string]storage.Reminder
}

func (c *catalog) metadata(ctx context.Context, entries []mmodem.InventoryEntry) (profileMetadata, error) {
	var data profileMetadata
	if c.storage == nil {
		return data, nil
	}
	var active, slots []string
	for _, entry := range entries {
		snapshot := entry.Snapshot
		if id := snapshot.SIMIdentity.ICCID; id != "" {
			active = append(active, id)
			slots = append(slots, id)
		}
		for _, slot := range snapshot.Slots {
			if slot != nil && slot.Identifier != "" && slot.Identifier != snapshot.SIMIdentity.ICCID {
				slots = append(slots, slot.Identifier)
			}
		}
	}
	var err error
	data.summaries, err = c.storage.SIMProfileSummaries(ctx, active)
	if err != nil {
		return data, err
	}
	data.reminders, err = c.storage.ProfileReminders(ctx, string(reminder.ProfileTypePSIM), slots)
	return data, err
}

func (data profileMetadata) applyReminder(slot *SlotResponse) {
	if value, ok := data.reminders[slot.Identifier]; ok {
		details := reminder.DetailsFrom(value)
		slot.Reminder = &details
	}
}

func (c *catalog) buildListResponse(ctx context.Context, entries []mmodem.InventoryEntry) ([]*ModemResponse, error) {
	data, err := c.metadata(ctx, entries)
	if err != nil && ctx.Err() == nil {
		slog.Warn("read cached modem metadata", "error", err)
	}
	response := make([]*ModemResponse, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err := c.overview(ctx, entry, data)
		if err != nil && ctx.Err() == nil {
			slog.Warn("build degraded modem overview", "imei", resp.ID, "error", err)
		}
		response = append(response, resp)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(response, func(a, b *ModemResponse) int { return strings.Compare(a.ID, b.ID) })
	return response, nil
}

func (c *catalog) basic(entry mmodem.InventoryEntry) *ModemResponse {
	device, snapshot := entry.Modem, entry.Snapshot
	resp := &ModemResponse{
		Manufacturer:     device.Manufacturer,
		ID:               device.EquipmentIdentifier,
		PrimaryPort:      device.PrimaryPort,
		FirmwareRevision: device.FirmwareRevision,
		HardwareRevision: device.HardwareRevision,
		Name:             c.modemName(device.EquipmentIdentifier, device.Model),
		Number:           snapshot.Number,
		State:            modemStateValue(snapshot),
		UnlockRequired:   unlockRequired(snapshot),
		UnlockSupported:  snapshot.SIM != nil && snapshot.SIM.PINStatus.Lock == wwanmodem.SIMLockPIN,
		SIM:              slotResponse(snapshot.SIM),
		Slots:            slotResponses(snapshot.Slots),
		AirplaneMode:     snapshot.AirplaneMode(),
		Switching:        entry.Switching,
		SIMKind:          snapshot.SIMKind(),
	}
	if snapshot.Locked() {
		resp.SIM = SlotResponse{}
		resp.Slots = []SlotResponse{}
		return resp
	}
	if snapshot.StatusKnown && !snapshot.AirplaneMode() {
		resp.SignalQuality = uint32(snapshot.Status.SignalQuality)
		resp.AccessTechnology = accessTechnologyString(snapshot.Status.Technology)
		resp.RegistrationState = registrationStateName(snapshot.Status.Registration)
		resp.RegisteredOperator = registeredOperator(snapshot)
	}
	return resp
}

func (c *catalog) Get(ctx context.Context, entry mmodem.InventoryEntry) (*ModemResponse, error) {
	data, err := c.metadata(ctx, []mmodem.InventoryEntry{entry})
	if err != nil {
		return nil, err
	}
	return c.overview(ctx, entry, data)
}

func (c *catalog) overview(ctx context.Context, entry mmodem.InventoryEntry, data profileMetadata) (*ModemResponse, error) {
	resp := c.basic(entry)
	snapshot := entry.Snapshot
	summary := data.summaries[snapshot.SIMIdentity.ICCID]
	if summary.Number != "" {
		resp.Number = summary.Number
	}
	if snapshot.SIM != nil && snapshot.SIMIdentity.ICCID != "" {
		resp.Number = phonenumber.NormalizeOwnNumber(resp.Number, carrier.Lookup(snapshot.SIM.OperatorIdentifier).Region)
	}
	if snapshot.Locked() {
		return resp, ctx.Err()
	}
	if display := summary.Display; display != nil && resp.SIMKind == mmodem.SIMKindEUICC {
		if display.Label != "" {
			resp.SIM.Label = display.Label
		}
		resp.SIM.Icon = display.Icon
	}
	data.applyReminder(&resp.SIM)
	for i := range resp.Slots {
		data.applyReminder(&resp.Slots[i])
	}
	// A switching entry may refer to a retired generation. Never enrich it
	// with connection state from a replacement SIM.
	if entry.Switching {
		return resp, ctx.Err()
	}
	if c.internet != nil {
		resp.InternetConnected = c.internet.ConnectedSnapshot(entry.Modem)
	}
	err := c.applyOverviewExtensions(ctx, entry.Modem, resp)
	if entry.Modem.Retired() || entry.Modem.SIMIdentity() != snapshot.SIMIdentity {
		resp.Fields = modemstatus.Fields{}
	}
	if err != nil {
		return resp, err
	}
	return resp, ctx.Err()
}

func modemStateValue(snapshot mmodem.ModemSnapshot) string {
	status := snapshot.Status
	switch {
	case status.SIM == wwanmodem.SIMStateFailure:
		return "failed"
	case status.SIM == wwanmodem.SIMStateLocked:
		return "locked"
	case status.Power == wwanmodem.PowerStateOff || status.Power == wwanmodem.PowerStateLow:
		return "disabled"
	case status.OwnBearers > 0:
		return "connected"
	case status.Registration == wwanmodem.RegistrationSearching:
		return "searching"
	case status.Registration == wwanmodem.RegistrationHome || status.Registration == wwanmodem.RegistrationRoaming:
		return "registered"
	case status.Power == wwanmodem.PowerStateOn:
		return "enabled"
	default:
		return "unknown"
	}
}

func unlockRequired(snapshot mmodem.ModemSnapshot) string {
	if snapshot.SIM != nil {
		switch snapshot.SIM.PINStatus.Lock {
		case wwanmodem.SIMLockPIN:
			return "sim-pin"
		case wwanmodem.SIMLockPUK:
			return "sim-puk"
		case wwanmodem.SIMLockBlocked:
			return "sim-blocked"
		case wwanmodem.SIMLockOther:
			return "other"
		}
	}
	if snapshot.Locked() {
		return "unknown"
	}
	return "none"
}

func slotResponses(sims []*mmodem.SIM) []SlotResponse {
	if len(sims) == 0 {
		return []SlotResponse{}
	}
	result := make([]SlotResponse, 0, len(sims))
	for _, sim := range sims {
		result = append(result, slotResponse(sim))
	}
	return result
}

func slotResponse(sim *mmodem.SIM) SlotResponse {
	if sim == nil {
		return SlotResponse{}
	}
	carrierInfo := carrier.Lookup(sim.OperatorIdentifier)
	operatorName := carrierInfo.Name
	if sim.OperatorName != "" {
		operatorName = sim.OperatorName
	}
	return SlotResponse{
		Slot:               sim.Slot,
		Active:             sim.Active,
		OperatorName:       operatorName,
		Label:              operatorName,
		OperatorIdentifier: sim.OperatorIdentifier,
		RegionCode:         carrierInfo.Region,
		Identifier:         sim.Identifier,
	}
}

func (c *catalog) applyOverviewExtensions(ctx context.Context, device *mmodem.Modem, resp *ModemResponse) error {
	for _, extension := range c.overviewExtensions {
		if extension == nil {
			continue
		}
		if err := extension(ctx, device, &resp.Fields); err != nil {
			return fmt.Errorf("apply modem overview extension: %w", err)
		}
	}
	return nil
}

func accessTechnologyString(access wwanmodem.Technology) string {
	if access == 0 {
		return ""
	}
	priority := []struct {
		technology wwanmodem.Technology
		label      string
	}{
		{wwanmodem.TechnologyNR5GSA, "5GNR"},
		{wwanmodem.TechnologyNR5GNSA, "5GNR"},
		{wwanmodem.TechnologyLTE, "LTE"},
		{wwanmodem.TechnologyLTECatM, "LTE Cat-M"},
		{wwanmodem.TechnologyLTENB, "LTE NB-IoT"},
		{wwanmodem.TechnologyUMTS, "UMTS"},
		{wwanmodem.TechnologyGSM, "GSM"},
	}
	for _, candidate := range priority {
		if access&candidate.technology != 0 {
			return candidate.label
		}
	}
	return ""
}

func registrationStateName(state wwanmodem.RegistrationState) string {
	switch state {
	case wwanmodem.RegistrationIdle:
		return "Idle"
	case wwanmodem.RegistrationSearching:
		return "Searching"
	case wwanmodem.RegistrationHome:
		return "Home"
	case wwanmodem.RegistrationRoaming:
		return "Roaming"
	case wwanmodem.RegistrationDenied:
		return "Denied"
	default:
		return "Unknown"
	}
}

func registeredOperator(snapshot mmodem.ModemSnapshot) RegisteredOperatorResponse {
	if !snapshot.StatusKnown || snapshot.AirplaneMode() {
		return RegisteredOperatorResponse{}
	}
	switch snapshot.Status.Registration {
	case wwanmodem.RegistrationHome, wwanmodem.RegistrationRoaming:
		return RegisteredOperatorResponse{Name: snapshot.Status.OperatorName, Code: snapshot.Status.OperatorID}
	default:
		return RegisteredOperatorResponse{}
	}
}

// Identity is the display name and equipment ID used to select a modem.
type Identity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *catalog) modemName(id, model string) string {
	if alias := c.store.FindModem(id).Alias; alias != "" {
		return alias
	}
	return model
}

// ListIdentities returns cached modem identities without reading SIMs or connections.
func (s *Service) ListIdentities(ctx context.Context) ([]Identity, error) {
	models, err := s.registry.Models(ctx)
	if err != nil {
		return nil, fmt.Errorf("list modems: %w", err)
	}
	response := make([]Identity, 0, len(models))
	for id, model := range models {
		response = append(response, Identity{ID: id, Name: s.catalog.modemName(id, model)})
	}
	slices.SortFunc(response, func(a, b Identity) int { return strings.Compare(a.ID, b.ID) })
	return response, ctx.Err()
}

// Snapshot returns the cached modem status without performing device I/O.
func (s *Service) Snapshot(ctx context.Context, id string) (*ModemResponse, error) {
	entry, err := s.registry.InventoryByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.catalog.basic(entry), nil
}
