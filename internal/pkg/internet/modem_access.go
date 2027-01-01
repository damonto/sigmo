package internet

import (
	"context"
	"fmt"
	"strings"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	modemlink "github.com/damonto/sigmo/internal/pkg/modem/link"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

type internetModem interface {
	id() string
	generation() uint64
	operatorIdentifier() string
	gid1() string
	spn() string
	profileID() string
	simIdentity() mmodem.SIMIdentity
	matches(mmodem.SIMIdentity) bool
	imsi() string
	prepareBearerDataFormat(context.Context) error
	bearer(context.Context, uint64) (*mmodem.Bearer, error)
	bearers(context.Context) ([]*mmodem.Bearer, error)
	connectBearer(context.Context, mmodem.BearerProperties) (*mmodem.Bearer, error)
	disconnectBearer(context.Context, uint64) error
	deleteBearer(context.Context, uint64) error
}

type modemAccess struct {
	modem *mmodem.Modem
}

func (m modemAccess) id() string {
	if m.modem == nil {
		return ""
	}
	return m.modem.EquipmentIdentifier
}

func (m modemAccess) generation() uint64 {
	if m.modem == nil {
		return 0
	}
	return m.modem.Generation()
}

func (m modemAccess) operatorIdentifier() string {
	if m.modem == nil {
		return ""
	}
	sim := m.modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.OperatorIdentifier)
}

func (m modemAccess) gid1() string {
	if m.modem == nil {
		return ""
	}
	sim := m.modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.GID1)
}

func (m modemAccess) spn() string {
	if m.modem == nil {
		return ""
	}
	sim := m.modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.SPN)
}

func (m modemAccess) profileID() string {
	return m.simIdentity().ICCID
}

func (m modemAccess) simIdentity() mmodem.SIMIdentity {
	return m.modem.SIMIdentity()
}

// Connections without per-profile settings can run before the ICCID is known.
func (m modemAccess) matches(target mmodem.SIMIdentity) bool {
	return m.modem != nil && !m.modem.Retired() && !m.modem.SIMReloadPending() && m.simIdentity() == target
}

func (m modemAccess) imsi() string {
	if m.modem == nil {
		return ""
	}
	sim := m.modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.IMSI)
}

func (m modemAccess) prepareBearerDataFormat(ctx context.Context) error {
	if m.modem == nil {
		return ErrModemRequired
	}
	if m.modem.PrimaryPortType() != wwanmodem.PortQMI {
		return nil
	}
	return modemlink.RestoreNonQMAPDataFormat(ctx, m.modem)
}

func (m modemAccess) bearer(ctx context.Context, path uint64) (*mmodem.Bearer, error) {
	if m.modem == nil {
		return nil, ErrModemRequired
	}
	bearer, ok := m.modem.Bearer(ctx, path)
	if !ok {
		return nil, fmt.Errorf("bearer %d: %w", path, mmodem.ErrNotFound)
	}
	return bearer, nil
}

func (m modemAccess) bearers(ctx context.Context) ([]*mmodem.Bearer, error) {
	if m.modem == nil {
		return nil, ErrModemRequired
	}
	return m.modem.Bearers(ctx)
}

func (m modemAccess) connectBearer(ctx context.Context, properties mmodem.BearerProperties) (*mmodem.Bearer, error) {
	if m.modem == nil {
		return nil, ErrModemRequired
	}
	return m.modem.ConnectBearer(ctx, properties)
}

func (m modemAccess) disconnectBearer(ctx context.Context, path uint64) error {
	if m.modem == nil {
		return ErrModemRequired
	}
	return m.modem.DisconnectBearer(ctx, path)
}

func (m modemAccess) deleteBearer(ctx context.Context, path uint64) error {
	if m.modem == nil {
		return ErrModemRequired
	}
	return m.modem.DeleteBearer(ctx, path)
}
