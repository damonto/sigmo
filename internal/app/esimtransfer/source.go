package esimtransfer

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/damonto/euicc-go/bertlv"
	"github.com/damonto/euicc-go/driver"
	eccid "github.com/damonto/euicc-go/driver/ccid"
	"github.com/damonto/euicc-go/driver/iso7816"
	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/ts43-go"
	"github.com/damonto/wwan-go/at"
	"github.com/damonto/wwan-go/ccid"
	wwanmodem "github.com/damonto/wwan-go/modem"
	usim "github.com/damonto/wwan-go/sim"
	usimcard "github.com/damonto/wwan-go/sim/card"

	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	wwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

func (s *transferRunner) sourceCard(ctx context.Context, currentSettings *settings.Settings, start startRequest) (ilpa.CardIdentity, error) {
	switch start.SourceType {
	case SourceSigmo:
		if s.peer == nil {
			return ilpa.CardIdentity{}, ErrSourceUnsupported
		}
		return ilpa.CardIdentity{EID: s.peer.device.EID}, nil
	case SourceModem:
		modem, err := s.registry.Find(ctx, start.SourceID)
		if err != nil {
			return ilpa.CardIdentity{}, err
		}
		return s.modemCard(ctx, modem, sourceProfileSEID(start.ProfileID))
	case SourceCCID, SourceClientCCID:
		client, err := s.newCCIDLPAClient(ctx, currentSettings, start)
		if err != nil {
			return ilpa.CardIdentity{}, fmt.Errorf("open source eUICC: %w", err)
		}
		eid, err := client.EID()
		if err := errors.Join(err, client.Close()); err != nil {
			return ilpa.CardIdentity{}, fmt.Errorf("read source EID: %w", err)
		}
		return ilpa.CardIdentity{EID: strings.ToUpper(hex.EncodeToString(eid))}, nil
	default:
		return ilpa.CardIdentity{}, ErrSourceUnsupported
	}
}

func (s *transferRunner) verifySourceCard(ctx context.Context, current *settings.Settings, start startRequest) error {
	card, err := s.sourceCard(ctx, current, start)
	if err != nil {
		return err
	}
	if card != start.sourceCard {
		return errors.New("source eUICC changed")
	}
	return nil
}

func (s *sourceConnection) verifyIdentity(ctx context.Context) error {
	identity, err := s.channel.Identity(ctx)
	if err != nil {
		return err
	}
	if identity == nil || identity.ICCID != s.device.ICCID {
		return errors.New("activated source does not match the approved profile")
	}
	return nil
}

func (s *transferRunner) openSource(ctx context.Context, currentSettings *settings.Settings, start startRequest) (*sourceConnection, error) {
	switch start.SourceType {
	case SourceSigmo:
		if s.peer == nil {
			return nil, ErrSourceUnsupported
		}
		return &sourceConnection{channel: s.peer, release: s.peer.closeSource, device: s.peer.device, simType: ts43.SIMTypeESIM}, nil
	case SourceModem:
		modem, err := s.registry.Find(ctx, start.SourceID)
		if err != nil {
			return nil, err
		}
		reader := start.sourceCard.Reader
		if start.sourceCard.EID == "" {
			// A physical SIM has no EID. It must still use a modem reader.
			slot, err := mmodem.ActiveSIMSlot(modem)
			if err != nil {
				return nil, err
			}
			reader = mmodem.CardReader{Slot: slot}
		}
		channel, release, err := openModemSource(ctx, modem, reader)
		if err != nil {
			return nil, err
		}
		imei, err := modem.ThreeGPP().IMEI(ctx)
		if err != nil {
			release()
			return nil, fmt.Errorf("read source IMEI: %w", err)
		}
		device := ts43Device(imei)
		return &sourceConnection{
			channel: channel,
			release: release,
			device:  device,
		}, nil
	case SourceCCID, SourceClientCCID:
		channel, release, err := s.openCCIDSource(ctx, start)
		if err != nil {
			return nil, fmt.Errorf("open CCID reader: %w", err)
		}
		return &sourceConnection{
			channel: channel,
			release: release,
			device:  ts43Device(start.SourceIMEI),
		}, nil
	default:
		return nil, ErrSourceUnsupported
	}
}

func openModemSource(ctx context.Context, modem *mmodem.Modem, expected mmodem.CardReader) (ts43.Channel, func(), error) {
	if expected.Managed {
		release, err := modem.ReserveSIMSlot(ctx)
		if err != nil {
			return nil, nil, err
		}
		defer release()
	}
	if err := checkTransferReader(ctx, modem, expected); err != nil {
		return nil, nil, err
	}
	logger := modem.Logger()
	device, err := mmodem.OpenDevice(modem)
	if expected.Managed {
		if err != nil {
			return nil, nil, err
		}
		// USIM would call ActivateSlot, which can switch back to a physical SIM.
		identity := modem.SIMIdentity()
		if !modem.MatchesSIMActivation(identity) {
			return nil, nil, mmodem.ErrSIMActivationChanged
		}
		reader, err := device.ActiveUSIM(ctx)
		if err != nil {
			return nil, nil, err
		}
		channel, release, err := sourceFromReader(ctx, reader, logger)
		if err != nil {
			return nil, nil, err
		}
		return &boundUSIM{modem: modem, reader: expected, activation: identity, channel: channel}, release, nil
	}
	if err == nil {
		reader, err := device.USIM(ctx)
		if err != nil {
			return nil, nil, err
		}
		return sourceFromReader(ctx, reader, logger)
	}
	if !errors.Is(err, wwan.ErrUnsupported) {
		return nil, nil, err
	}
	reader, err := openATSource(ctx, modem)
	if err != nil {
		return nil, nil, err
	}
	return sourceFromReader(ctx, reader, logger)
}

type sourceCloser interface {
	Close() error
}

func releaseSource(ch sourceCloser, logger *slog.Logger) func() {
	return func() {
		if err := ch.Close(); err != nil {
			logger.Debug("disconnect transfer source", "error", err)
		}
	}
}

func (s *transferRunner) openCCIDSource(ctx context.Context, start startRequest) (ts43.Channel, func(), error) {
	tx, err := s.openReader(ctx, start)
	if err != nil {
		return nil, nil, err
	}
	reader, err := usim.NewReader(tx)
	if err != nil {
		return nil, nil, errors.Join(err, tx.Close())
	}
	return sourceFromReader(ctx, reader, sourceLogger(start))
}

func openATSource(ctx context.Context, modem *mmodem.Modem) (usimcard.Reader, error) {
	port, err := modem.Port(wwanmodem.PortAT)
	if err != nil {
		return nil, err
	}
	tx, err := at.Open(port.Device, 0)
	if err != nil {
		return nil, err
	}
	reader, err := usim.NewReader(tx)
	if err != nil {
		return nil, errors.Join(err, tx.Close())
	}
	return reader, nil
}

func sourceFromReader(ctx context.Context, reader usimcard.Reader, logger *slog.Logger) (ts43.Channel, func(), error) {
	card, err := usim.New(ctx, reader, logger)
	if err != nil {
		return nil, nil, errors.Join(err, reader.Close())
	}
	source, err := ts43.NewSource(card)
	if err != nil {
		return nil, nil, errors.Join(err, card.Close())
	}
	return source, releaseSource(source, logger), nil
}

func (s *transferRunner) activateSourceProfile(ctx context.Context, currentSettings *settings.Settings, start startRequest, option ProfileResponse) error {
	if option.Type == ProfilePhysical {
		return nil
	}
	iccid, err := sgp22.NewICCID(option.ICCID)
	if err != nil {
		return fmt.Errorf("parse source ICCID: %w", err)
	}
	switch start.SourceType {
	case SourceSigmo:
		if s.peer == nil {
			return ErrSourceUnsupported
		}
		return nil
	case SourceModem:
		modem, err := s.registry.Find(ctx, start.SourceID)
		if err != nil {
			return err
		}
		return s.enableModemProfile(ctx, modem, option.SEID, iccid, start.sourceCard)
	case SourceCCID, SourceClientCCID:
		return s.enableCCIDSourceProfile(ctx, currentSettings, start, iccid)
	default:
		return ErrSourceUnsupported
	}
}

func (s *transferRunner) enableCCIDSourceProfile(ctx context.Context, currentSettings *settings.Settings, start startRequest, iccid sgp22.ICCID) error {
	sourceLPA, err := s.newCCIDLPAClient(ctx, currentSettings, start)
	if err != nil {
		return fmt.Errorf("create source LPA client: %w", err)
	}
	defer func() {
		if cerr := sourceLPA.Close(); cerr != nil {
			sourceLPA.Logger().Warn("close source LPA client", "error", cerr)
		}
	}()
	profiles, err := sourceLPA.ListProfile(iccid, nil)
	if err != nil {
		return fmt.Errorf("list source profiles: %w", err)
	}
	if activeProfile(profiles, iccid) {
		return nil
	}
	if err := sourceLPA.EnableProfile(iccid, true); err != nil {
		return fmt.Errorf("enable source profile: %w", err)
	}
	return nil
}

func (s *transferRunner) deleteSourceProfile(ctx context.Context, currentSettings *settings.Settings, start startRequest, rawICCID string) error {
	iccid, err := sgp22.NewICCID(rawICCID)
	if err != nil {
		return fmt.Errorf("parse source ICCID: %w", err)
	}
	if strings.HasPrefix(start.ProfileID, string(ProfilePhysical)+":") {
		return errPhysicalSourceDeletion
	}
	switch start.SourceType {
	case SourceSigmo:
		if s.peer == nil {
			return ErrSourceUnsupported
		}
		return s.peer.delete(ctx, rawICCID)
	case SourceModem:
		return s.deleteModemSourceProfile(ctx, currentSettings, start, iccid)
	case SourceCCID, SourceClientCCID:
		return s.deleteCCIDSourceProfile(ctx, currentSettings, start, iccid)
	default:
		return ErrSourceUnsupported
	}
}

func (s *transferRunner) deleteModemSourceProfile(ctx context.Context, currentSettings *settings.Settings, start startRequest, iccid sgp22.ICCID) error {
	modem, err := s.registry.Find(ctx, start.SourceID)
	if err != nil {
		return err
	}
	profiles, err := s.sourceModemProfiles(ctx, modem, currentSettings)
	if err != nil {
		return err
	}
	seID := sourceProfileSEID(start.ProfileID)
	if err := checkTransferReader(ctx, modem, start.sourceCard.Reader); err != nil {
		return err
	}
	if start.sourceCard.Reader.Managed && !wwan.ICCIDMatches(modem.SIMIdentity().ICCID, iccid.String()) {
		return mmodem.ErrSIMActivationChanged
	}
	if fallback, ok := fallbackModemProfile(profiles, iccid); ok {
		source, err := s.lpaClients.Acquire(ctx, modem, seID)
		if err != nil {
			return fmt.Errorf("open source before fallback: %w", err)
		}
		if source.Reader() != start.sourceCard.Reader {
			return errors.Join(mmodem.ErrSIMActivationChanged, source.Close())
		}
		if err := errors.Join(checkSourceFallback(source, start.sourceCard, iccid), source.Close()); err != nil {
			return err
		}
		card := start.sourceCard
		if fallback.seID != seID {
			if card.Reader.Managed {
				return mmodem.ErrSIMActivationChanged
			}
			card, err = s.modemCard(ctx, modem, fallback.seID)
			if err != nil {
				return err
			}
			if card.Reader != start.sourceCard.Reader {
				return mmodem.ErrSIMActivationChanged
			}
		}
		if err := s.enableModemProfile(ctx, modem, fallback.seID, fallback.profile.ICCID, card); err != nil {
			return err
		}
		modem, err = s.registry.Find(ctx, start.SourceID)
		if err != nil {
			return err
		}
		return s.deleteModemProfile(ctx, modem, seID, iccid, start.sourceCard)
	}
	if start.sourceCard.Reader.Managed {
		// Disabling the last active profile invalidates the local channel.
		// The application reopens the original eUICC before deleting it.
		return s.deleteModemProfile(ctx, modem, seID, iccid, start.sourceCard)
	}
	sourceLPA, err := s.lpaClients.Acquire(ctx, modem, seID)
	if err != nil {
		return fmt.Errorf("create source LPA client: %w", err)
	}
	defer func() {
		if cerr := sourceLPA.Close(); cerr != nil {
			sourceLPA.Logger().Warn("close source LPA client", "error", cerr)
		}
	}()
	card, err := ilpa.ReadCardIdentity(ctx, sourceLPA)
	if err != nil {
		return err
	}
	if card != start.sourceCard {
		return mmodem.ErrSIMActivationChanged
	}
	if err := sourceLPA.DeleteSource(ctx, iccid); err != nil {
		return fmt.Errorf("delete source profile: %w", err)
	}
	return nil
}

type sourceModemProfile struct {
	seID    string
	profile *sgp22.ProfileInfo
}

func (s *transferRunner) sourceModemProfiles(ctx context.Context, modem *mmodem.Modem, _ *settings.Settings) ([]sourceModemProfile, error) {
	reader, err := modem.ActiveCardReader(ctx)
	if err != nil {
		return nil, err
	}
	ses, err := s.lpaClients.SecureElements(ctx, modem)
	if err != nil {
		return nil, fmt.Errorf("discover source eUICC SEs: %w", err)
	}
	var out []sourceModemProfile
	for _, se := range ses {
		sourceLPA, err := s.lpaClients.Acquire(ctx, modem, se.ID)
		if err != nil {
			return nil, fmt.Errorf("create source LPA client for %s: %w", se.ID, err)
		}
		if sourceLPA.Reader() != reader {
			return nil, errors.Join(mmodem.ErrSIMActivationChanged, sourceLPA.Close())
		}
		if err := sourceLPA.CheckProvisioning(ctx); err != nil {
			return nil, errors.Join(err, sourceLPA.Close())
		}
		profiles, err := sourceLPA.ListProfile(nil, nil)
		if err := errors.Join(err, sourceLPA.Close()); err != nil {
			return nil, fmt.Errorf("list source profiles for %s: %w", se.ID, err)
		}
		for _, profile := range profiles {
			out = append(out, sourceModemProfile{seID: se.ID, profile: profile})
		}
	}
	return out, nil
}

func (s *transferRunner) deleteModemProfile(ctx context.Context, modem *mmodem.Modem, seID string, iccid sgp22.ICCID, card ilpa.CardIdentity) error {
	if s.deleteProfile == nil {
		return errors.New("delete profile dependency is missing")
	}
	ctx, err := mutationContext(ctx, modem, card)
	if err != nil {
		return err
	}
	return s.deleteProfile(ctx, modem, seID, iccid)
}

func (s *transferRunner) deleteCCIDSourceProfile(ctx context.Context, currentSettings *settings.Settings, start startRequest, iccid sgp22.ICCID) error {
	sourceLPA, err := s.newCCIDLPAClient(ctx, currentSettings, start)
	if err != nil {
		return fmt.Errorf("create source LPA client: %w", err)
	}
	defer func() {
		if cerr := sourceLPA.Close(); cerr != nil {
			sourceLPA.Logger().Warn("close source LPA client", "error", cerr)
		}
	}()
	profiles, err := sourceLPA.ListProfile(nil, nil)
	if err != nil {
		return fmt.Errorf("list source profiles: %w", err)
	}
	if fallback, ok := fallbackProfile(profiles, iccid); ok && fallback.ProfileState != sgp22.ProfileEnabled {
		if err := checkSourceFallback(sourceLPA, start.sourceCard, iccid); err != nil {
			return err
		}
		if err := sourceLPA.EnableProfile(fallback.ICCID, true); err != nil {
			return fmt.Errorf("enable source fallback profile: %w", err)
		}
	}
	if err := sourceLPA.DeleteSource(ctx, iccid); err != nil {
		return fmt.Errorf("delete source profile: %w", err)
	}
	return nil
}

type sourceProfileReader interface {
	EID() ([]byte, error)
	ListProfile(any, []bertlv.Tag) ([]*sgp22.ProfileInfo, error)
}

// Switching to a fallback disables the source before Delete can check its
// policy. Read the approved profile's rules on its original eUICC first.
func checkSourceFallback(client sourceProfileReader, card ilpa.CardIdentity, iccid sgp22.ICCID) error {
	eid, err := client.EID()
	if err != nil {
		return fmt.Errorf("read source EID before fallback: %w", err)
	}
	if len(eid) != 16 || !strings.EqualFold(hex.EncodeToString(eid), card.EID) {
		return mmodem.ErrSIMActivationChanged
	}
	profiles, err := client.ListProfile(iccid, []bertlv.Tag{sgp22.TagProfilePolicyRules})
	if err != nil {
		return fmt.Errorf("read source profile policy: %w", err)
	}
	if len(profiles) != 1 || profiles[0] == nil || !bytes.Equal(profiles[0].ICCID, iccid) || profiles[0].ProfileState != sgp22.ProfileEnabled {
		return mmodem.ErrSIMActivationChanged
	}
	rules := profiles[0].ProfilePolicyRules
	if rules.DisablingNotAllowed || rules.DeletionNotAllowed {
		return sgp22.ErrPolicyNotAllowed
	}
	return nil
}

func sourceProfileSEID(profileID string) string {
	seID, _, ok := strings.Cut(profileID, ":")
	if !ok {
		return ilpa.SEIDDefault
	}
	return seID
}

func fallbackModemProfile(profiles []sourceModemProfile, source sgp22.ICCID) (sourceModemProfile, bool) {
	for _, profile := range profiles {
		if profile.profile == nil || profile.profile.ICCID.String() == source.String() {
			continue
		}
		return profile, true
	}
	return sourceModemProfile{}, false
}

func fallbackProfile(profiles []*sgp22.ProfileInfo, source sgp22.ICCID) (*sgp22.ProfileInfo, bool) {
	for _, profile := range profiles {
		if profile == nil || profile.ICCID.String() == source.String() {
			continue
		}
		return profile, true
	}
	return nil, false
}

func activeProfile(profiles []*sgp22.ProfileInfo, iccid sgp22.ICCID) bool {
	for _, profile := range profiles {
		if profile == nil || profile.ICCID.String() != iccid.String() {
			continue
		}
		return profile.ProfileState == sgp22.ProfileEnabled
	}
	return false
}

func listCCIDReaders(ctx context.Context) ([]string, error) {
	readers, err := ccid.ListReaders(ctx)
	if err != nil {
		slog.Debug("list CCID readers", "error", err)
		if errors.Is(err, ccid.ErrServiceUnavailable) {
			return nil, nil
		}
		return nil, err
	}
	return readers, nil
}

func sourceLockKey(sourceType SourceType, sourceID string) string {
	return string(sourceType) + ":" + sourceID
}

func sourceLogger(start startRequest) *slog.Logger {
	switch start.SourceType {
	case SourceCCID, SourceClientCCID:
		logger := mmodem.LoggerForIMEI(start.SourceIMEI)
		if reader := strings.TrimSpace(start.SourceID); reader != "" {
			logger = logger.With("reader", reader)
		}
		return logger
	case SourceModem:
		return mmodem.LoggerForIMEI(start.SourceID)
	default:
		return mmodem.LoggerForIMEI("")
	}
}

func modemName(currentSettings *settings.Settings, modem *mmodem.Modem) string {
	if alias := currentSettings.FindModem(modem.EquipmentIdentifier).Alias; alias != "" {
		return alias
	}
	return modem.Model
}

func (s *transferRunner) newCCIDLPAClient(ctx context.Context, currentSettings *settings.Settings, start startRequest) (*ilpa.Client, error) {
	return ilpa.NewWithChannelFactory(ctx, ilpa.ChannelConfig{
		LockKey:  s.readerLockKey(start),
		Settings: currentSettings,
		Logger:   sourceLogger(start),
	}, func(ctx context.Context) (driver.SmartCardChannel, error) {
		if start.SourceType == SourceClientCCID {
			tx, err := s.openReader(ctx, start)
			if err != nil {
				return nil, err
			}
			return iso7816.NewChannel(tx), nil
		}
		return eccid.NewWithReader(start.SourceID), nil
	})
}

func (s *transferRunner) openReader(ctx context.Context, start startRequest) (usimcard.Transmitter, error) {
	if start.SourceType == SourceCCID {
		return ccid.Open(ctx, start.SourceID)
	}
	if start.SourceType != SourceClientCCID || s.remote == nil || s.remote.sourceID != start.SourceID {
		return nil, ErrSourceUnsupported
	}
	return s.remote.open(ctx)
}

func (s *transferRunner) readerLockKey(start startRequest) string {
	if start.SourceType == SourceClientCCID && s.remote != nil {
		// Reader names are local to each client, not global to the server.
		return s.remote.lockKey
	}
	return sourceLockKey(start.SourceType, start.SourceID)
}
