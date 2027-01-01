package modem

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	wwanmodem "github.com/damonto/wwan-go/modem"
)

// simChange keeps request lookups separate from the registry's immediate
// lifecycle observations. Subscribers must still release retired clients while
// a profile operation waits for its replacement generation.
type simChange struct {
	done   chan struct{}
	refs   int
	cancel context.CancelCauseFunc
	modem  *Modem
	stable ModemSnapshot
}

// InventoryEntry is a read-only display observation. While Switching is true
// both fields describe the generation before the change, which may already
// have retired. Resolve the current modem with Find before any operation.
type InventoryEntry struct {
	Modem     *Modem
	Snapshot  ModemSnapshot
	Switching bool
}

// Inventory returns cached observations without waiting for any SIM change.
// Preserve the last stable entry even in the gap between two generations.
func (r *Registry) Inventory(ctx context.Context) ([]InventoryEntry, error) {
	if err := r.ensureStarted(ctx); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return nil, errRegistryClosed
	}
	entries := make([]InventoryEntry, 0, len(r.modems))
	for _, m := range r.modems {
		if r.simChanges[strings.TrimSpace(m.EquipmentIdentifier)] == nil {
			entries = append(entries, InventoryEntry{Modem: m, Snapshot: m.Snapshot()})
		}
	}
	for _, change := range r.simChanges {
		entries = append(entries, change.inventoryEntry())
	}
	return entries, ctx.Err()
}

// InventoryByID returns the same observation as Inventory for one modem.
// A pending switch can outlive the original generation's registry membership.
func (r *Registry) InventoryByID(ctx context.Context, id string) (InventoryEntry, error) {
	if err := r.ensureStarted(ctx); err != nil {
		return InventoryEntry{}, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return InventoryEntry{}, errRegistryClosed
	}
	id = strings.TrimSpace(id)
	if change := r.simChanges[id]; change != nil {
		return change.inventoryEntry(), ctx.Err()
	}
	m, err := r.findModemLocked(id)
	if err != nil {
		return InventoryEntry{}, err
	}
	return InventoryEntry{Modem: m, Snapshot: m.Snapshot()}, ctx.Err()
}

func (change *simChange) inventoryEntry() InventoryEntry {
	// Callers may enrich the snapshot independently throughout the switch.
	snapshot := change.stable
	snapshot.SIM = cloneSIM(change.modem, snapshot.SIM)
	snapshot.SIMSlots = slices.Clone(snapshot.SIMSlots)
	snapshot.Slots = slices.Clone(snapshot.Slots)
	for i, slot := range snapshot.Slots {
		snapshot.Slots[i] = cloneSIM(change.modem, slot)
	}
	return InventoryEntry{Modem: change.modem, Snapshot: snapshot, Switching: true}
}

// Models returns display model names by equipment ID, including devices being
// re-enumerated. It reads only immutable fields and never acquires a SIM lock.
func (r *Registry) Models(ctx context.Context) (map[string]string, error) {
	if err := r.ensureStarted(ctx); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return nil, errRegistryClosed
	}
	models := make(map[string]string, len(r.modems))
	for _, m := range r.modems {
		models[m.EquipmentIdentifier] = m.Model
	}
	for _, change := range r.simChanges {
		models[change.modem.EquipmentIdentifier] = change.modem.Model
	}
	return models, ctx.Err()
}

// WithSIMChange serializes SIM changes for one device across modem generations.
// Find and ReadyModems wait until run completes. run receives the current modem
// and must use EnsureSIMVisible to follow replacements rather than call Find.
// Callers must bound ctx, and run must honor its cancellation.
func (r *Registry) WithSIMChange(ctx context.Context, current *Modem, run func(context.Context, *Modem) error) error {
	if current == nil {
		return errModemRequired
	}
	if err := r.ensureStarted(ctx); err != nil {
		return err
	}
	id := strings.TrimSpace(current.EquipmentIdentifier)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return errRegistryClosed
		}
		if pending := r.simChanges[id]; pending != nil {
			r.mu.Unlock()
			if err := waitForSIMChange(ctx, pending); err != nil {
				return err
			}
			continue
		}
		active, err := r.findModemLocked(id)
		if err != nil {
			r.mu.Unlock()
			return err
		}
		changeCtx, cancel := context.WithCancelCause(ctx)
		change := r.holdSIMChangeLocked(active)
		change.cancel = cancel
		r.mu.Unlock()
		defer cancel(nil)
		defer r.releaseSIMChange(id, change)
		err = run(changeCtx, active)
		if cause := context.Cause(changeCtx); cause != nil && !errors.Is(err, cause) {
			return errors.Join(err, cause)
		}
		return err
	}
}

// ReadyModems returns an inventory after pending SIM changes have settled.
// Internal lifecycle subscribers use Modems, which never waits for a change.
func (r *Registry) ReadyModems(ctx context.Context) (map[string]*Modem, error) {
	if err := r.ensureStarted(ctx); err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.mu.RLock()
		if r.closed {
			r.mu.RUnlock()
			return nil, errRegistryClosed
		}
		var pending *simChange
		for _, change := range r.simChanges {
			pending = change
			break
		}
		if pending == nil {
			modems := r.copyModemsLocked()
			r.mu.RUnlock()
			return modems, nil
		}
		r.mu.RUnlock()
		if err := waitForSIMChange(ctx, pending); err != nil {
			return nil, err
		}
	}
}

func (r *Registry) findReadyModem(ctx context.Context, id string) (*Modem, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.mu.RLock()
		if r.closed {
			r.mu.RUnlock()
			return nil, errRegistryClosed
		}
		pending := r.simChanges[id]
		if pending == nil {
			modem, err := r.findModemLocked(id)
			r.mu.RUnlock()
			return modem, err
		}
		r.mu.RUnlock()
		if err := waitForSIMChange(ctx, pending); err != nil {
			return nil, err
		}
	}
}

func waitForSIMChange(ctx context.Context, change *simChange) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-change.done:
		return nil
	}
}

func (r *Registry) holdSIMChangeLocked(current *Modem) *simChange {
	id := strings.TrimSpace(current.EquipmentIdentifier)
	if r.simChanges == nil {
		r.simChanges = make(map[string]*simChange)
	}
	change := r.simChanges[id]
	if change == nil {
		change = &simChange{done: make(chan struct{}), modem: current, stable: current.Snapshot()}
		r.simChanges[id] = change
	}
	change.refs++
	return change
}

func (r *Registry) releaseSIMChange(id string, change *simChange) {
	id = strings.TrimSpace(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.simChanges[id] != change {
		return
	}
	change.refs--
	if change.refs == 0 {
		delete(r.simChanges, id)
		close(change.done)
	}
}

func (r *Registry) abortSIMChangeLocked(id string, err error) {
	id = strings.TrimSpace(id)
	change := r.simChanges[id]
	if change == nil {
		return
	}
	delete(r.simChanges, id)
	if change.cancel != nil {
		change.cancel(err)
	}
	close(change.done)
}

func (r *Registry) abortRemovedSIMChanges(device wwanmodem.Device) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, change := range r.simChanges {
		if physicalDeviceKey(change.modem.deviceInfo) == physicalDeviceKey(device) || sameControlDevice(change.modem.deviceInfo, device) {
			r.abortSIMChangeLocked(id, fmt.Errorf("%w: %s", ErrNotFound, id))
		}
	}
}

func (r *Registry) abortAbsentSIMChanges(present map[string]wwanmodem.Device) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, change := range r.simChanges {
		if _, ok := present[physicalDeviceKey(change.modem.deviceInfo)]; !ok && !devicePresentInSnapshot(change.modem.deviceInfo, present) {
			r.abortSIMChangeLocked(id, fmt.Errorf("%w: %s", ErrNotFound, id))
		}
	}
}
