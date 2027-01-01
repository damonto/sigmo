package internet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

type muxReservation struct {
	Parent    linkIdentity
	Before    modemlink.QMAPParentState
	Namespace string
	Muxes     map[uint8]linkIdentity
}

func dualKey(m *mmodem.Modem) string { return "internet.dual." + m.EquipmentIdentifier }

func (c *Connector) dualParent(m *mmodem.Modem) (string, linkIdentity, error) {
	parent, err := c.qmapOperationSet().parent(m)
	if err != nil {
		return "", linkIdentity{}, err
	}
	id, err := c.host.routeOperationSet().linkID(parent)
	return parent, id, err
}

func (c *Connector) reserveDualMuxes(ctx context.Context, m *mmodem.Modem) error {
	if err := c.releaseDualMuxes(ctx, m, nil); err != nil {
		return err
	}
	parent, id, err := c.dualParent(m)
	if err != nil {
		return err
	}
	ns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}
	for _, mux := range []uint8{internetQMAPMuxID, secondaryMux} {
		name, err := c.qmapOperationSet().muxName(m, mux)
		if err != nil {
			return err
		}
		if name != "" {
			return fmt.Errorf("%w: mux %d is busy", ErrDualDialUnsupported, mux)
		}
	}
	before, err := c.qmapOperationSet().readParent(ctx, m, parent)
	if err != nil {
		return fmt.Errorf("read existing QMAP state: %w", err)
	}
	return c.state.Put(ctx, "system", dualKey(m), muxReservation{Parent: id, Before: before, Namespace: ns})
}

func (c *Connector) recordDualMux(ctx context.Context, m *mmodem.Modem, mux uint8, name string) error {
	var owner muxReservation
	if err := c.state.Get(ctx, "system", dualKey(m), &owner); err != nil {
		return err
	}
	id, err := c.host.routeOperationSet().linkID(name)
	if err != nil {
		return err
	}
	if owner.Muxes == nil {
		owner.Muxes = make(map[uint8]linkIdentity)
	}
	owner.Muxes[mux] = id
	return c.state.Put(ctx, "system", dualKey(m), owner)
}

func (c *Connector) removeOwnedMux(m *mmodem.Modem, owner muxReservation, mux uint8, keepInterface string) error {
	want, ok := owner.Muxes[mux]
	if !ok {
		return nil
	}
	name, err := c.qmapOperationSet().muxName(m, mux)
	if err != nil || name == "" || name == keepInterface {
		return err
	}
	got, err := c.host.routeOperationSet().linkID(name)
	if err != nil {
		return err
	}
	// A new device using the same mux number belongs to someone else.
	if got != want {
		return nil
	}
	return c.removeQMAPMuxes(m, mux)
}

func (c *Connector) removeSecondary(ctx context.Context, m *mmodem.Modem) error {
	var owner muxReservation
	if err := c.state.Get(ctx, "system", dualKey(m), &owner); err != nil {
		return err
	}
	return c.removeOwnedMux(m, owner, secondaryMux, "")
}

func (c *Connector) releaseInternetMux(ctx context.Context, m *mmodem.Modem, dual bool) error {
	if !dual {
		return c.removeQMAPMuxes(m, internetQMAPMuxID)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return c.releaseDualMuxes(ctx, m, nil)
}

// releaseDualMuxes removes recorded muxes still owned by this modem. A surviving
// bearer keeps its interface and the current configuration of the shared parent.
func (c *Connector) releaseDualMuxes(ctx context.Context, m *mmodem.Modem, retained *trackedConnection) error {
	if c.state == nil {
		return nil
	}
	var owner muxReservation
	err := c.state.Get(ctx, "system", dualKey(m), &owner)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, id, err := c.dualParent(m)
	if err != nil {
		return err
	}
	ns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}
	if id.Boot == owner.Parent.Boot && ns != owner.Namespace {
		return errors.New("QMAP network namespace changed")
	}
	if id != owner.Parent {
		return c.state.Delete(ctx, "system", dualKey(m))
	}
	var keepInterface string
	if retained != nil {
		keepInterface = retained.interfaceName
	}
	if err := errors.Join(c.removeOwnedMux(m, owner, secondaryMux, keepInterface), c.removeOwnedMux(m, owner, internetQMAPMuxID, keepInterface)); err != nil {
		return err
	}
	if retained == nil && !c.sessions.qmapEnabledFor(m.EquipmentIdentifier) {
		if err := c.qmapOperationSet().restoreParent(ctx, m, owner.Before); err != nil {
			return err
		}
	}
	return c.state.Delete(ctx, "system", dualKey(m))
}
