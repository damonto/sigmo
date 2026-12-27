package wwan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/damonto/sigmo/internal/pkg/modem/msisdn"
	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/uim"
	usim "github.com/damonto/wwan-go/sim"
	usimcard "github.com/damonto/wwan-go/sim/card"
	"github.com/damonto/wwan-go/sim/simfile"
)

const (
	qmiICCIDFileSize = 10
	qmiICCIDTimeout  = 2 * time.Second
)

var qmiMSISDNFile = qcom.File{
	Session: uim.SessionTypePrimaryGW,
	Path:    []byte{0x3F, 0x00, 0x7F, 0xFF, 0x6F, 0x40},
}

var qmiICCIDFilePath = []byte{0x3F, 0x00, 0x2F, 0xE2}

func (u *qmiSession) USIM(ctx context.Context) (usimcard.Reader, error) {
	client, err := u.acquireUSIMClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("open QMI UIM client: %w", err)
	}
	if err := client.ActivateSlot(ctx); err != nil {
		return nil, errors.Join(err, client.Close())
	}
	return newQMIUSIMReader(client)
}

func (u *qmiSession) USIMWithCAT(ctx context.Context, profile CATProfile) (usimcard.Reader, error) {
	cat, configurationChanged, err := u.acquireCAT(ctx, profile)
	if err != nil {
		return nil, fmt.Errorf("open QMI UIM client: %w", err)
	}
	client, err := u.acquireUSIMClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("open QMI UIM reader: %w", err)
	}
	adapter, err := usim.NewQCOM(client)
	if err != nil {
		return nil, errors.Join(err, client.Close())
	}
	return newQMICATReader(qmiCATReaderConfig{
		Adapter:              adapter,
		CAT:                  cat,
		Slot:                 u.slot,
		IMEI:                 u.imei,
		ConfigurationChanged: configurationChanged,
	}), nil
}

func (u *qmiSession) acquireCAT(ctx context.Context, profile CATProfile) (*qcom.CAT, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return nil, false, wwanmodem.ErrClosed
	}
	if existing, ok := u.cats[u.slot]; ok {
		return existing.cat, false, nil
	}
	client, err := u.openUSIMClient(ctx, u.slot)
	if err != nil {
		return nil, false, err
	}
	cat := qcom.NewCAT(client)
	configurationChanged, err := configureQMICAT(ctx, u.imei, cat, profile)
	if err != nil {
		return nil, false, errors.Join(err, client.Close())
	}
	if u.cats == nil {
		u.cats = make(map[uint8]qmiCATClient)
	}
	u.cats[u.slot] = qmiCATClient{client: client, cat: cat}
	return cat, configurationChanged, nil
}

func (u *qmiSession) acquireUSIMClient(ctx context.Context) (*qcom.Client, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return nil, wwanmodem.ErrClosed
	}
	return u.openUSIMClient(ctx, u.slot)
}

func (u *qmiSession) ActiveUSIM(ctx context.Context) (usimcard.Reader, error) {
	client, err := u.acquireUSIMClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("open QMI UIM client: %w", err)
	}
	// USIM files use the primary GW provisioning session. ActivateSlot can
	// switch the modem back to a stale physical slot during a profile change.
	return newQMIUSIMReader(client)
}

func newQMIUSIMReader(client *qcom.Client) (usimcard.Reader, error) {
	adapter, err := usim.NewQCOM(client)
	if err != nil {
		return nil, errors.Join(err, client.Close())
	}
	return adapter, nil
}

func (u *qmiSession) MSISDN(ctx context.Context) (number string, err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return "", fmt.Errorf("open QMI UIM client: %w", err)
	}
	defer func() { release(err) }()

	result, err := client.MSISDN(ctx)
	if err != nil {
		return "", fmt.Errorf("read QMI MSISDN: %w", err)
	}
	return strings.TrimSpace(result.VoiceNumber), nil
}

func (u *qmiSession) UpdateMSISDN(ctx context.Context, number string) (err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return fmt.Errorf("open QMI UIM client: %w", err)
	}
	defer func() { release(err) }()

	attrs, err := client.FileAttributes(ctx, qmiMSISDNFile)
	if err != nil {
		return fmt.Errorf("read QMI MSISDN file attributes: %w", err)
	}
	data, err := msisdn.EncodeRecord("", number, int(attrs.RecordSize))
	if err != nil {
		return fmt.Errorf("encode MSISDN record: %w", err)
	}
	if err := client.WriteRecord(ctx, qcom.RecordWrite{File: qmiMSISDNFile, Record: 1, Data: data}); err != nil {
		return fmt.Errorf("write QMI MSISDN record: %w", err)
	}
	return nil
}

type cardStatus struct {
	Cards []card
}

type card struct {
	Present          bool
	USIMApplications []usimApplication
}

type usimApplication struct {
	Ready                bool
	AID                  []byte
	ApplicationState     string
	PersonalizationState string
}

func (u *qmiSession) SIMState(ctx context.Context, target Target) (state SIMState, err error) {
	slot, err := targetSIMSlot(u.slot, target)
	if err != nil {
		return SIMState{Supported: true}, err
	}
	target.ICCID = strings.TrimSpace(target.ICCID)

	client, release, err := u.acquireClient(ctx, slot)
	if err != nil {
		return SIMState{Supported: true, Slot: slot}, fmt.Errorf("open QMI UIM client: %w", err)
	}
	defer func() { release(err) }()

	state = SIMState{Supported: true, Slot: slot}
	cardStatus, err := readQMICardStatus(ctx, client)
	if err != nil {
		return state, fmt.Errorf("read device card status: %w", err)
	}
	state.Ready = deviceUSIMReadyForSlot(cardStatus, slot)
	state.Recoverable = deviceUSIMPresentForSlot(cardStatus, slot)
	if !state.Recoverable || !state.Ready {
		return state, nil
	}

	state.ICCID, err = readQMIICCID(ctx, client, slot)
	if err != nil {
		return state, err
	}
	state.Matches = ICCIDMatches(state.ICCID, target.ICCID)
	state.ICCIDMismatch = target.ICCID != "" && state.ICCID != "" && !state.Matches
	return state, nil
}

func readQMICardStatus(ctx context.Context, client qmiClient) (cardStatus, error) {
	status, err := client.CardStatus(ctx)
	if err != nil {
		return cardStatus{}, fmt.Errorf("read QMI UIM card status: %w", err)
	}
	return qmiCardStatus(status), nil
}

func readQMIICCID(ctx context.Context, client qmiClient, slot uint8) (string, error) {
	session, err := qmiCardSession(slot)
	if err != nil {
		return "", err
	}
	readCtx, cancel := context.WithTimeout(ctx, qmiICCIDTimeout)
	defer cancel()
	raw, err := client.ReadTransparent(readCtx, qcom.TransparentRead{
		File: qcom.File{
			Session: session,
			Path:    qmiICCIDFilePath,
		},
		Length: qmiICCIDFileSize,
	})
	if err != nil {
		return "", fmt.Errorf("read QMI UIM EF_ICCID: %w", err)
	}
	iccid, err := decodeQMIICCID(raw)
	if err != nil {
		return "", fmt.Errorf("decode QMI UIM EF_ICCID: %w", err)
	}
	return strings.TrimSpace(iccid), nil
}

func decodeQMIICCID(raw []byte) (string, error) {
	var iccid simfile.ICCID
	if err := iccid.UnmarshalBinary(raw); err != nil {
		return "", err
	}
	return iccid.String(), nil
}

func qmiCardStatus(status qcom.CardStatus) cardStatus {
	cards := make([]card, len(status.Cards))
	for i, card := range status.Cards {
		cards[i].Present = card.State == uim.CardStatePresent
		for _, app := range card.Applications {
			if app.Type != uim.AppTypeUSIM {
				continue
			}
			cards[i].USIMApplications = append(cards[i].USIMApplications, usimApplication{
				Ready:                qmiUSIMReady(card, app),
				AID:                  slices.Clone(app.AID),
				ApplicationState:     fmt.Sprint(app.State),
				PersonalizationState: fmt.Sprint(app.PersonalizationState),
			})
		}
	}
	return cardStatus{Cards: cards}
}

func deviceCardForSlot(status cardStatus, slot uint8) (card, bool) {
	index := int(slot) - 1
	if index < 0 || index >= len(status.Cards) {
		return card{}, false
	}
	return status.Cards[index], true
}

func deviceUSIMApplication(card card) (usimApplication, bool) {
	if len(card.USIMApplications) == 0 {
		return usimApplication{}, false
	}
	return card.USIMApplications[0], true
}

func qmiUSIMReady(card qcom.Card, app qcom.CardApplication) bool {
	return card.State == uim.CardStatePresent &&
		app.Type == uim.AppTypeUSIM &&
		app.State == uim.AppStateReady &&
		app.PersonalizationState == uim.PersoStateReady
}

func deviceUSIMPresentForSlot(status cardStatus, slot uint8) bool {
	card, ok := deviceCardForSlot(status, slot)
	if !ok || !card.Present {
		return false
	}
	_, ok = deviceUSIMApplication(card)
	return ok
}

func deviceUSIMReadyForSlot(status cardStatus, slot uint8) bool {
	card, ok := deviceCardForSlot(status, slot)
	if !ok {
		return false
	}
	app, ok := deviceUSIMApplication(card)
	return ok && app.Ready
}
