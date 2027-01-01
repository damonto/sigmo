package esim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/damonto/euicc-go/bertlv"
	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/wwan-go/qcom"

	"github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

const (
	profileConfirmAttempts = 3
	notificationAttempts   = 3
)

type lifecycle struct {
	settings         *settings.Settings
	store            *settings.Store
	newClient        lifecycleClientFactory
	modems           func(context.Context) (map[string]*mmodem.Modem, error)
	ensureSIMVisible func(context.Context, *mmodem.Modem, mmodem.SIMTarget) (*mmodem.Modem, error)
}

type enableSession struct {
	l               *lifecycle
	modem           *mmodem.Modem
	seID            string
	iccid           sgp22.ICCID
	previousICCID   string
	previousEnabled bool
	reader          mmodem.CardReader
	client          lifecycleClient
	lastSeq         sgp22.SequenceNumber
	notifications   []sgp22.SequenceNumber
	eid             []byte
}

type deleteSession struct {
	disableSource bool
	l             *lifecycle
	seID          string
	modem         *mmodem.Modem
	client        lifecycleClient
	iccid         sgp22.ICCID
}

type lifecycleClient interface {
	Reader() mmodem.CardReader
	EID() ([]byte, error)
	ListProfile(any, []bertlv.Tag) ([]*sgp22.ProfileInfo, error)
	ListNotification(...sgp22.NotificationEvent) ([]*sgp22.NotificationMetadata, error)
	RetrieveNotificationList(any) ([]*sgp22.PendingNotification, error)
	HandleNotification(*sgp22.PendingNotification) error
	EnableProfile(any, bool) error
	DisableSource(context.Context, sgp22.ICCID) error
	Delete(context.Context, sgp22.ICCID) error
	RemoveNotificationFromList(sgp22.SequenceNumber) error
	Invalidate() error
	Close() error
}

type lifecycleClientFactory func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error)

var (
	ErrActiveProfileCannotDelete = errors.New("active profile cannot be deleted")
	ErrProfileNotFound           = errors.New("profile not found")
	ErrProfileAlreadyActive      = errors.New("profile already active")
)

func newLifecycle(store *settings.Store, registry *mmodem.Registry, clients *lpa.Pool) *lifecycle {
	return &lifecycle{
		store:            store,
		newClient:        newLifecycleClient(clients),
		ensureSIMVisible: registry.EnsureSIMVisible,
		modems:           registry.Modems,
	}
}

func newLifecycleClient(clients *lpa.Pool) lifecycleClientFactory {
	return func(ctx context.Context, modem *mmodem.Modem, _ *settings.Settings, seID string) (lifecycleClient, error) {
		return clients.Acquire(ctx, modem, seID)
	}
}

func (l *lifecycle) settingsSnapshot() *settings.Settings {
	if l.store != nil {
		currentSettings := l.store.Snapshot()
		return &currentSettings
	}
	if l.settings != nil {
		return l.settings
	}
	return settings.Default()
}

func (l *lifecycle) PrepareEnable(ctx context.Context, modem *mmodem.Modem, seID string, iccid sgp22.ICCID) (*enableSession, error) {
	currentSettings := l.settingsSnapshot()
	client, err := l.newClient(ctx, modem, currentSettings, seID)
	if err != nil {
		return nil, fmt.Errorf("create LPA client: %w", err)
	}
	session := &enableSession{
		l:             l,
		modem:         modem,
		seID:          seID,
		iccid:         iccid,
		previousICCID: activeModemICCID(modem),
		reader:        client.Reader(),
		client:        client,
	}
	release := false
	defer func() {
		if !release {
			session.Close()
		}
	}()

	profiles, err := client.ListProfile(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("list profiles: %w", err)
	}
	profile, ok := profileByICCID(profiles, iccid)
	if !ok {
		return nil, ErrProfileNotFound
	}
	if profile.ProfileState == sgp22.ProfileEnabled {
		return nil, ErrProfileAlreadyActive
	}
	if previous, parseErr := sgp22.NewICCID(strings.TrimRight(session.previousICCID, "fF")); parseErr == nil {
		if old, ok := profileByICCID(profiles, previous); ok {
			session.previousEnabled = old.ProfileState == sgp22.ProfileEnabled
		}
	}
	session.eid, err = client.EID()
	if err != nil {
		return nil, fmt.Errorf("read eUICC identity: %w", err)
	}

	session.lastSeq, err = lastNotificationSequence(client)
	if err != nil {
		return nil, err
	}
	release = true
	return session, nil
}

func lastNotificationSequence(client lifecycleClient) (sgp22.SequenceNumber, error) {
	notifications, err := client.ListNotification()
	if err != nil {
		return 0, fmt.Errorf("list notifications: %w", err)
	}
	var last sgp22.SequenceNumber
	for _, notification := range notifications {
		last = max(last, notification.SequenceNumber)
	}
	return last, nil
}

func (s *enableSession) Enable(ctx context.Context) (*mmodem.Modem, error) {
	defer s.Close()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Readers that manage activation need the original SIM identity until
	// the command completes. Other readers require a terminal refresh.
	refresh := !s.reader.Managed
	if refresh {
		s.modem.InvalidateSIMActivation()
	}
	enableErr := s.client.EnableProfile(s.iccid, refresh)
	if s.reader.Managed && !rejectedEnable(enableErr) {
		s.modem.InvalidateSIMActivation()
	}
	if enableErr != nil && !isProfileTransportError(enableErr) {
		return nil, fmt.Errorf("enable profile %s: %w", s.iccid.String(), enableErr)
	}

	if s.reader.Managed {
		s.Close()
	} else if err := s.invalidateClient(); err != nil {
		slog.Warn("invalidate LPA client after profile enable", "imei", s.modem.EquipmentIdentifier, "error", err)
	}
	active, err := s.waitForEnabled(ctx, s.modem)
	if err != nil {
		if enableErr != nil {
			return nil, errors.Join(fmt.Errorf("enable profile %s: %w", s.iccid.String(), enableErr), err)
		}
		return nil, err
	}
	if enableErr != nil {
		slog.Info("confirmed eSIM profile enable after transport error", "imei", s.modem.EquipmentIdentifier, "error", enableErr)
	}
	return active, nil
}

func rejectedEnable(err error) bool {
	var rejection *sgp22.ProfileOperationError
	return errors.As(err, &rejection) || errors.Is(err, sgp22.ErrCatBusy) ||
		errors.Is(err, sgp22.ErrPolicyNotAllowed) || errors.Is(err, mmodem.ErrReaderNotReady)
}

// These transport errors do not establish whether the card accepted Enable.
// Card-level rejections (including CAT busy and policy errors) remain errors.
func isProfileTransportError(err error) bool {
	return errors.Is(err, mmodem.ErrOperationUncertain) || mmodem.IsTransientRestartError(err) ||
		errors.Is(err, lpa.ErrModemRetired) ||
		errors.Is(err, qcom.QMIErrorInternal) || errors.Is(err, qcom.QMIErrorInvalidArgument) ||
		errors.Is(err, qcom.QMIErrorAborted) || errors.Is(err, qcom.QMIErrorInvalidClientID)
}

func (s *enableSession) waitForEnabled(ctx context.Context, target *mmodem.Modem) (*mmodem.Modem, error) {
	// A managed SIM can be reported as physical. Wait on its active
	// slot without asking the modem to activate a fallback SIM.
	want := mmodem.SIMTarget{
		ICCID:             s.iccid.String(),
		PreviousICCID:     s.previousICCID,
		RequireEUICC:      !s.reader.Managed,
		AllowLocked:       !s.reader.Managed,
		RequireActiveSlot: s.reader.Managed,
	}
	if s.reader.Managed && s.modem.SIMIdentity().Slot != 0 {
		want.Slot = uint32(s.reader.Slot)
	}
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var err error
		target, err = s.l.ensureSIMVisible(ctx, target, want)
		if err != nil {
			return nil, fmt.Errorf("wait for modem readiness: %w", err)
		}
		if err = s.confirmEnabled(ctx, target); err == nil {
			return target, nil
		}
		// Only retry readback while the reader completes activation.
		waiting := s.reader.Managed && errors.Is(err, mmodem.ErrReaderNotReady)
		if !waiting && (!isProfileTransportError(err) || attempt >= profileConfirmAttempts) {
			return nil, err
		}
		if err := waitForProfileRetry(ctx); err != nil {
			return nil, err
		}
	}
}

func (s *enableSession) notify(ctx context.Context, target *mmodem.Modem, registry modemRegistry) {
	if s.reader.Managed && len(s.notifications) == 0 {
		return
	}
	var err error
	for attempt := 1; attempt <= notificationAttempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		err = s.sendPendingNotifications(ctx, target)
		if err == nil {
			return
		}
		if !errors.Is(err, lpa.ErrModemRetired) || attempt == notificationAttempts {
			break
		}
		if err = waitForProfileRetry(ctx); err != nil {
			break
		}
		// Another profile may already be enabled now that coordination is
		// released. Notifications belong to the eUICC, not its active profile.
		target, err = registry.Find(ctx, s.modem.EquipmentIdentifier)
		if err != nil {
			break
		}
	}
	if ctx.Err() == nil {
		slog.Warn("handle eSIM profile notifications", "error", err, "imei", s.modem.EquipmentIdentifier)
	}
}

func waitForProfileRetry(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
		return nil
	}
}

// Reacquiring the same SE ID after a SIM change can return another card.
// Check both the reader and the EID before using the fresh lease.
func (l *lifecycle) reopen(ctx context.Context, modem *mmodem.Modem, seID string, reader mmodem.CardReader, eid []byte) (lifecycleClient, error) {
	client, err := l.newClient(ctx, modem, l.settingsSnapshot(), seID)
	if err != nil {
		return nil, fmt.Errorf("reopen eUICC: %w", err)
	}
	if client.Reader() != reader {
		return nil, errors.Join(errors.New("eUICC reader changed"), client.Close())
	}
	current, err := client.EID()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("confirm eUICC identity: %w", err), client.Close())
	}
	if !bytes.Equal(current, eid) {
		return nil, errors.Join(errors.New("eUICC changed"), client.Close())
	}
	return client, nil
}

func closeLifecycleClient(modem *mmodem.Modem, client lifecycleClient) {
	if err := client.Close(); err != nil {
		modem.Logger().Warn("close LPA client", "error", err)
	}
}

func (s *enableSession) confirmEnabled(ctx context.Context, modem *mmodem.Modem) error {
	client, err := s.l.reopen(ctx, modem, s.seID, s.reader, s.eid)
	if err != nil {
		return err
	}
	defer closeLifecycleClient(modem, client)
	profiles, err := client.ListProfile(s.iccid, nil)
	if err != nil {
		return fmt.Errorf("confirm enabled profile: %w", err)
	}
	if !activeProfile(profiles, s.iccid) {
		return errors.New("target eSIM profile is not enabled")
	}
	if s.reader.Managed {
		// Capture only this switch's notifications before releasing the
		// lease. Later requests may add new receipts before delivery.
		s.notifications, err = notificationSequences(client, s.lastSeq, s.switchNotification)
		if err != nil {
			modem.Logger().Warn("list profile switch notifications", "error", err)
		}
	}
	return nil
}

func activeModemICCID(modem *mmodem.Modem) string {
	if modem == nil {
		return ""
	}
	sim := modem.Snapshot().SIM
	if sim == nil {
		return ""
	}
	return strings.TrimSpace(sim.Identifier)
}

func (s *enableSession) Close() {
	if s == nil || s.client == nil {
		return
	}
	closeLifecycleClient(s.modem, s.client)
	s.client = nil
}

func (s *enableSession) invalidateClient() error {
	if s == nil || s.client == nil {
		return nil
	}
	client := s.client
	s.client = nil
	return client.Invalidate()
}

// PrepareDelete validates the target while retaining the card lease for deletion.
func (l *lifecycle) PrepareDelete(ctx context.Context, modem *mmodem.Modem, seID string, iccid sgp22.ICCID) (*deleteSession, error) {
	currentSettings := l.settingsSnapshot()
	client, err := l.newClient(ctx, modem, currentSettings, seID)
	if err != nil {
		return nil, fmt.Errorf("create LPA client: %w", err)
	}
	session := &deleteSession{l: l, seID: seID, modem: modem, client: client, iccid: iccid}
	release := false
	defer func() {
		if !release {
			session.Close()
		}
	}()

	reader, approved := lpa.ApprovedSource(ctx, iccid)
	approvedSource := approved && reader == client.Reader()
	var tags []bertlv.Tag
	if approvedSource {
		tags = []bertlv.Tag{sgp22.TagProfilePolicyRules}
	}
	profiles, err := client.ListProfile(nil, tags)
	if err != nil {
		return nil, fmt.Errorf("list profiles: %w", err)
	}
	profile, ok := profileByICCID(profiles, iccid)
	if !ok {
		return nil, ErrProfileNotFound
	}
	if profile.ProfileState == sgp22.ProfileEnabled {
		if !approvedSource {
			return nil, ErrActiveProfileCannotDelete
		}
		if profile.ProfilePolicyRules.DisablingNotAllowed || profile.ProfilePolicyRules.DeletionNotAllowed {
			return nil, sgp22.ErrPolicyNotAllowed
		}
		session.disableSource = true
	}
	release = true
	return session, nil
}

func (s *deleteSession) Close() {
	if s.client == nil {
		return
	}
	closeLifecycleClient(s.modem, s.client)
	s.client = nil
}

func activeProfile(profiles []*sgp22.ProfileInfo, iccid sgp22.ICCID) bool {
	profile, ok := profileByICCID(profiles, iccid)
	return ok && profile.ProfileState == sgp22.ProfileEnabled
}

func profileByICCID(profiles []*sgp22.ProfileInfo, iccid sgp22.ICCID) (*sgp22.ProfileInfo, bool) {
	for _, profile := range profiles {
		if profile == nil {
			continue
		}
		if bytes.Equal(profile.ICCID, iccid) {
			return profile, true
		}
	}
	return nil, false
}

func (s *enableSession) switchNotification(n *sgp22.NotificationMetadata) bool {
	// An ICCID is optional in NotificationMetadata.
	switch n.ProfileManagementOperation {
	case sgp22.NotificationEventEnable:
		return len(n.ICCID) == 0 || bytes.Equal(n.ICCID, s.iccid)
	case sgp22.NotificationEventDisable:
		return len(n.ICCID) == 0 || n.ICCID.String() == strings.TrimRight(s.previousICCID, "fF")
	default:
		return false
	}
}

func (s *enableSession) sendPendingNotifications(ctx context.Context, modem *mmodem.Modem) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	client, err := s.l.reopen(ctx, modem, s.seID, s.reader, s.eid)
	if err != nil {
		return err
	}
	defer closeLifecycleClient(modem, client)
	sequences := s.notifications
	if !s.reader.Managed {
		sequences, err = notificationSequences(client, s.lastSeq, nil)
		if err != nil {
			return err
		}
	}
	return deliverNotifications(ctx, client, sequences, true)
}

func notificationSequences(client lifecycleClient, after sgp22.SequenceNumber, match func(*sgp22.NotificationMetadata) bool) ([]sgp22.SequenceNumber, error) {
	notifications, err := client.ListNotification()
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	var sequences []sgp22.SequenceNumber
	for _, n := range notifications {
		if n.SequenceNumber > after && (match == nil || match(n)) {
			sequences = append(sequences, n.SequenceNumber)
		}
	}
	return sequences, nil
}

// Deletion keeps the on-card receipt, matching Client.Delete. Enabling
// acknowledges only sequences with every payload successfully delivered.
func deliverNotifications(ctx context.Context, client lifecycleClient, sequences []sgp22.SequenceNumber, remove bool) error {
	var errs error
	for _, sequence := range sequences {
		if err := ctx.Err(); err != nil {
			return errors.Join(errs, err)
		}
		pending, err := client.RetrieveNotificationList(sequence)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("retrieve notification %d: %w", sequence, err))
			continue
		}
		if len(pending) == 0 {
			errs = errors.Join(errs, fmt.Errorf("retrieve notification %d: payload not found", sequence))
			continue
		}
		handled := true
		for _, item := range pending {
			if err := ctx.Err(); err != nil {
				return errors.Join(errs, err)
			}
			if err := client.HandleNotification(item); err != nil {
				errs = errors.Join(errs, fmt.Errorf("send notification %d: %w", sequence, err))
				handled = false
			}
		}
		if !handled || !remove {
			continue
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(errs, err)
		}
		if err := client.RemoveNotificationFromList(sequence); err != nil {
			errs = errors.Join(errs, fmt.Errorf("remove notification %d: %w", sequence, err))
		}
	}
	return errs
}
