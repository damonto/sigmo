package lpa

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/sigmo/internal/pkg/modem"
)

// CheckProfileCapacity reads the current RSP capability before a
// transfer can affect the source. It cannot predict the final package size.
func (l *Lease) CheckProfileCapacity(ctx context.Context) error {
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil || !l.reader.Managed {
		return operationError(ctx, err)
	}
	info, err := l.client.EUICCInfo2(ctx)
	if err != nil {
		return fmt.Errorf("read target eUICC capacity: %w", operationError(ctx, err))
	}
	if !info.RSPCapabilities.Has(sgp22.RSPAdditionalProfile) {
		return errors.New("target eUICC cannot accept another profile")
	}
	return operationError(ctx, ctx.Err())
}

// CardIdentity identifies an eUICC across profile switches. The reader
// must still match even if two paths report the same EID.
type CardIdentity struct {
	Reader modem.CardReader
	EID    string
}

// ProvisioningLease provides the live reader and card used by a transfer.
type ProvisioningLease interface {
	Reader() modem.CardReader
	CheckProvisioning(context.Context) error
	EID() ([]byte, error)
}

// ReadCardIdentity checks provisioning on the same lease that reads the EID.
func ReadCardIdentity(ctx context.Context, lease ProvisioningLease) (CardIdentity, error) {
	if err := lease.CheckProvisioning(ctx); err != nil {
		return CardIdentity{}, err
	}
	eid, err := lease.EID()
	if err != nil {
		return CardIdentity{}, fmt.Errorf("read transfer eUICC: %w", err)
	}
	if len(eid) != 16 {
		return CardIdentity{}, errors.New("invalid transfer eUICC identity")
	}
	return CardIdentity{Reader: lease.Reader(), EID: strings.ToUpper(hex.EncodeToString(eid))}, nil
}

type transferTargetKey struct{}

// WithTransferTarget pins subsequent Pool.Acquire calls to the approved card.
func WithTransferTarget(ctx context.Context, card CardIdentity) context.Context {
	return context.WithValue(ctx, transferTargetKey{}, card)
}

func (l *Lease) checkTransferTarget(ctx context.Context) error {
	target, ok := ctx.Value(transferTargetKey{}).(CardIdentity)
	if !ok {
		return nil
	}
	if l.reader != target.Reader {
		return modem.ErrSIMActivationChanged
	}
	card, err := ReadCardIdentity(ctx, l)
	if err != nil {
		return err
	}
	if !strings.EqualFold(card.EID, target.EID) {
		return errors.New("transfer eUICC changed")
	}
	return nil
}

// ApprovedSource returns the managed reader pinned by a transfer with
// explicit deletion approval for id. The live lease must still match.
func ApprovedSource(ctx context.Context, id sgp22.ICCID) (modem.CardReader, bool) {
	target, ok := ctx.Value(transferTargetKey{}).(CardIdentity)
	if !ok || !target.Reader.Managed || target.Reader.Slot == 0 || target.EID == "" || confirmDeletion(ctx, id) != nil {
		return modem.CardReader{}, false
	}
	return target.Reader, true
}

// DisableSource disables an approved transfer source without requesting a
// terminal refresh. The caller must close and reacquire before deleting.
func (l *Lease) DisableSource(ctx context.Context, id sgp22.ICCID) error {
	if reader, ok := ApprovedSource(ctx, id); !ok || reader != l.reader {
		return errors.New("missing transfer source deletion approval")
	}
	if err := l.checkTransferTarget(ctx); err != nil {
		return err
	}
	defer l.cache.invalidateProfileData()
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	return l.client.DisableProfile(ctx, id, false)
}
