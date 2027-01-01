package esimtransfer

import (
	"context"
	"errors"
	"fmt"

	"github.com/damonto/ts43-go"

	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
)

func checkTransferReader(ctx context.Context, device *mmodem.Modem, want mmodem.CardReader) error {
	reader, err := device.ProvisioningReader(ctx)
	if err != nil {
		return err
	}
	if reader != want {
		return mmodem.ErrSIMActivationChanged
	}
	return nil
}

// Pool.Acquire checks the pinned reader and EID again under the slot lock.
func mutationContext(ctx context.Context, device *mmodem.Modem, card ilpa.CardIdentity) (context.Context, error) {
	if err := checkTransferReader(ctx, device, card.Reader); err != nil {
		return nil, err
	}
	if card.EID == "" {
		return nil, errors.New("missing transfer eUICC identity")
	}
	return ilpa.WithTransferTarget(ctx, card), nil
}

// The TS.43 source caches its USIM identity. Validate the actual activation
// on each use, including after a user prompt or carrier round trip.
type boundUSIM struct {
	modem      *mmodem.Modem
	reader     mmodem.CardReader
	activation mmodem.SIMIdentity
	channel    ts43.Channel
}

func (c *boundUSIM) Identity(ctx context.Context) (*ts43.Identity, error) {
	if !c.modem.MatchesSIMActivation(c.activation) {
		return nil, mmodem.ErrSIMActivationChanged
	}
	if err := checkTransferReader(ctx, c.modem, c.reader); err != nil {
		return nil, err
	}
	id, err := c.channel.Identity(ctx)
	if err != nil {
		return nil, err
	}
	if id == nil || !wwan.ICCIDMatches(id.ICCID, c.activation.ICCID) || !c.modem.MatchesSIMActivation(c.activation) {
		return nil, mmodem.ErrSIMActivationChanged
	}
	return id, nil
}

func (c *boundUSIM) AuthenticateAKA(ctx context.Context, req *ts43.AKARequest) (*ts43.AKAResponse, error) {
	release, err := c.modem.ReserveSIMSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if _, err := c.Identity(ctx); err != nil {
		return nil, err
	}
	response, err := c.channel.AuthenticateAKA(ctx, req)
	if err != nil {
		return nil, err
	}
	if !c.modem.MatchesSIMActivation(c.activation) {
		return nil, mmodem.ErrSIMActivationChanged
	}
	return response, nil
}

func (s *transferRunner) modemCard(ctx context.Context, device *mmodem.Modem, seID string) (ilpa.CardIdentity, error) {
	lease, err := s.lpaClients.Acquire(ctx, device, seID)
	if err != nil {
		return ilpa.CardIdentity{}, err
	}
	card, err := ilpa.ReadCardIdentity(ctx, lease)
	return card, errors.Join(err, lease.Close())
}

func (s *transferRunner) destinationCard(ctx context.Context, device *mmodem.Modem, seID string) (ilpa.CardIdentity, error) {
	lease, err := s.lpaClients.Acquire(ctx, device, seID)
	if err != nil {
		return ilpa.CardIdentity{}, err
	}
	card, err := checkDestination(ctx, device, lease)
	return card, errors.Join(err, lease.Close())
}

// Check capacity and ownership on the current lease, including after
// carrier prompts. Avoid opening another ISD-R while the lease owns it.
func checkDestination(ctx context.Context, device *mmodem.Modem, client targetProfileClient) (ilpa.CardIdentity, error) {
	card, err := ilpa.ReadCardIdentity(ctx, client)
	if err != nil {
		return ilpa.CardIdentity{}, err
	}
	if err := client.CheckProfileCapacity(ctx); err != nil {
		return ilpa.CardIdentity{}, err
	}
	reader, err := device.ActiveCardReader(ctx)
	if err != nil {
		return ilpa.CardIdentity{}, err
	}
	if reader != card.Reader {
		return ilpa.CardIdentity{}, mmodem.ErrSIMActivationChanged
	}
	return card, nil
}

func (t *transferState) acquireTarget(ctx context.Context) (targetProfileClient, error) {
	client, err := t.openTarget(ctx)
	if err != nil {
		return nil, fmt.Errorf("open transfer target: %w", err)
	}
	card, err := checkDestination(ctx, t.target, client)
	if err == nil && card != t.targetCard {
		err = errors.New("target eUICC changed")
	}
	if err != nil {
		return nil, errors.Join(err, client.Close())
	}
	return client, nil
}

// Enabling a downloaded profile can replace the modem generation. Verify the
// new activation before using it for AKA or allowing a late carrier deletion.
func (s *transferRunner) verifyActivatedTarget(ctx context.Context, t *transferState) error {
	if t.targetChannel.iccid == "" {
		return errors.New("transfer target has no installed profile")
	}
	current, err := s.registry.Find(ctx, t.target.EquipmentIdentifier)
	if err != nil {
		return err
	}
	identity := current.SIMIdentity()
	if !wwan.ICCIDMatches(identity.ICCID, t.targetChannel.iccid) || !current.MatchesSIMActivation(identity) {
		return mmodem.ErrSIMActivationChanged
	}
	card, err := s.modemCard(ctx, current, t.targetSEID)
	if err != nil {
		return err
	}
	if card != t.targetCard || !current.MatchesSIMActivation(identity) {
		return mmodem.ErrSIMActivationChanged
	}
	if t.targetChannel.modem != current {
		t.targetChannel.Close()
		t.targetChannel.modem = current
	}
	return nil
}
