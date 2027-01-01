package esim

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/damonto/euicc-go/bertlv"
	elpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

func TestActiveProfile(t *testing.T) {
	t.Parallel()

	target, err := sgp22.NewICCID("8985200012345678901")
	if err != nil {
		t.Fatalf("NewICCID() error = %v", err)
	}
	other, err := sgp22.NewICCID("8985200099999999999")
	if err != nil {
		t.Fatalf("NewICCID() error = %v", err)
	}

	tests := []struct {
		name     string
		profiles []*sgp22.ProfileInfo
		want     bool
	}{
		{
			name: "target enabled",
			profiles: []*sgp22.ProfileInfo{
				{ICCID: target, ProfileState: sgp22.ProfileEnabled},
			},
			want: true,
		},
		{
			name: "target disabled",
			profiles: []*sgp22.ProfileInfo{
				{ICCID: target, ProfileState: sgp22.ProfileDisabled},
			},
			want: false,
		},
		{
			name: "other enabled",
			profiles: []*sgp22.ProfileInfo{
				{ICCID: other, ProfileState: sgp22.ProfileEnabled},
			},
			want: false,
		},
		{
			name: "nil profile",
			profiles: []*sgp22.ProfileInfo{
				nil,
			},
			want: false,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := activeProfile(tt.profiles, target); got != tt.want {
				t.Fatalf("activeProfile() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLifecycleClientCreationUsesOperationContext(t *testing.T) {
	iccid, err := sgp22.NewICCID("8985200012345678901")
	if err != nil {
		t.Fatalf("NewICCID() error = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	l := &lifecycle{
		newClient: func(ctx context.Context, _ *mmodem.Modem, _ *settings.Settings, _ string) (lifecycleClient, error) {
			return nil, ctx.Err()
		},
	}
	modem := &mmodem.Modem{EquipmentIdentifier: "354015820228039"}

	tests := []struct {
		name string
		run  func() error
	}{
		{
			name: "prepare enable",
			run: func() error {
				_, err := l.PrepareEnable(ctx, modem, "default", iccid)
				return err
			},
		},
		{
			name: "delete",
			run: func() error {
				_, err := l.PrepareDelete(ctx, modem, "default", iccid)
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.run(); !errors.Is(err, context.Canceled) {
				t.Fatalf("operation error = %v, want %v", err, context.Canceled)
			}
		})
	}
}

func TestEnableSessionEnable(t *testing.T) {
	iccid, err := sgp22.NewICCID("8985200012345678901")
	if err != nil {
		t.Fatalf("NewICCID() error = %v", err)
	}
	enableErr := errors.New("qmi enable returned unknown")
	ensureErr := errors.New("SIM not visible")
	notificationErr := errors.New("notification endpoint unavailable")
	current := &mmodem.Modem{
		EquipmentIdentifier: "354015820228039",
		SIM:                 &mmodem.SIM{Identifier: "8985200099999999999"},
	}
	visibleModem := &mmodem.Modem{EquipmentIdentifier: current.EquipmentIdentifier}

	tests := []struct {
		name              string
		enableErr         error
		ensureErr         error
		notificationErr   error
		wantErr           error
		wantEnsure        bool
		wantReleased      bool
		wantInvalidated   bool
		wantNotifications bool
		wantRefreshes     []bool
	}{
		{
			name:              "enable succeeds",
			wantEnsure:        true,
			wantReleased:      true,
			wantInvalidated:   true,
			wantNotifications: true,
			wantRefreshes:     []bool{true},
		},
		{
			name:          "CAT busy is returned",
			enableErr:     sgp22.ErrCatBusy,
			wantErr:       sgp22.ErrCatBusy,
			wantReleased:  true,
			wantRefreshes: []bool{true},
		},
		{
			name:              "notification failure is best effort",
			notificationErr:   notificationErr,
			wantEnsure:        true,
			wantReleased:      true,
			wantInvalidated:   true,
			wantNotifications: true,
			wantRefreshes:     []bool{true},
		},
		{
			name:            "ensure SIM visible error is returned",
			ensureErr:       ensureErr,
			wantErr:         ensureErr,
			wantEnsure:      true,
			wantReleased:    true,
			wantInvalidated: true,
			wantRefreshes:   []bool{true},
		},
		{
			name:          "enable error returns original error immediately",
			enableErr:     enableErr,
			wantErr:       enableErr,
			wantReleased:  true,
			wantRefreshes: []bool{true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enableClient := &fakeLifecycleClient{enableErr: tt.enableErr}
			notificationClient := &fakeLifecycleClient{
				notifications: []*sgp22.NotificationMetadata{
					{SequenceNumber: 2},
				},
				sendErr: tt.notificationErr,
			}
			confirmationClient := &fakeLifecycleClient{profiles: []*sgp22.ProfileInfo{{ICCID: iccid, ProfileState: sgp22.ProfileEnabled}}}
			factoryClients := []lifecycleClient{confirmationClient, notificationClient}

			var ensureCalled bool
			l := &lifecycle{
				settings: &settings.Settings{},
				newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
					if len(factoryClients) == 0 {
						return &fakeLifecycleClient{profiles: disabledProfiles(iccid)}, nil
					}
					client := factoryClients[0]
					factoryClients = factoryClients[1:]
					return client, nil
				},
				ensureSIMVisible: func(ctx context.Context, modem *mmodem.Modem, target mmodem.SIMTarget) (*mmodem.Modem, error) {
					_ = ctx.Err()
					ensureCalled = true
					if modem != current {
						t.Fatalf("modem = %p, want %p", modem, current)
					}
					if target.ICCID != iccid.String() {
						t.Fatalf("target ICCID = %q, want %q", target.ICCID, iccid.String())
					}
					if target.PreviousICCID != "8985200099999999999" {
						t.Fatalf("previous ICCID = %q, want %q", target.PreviousICCID, "8985200099999999999")
					}
					if !target.RequireEUICC {
						t.Fatal("RequireEUICC = false, want true")
					}
					if !target.AllowLocked {
						t.Fatal("AllowLocked = false, want true")
					}
					if tt.ensureErr != nil {
						return nil, tt.ensureErr
					}
					return visibleModem, nil
				},
			}
			session := &enableSession{
				l:             l,
				modem:         current,
				iccid:         iccid,
				previousICCID: activeModemICCID(current),
				client:        enableClient,
				lastSeq:       1,
			}

			active, err := session.Enable(t.Context())
			if active != nil {
				session.notify(t.Context(), active, testModemFinder{visibleModem})
			}
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Enable() error = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("Enable() error = %v", err)
			}
			if ensureCalled != tt.wantEnsure {
				t.Fatalf("ensure called = %v, want %v", ensureCalled, tt.wantEnsure)
			}
			if enableClient.released != tt.wantReleased {
				t.Fatalf("enable lease released = %v, want %v", enableClient.released, tt.wantReleased)
			}
			if enableClient.invalidated != tt.wantInvalidated {
				t.Fatalf("enable lease invalidated = %v, want %v", enableClient.invalidated, tt.wantInvalidated)
			}
			if !slices.Equal(enableClient.enableRefreshes, tt.wantRefreshes) {
				t.Fatalf("enable refreshes = %v, want %v", enableClient.enableRefreshes, tt.wantRefreshes)
			}
			if tt.wantNotifications && notificationClient.sentNotifications != 1 {
				t.Fatalf("sent notifications = %d, want 1", notificationClient.sentNotifications)
			}
		})
	}
}

func TestSendPendingNotificationsKeepsFailedNotification(t *testing.T) {
	wantErr := errors.New("notification endpoint unavailable")
	client := &fakeLifecycleClient{
		notifications: []*sgp22.NotificationMetadata{{SequenceNumber: 2}},
		sendErrors:    []error{wantErr, nil},
	}
	l := &lifecycle{
		newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
			return client, nil
		},
	}
	modem := &mmodem.Modem{EquipmentIdentifier: "354015820228039"}

	session := &enableSession{l: l, seID: "default", lastSeq: 1}
	err := session.sendPendingNotifications(t.Context(), modem)
	if !errors.Is(err, wantErr) {
		t.Fatalf("first sendPendingNotifications() error = %v, want %v", err, wantErr)
	}
	if client.removedNotifications != 0 || len(client.notifications) != 1 {
		t.Fatalf("failed notification was removed: removed = %d, pending = %d", client.removedNotifications, len(client.notifications))
	}
	if err := session.sendPendingNotifications(t.Context(), modem); err != nil {
		t.Fatalf("second sendPendingNotifications() error = %v", err)
	}
	if client.sentNotifications != 2 || client.removedNotifications != 1 || len(client.notifications) != 0 {
		t.Fatalf("notification attempts/removals/pending = %d/%d/%d, want 2/1/0", client.sentNotifications, client.removedNotifications, len(client.notifications))
	}
}

type fakeLifecycleClient struct {
	reader               mmodem.CardReader
	eid                  []byte
	eidErr               error
	profiles             []*sgp22.ProfileInfo
	notifications        []*sgp22.NotificationMetadata
	enableErr            error
	listProfileErr       error
	listNotificationErr  error
	disableErr           error
	disables             int
	deleteErr            error
	sendErr              error
	sendErrors           []error
	removeErr            error
	released             bool
	invalidated          bool
	enableRefreshes      []bool
	sentNotifications    int
	removedNotifications int
}

func (f *fakeLifecycleClient) Reader() mmodem.CardReader { return f.reader }

func (f *fakeLifecycleClient) EID() ([]byte, error) {
	return f.eid, f.eidErr
}

func (f *fakeLifecycleClient) ListProfile(any, []bertlv.Tag) ([]*sgp22.ProfileInfo, error) {
	return f.profiles, f.listProfileErr
}

func (f *fakeLifecycleClient) ListNotification(...sgp22.NotificationEvent) ([]*sgp22.NotificationMetadata, error) {
	return f.notifications, f.listNotificationErr
}

func (f *fakeLifecycleClient) EnableProfile(_ any, refresh bool) error {
	f.enableRefreshes = append(f.enableRefreshes, refresh)
	return f.enableErr
}

func (f *fakeLifecycleClient) DisableSource(context.Context, sgp22.ICCID) error {
	f.disables++
	return f.disableErr
}

func (f *fakeLifecycleClient) Delete(context.Context, sgp22.ICCID) error {
	return f.deleteErr
}

func (f *fakeLifecycleClient) RetrieveNotificationList(sequence any) ([]*sgp22.PendingNotification, error) {
	seq, ok := sequence.(sgp22.SequenceNumber)
	if !ok {
		return nil, errors.New("notification sequence is required")
	}
	for _, notification := range f.notifications {
		if notification != nil && notification.SequenceNumber == seq {
			return []*sgp22.PendingNotification{{Notification: notification}}, nil
		}
	}
	return nil, nil
}

func (f *fakeLifecycleClient) HandleNotification(*sgp22.PendingNotification) error {
	f.sentNotifications++
	if len(f.sendErrors) > 0 {
		err := f.sendErrors[0]
		f.sendErrors = f.sendErrors[1:]
		return err
	}
	return f.sendErr
}

func (f *fakeLifecycleClient) RemoveNotificationFromList(sequence sgp22.SequenceNumber) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removedNotifications++
	f.notifications = slices.DeleteFunc(f.notifications, func(notification *sgp22.NotificationMetadata) bool {
		return notification != nil && notification.SequenceNumber == sequence
	})
	return nil
}

func (f *fakeLifecycleClient) Close() error {
	f.released = true
	return nil
}

func (f *fakeLifecycleClient) Invalidate() error {
	f.released = true
	f.invalidated = true
	return nil
}

func disabledProfiles(iccid sgp22.ICCID) []*sgp22.ProfileInfo {
	return []*sgp22.ProfileInfo{
		{ICCID: iccid, ProfileState: sgp22.ProfileDisabled},
	}
}

func TestEnableNotificationFollowsReplacementWithoutWaitingForOldProfile(t *testing.T) {
	iccid, err := sgp22.NewICCID("8985200012345678901")
	if err != nil {
		t.Fatal(err)
	}
	old := &mmodem.Modem{EquipmentIdentifier: "modem"}
	replacement := &mmodem.Modem{EquipmentIdentifier: "modem", SIM: &mmodem.SIM{Identifier: "another-profile"}}
	client := &fakeLifecycleClient{notifications: []*sgp22.NotificationMetadata{{SequenceNumber: 2}}}
	lifecycle := &lifecycle{
		ensureSIMVisible: func(context.Context, *mmodem.Modem, mmodem.SIMTarget) (*mmodem.Modem, error) {
			t.Fatal("notification retry must not wait for the previously active profile")
			return nil, nil
		},
		newClient: func(_ context.Context, modem *mmodem.Modem, _ *settings.Settings, _ string) (lifecycleClient, error) {
			if modem == old {
				return nil, lpa.ErrModemRetired
			}
			return client, nil
		},
	}
	session := &enableSession{l: lifecycle, modem: old, iccid: iccid, lastSeq: 1}
	session.notify(t.Context(), old, testModemFinder{replacement})
	if client.sentNotifications != 1 || client.removedNotifications != 1 {
		t.Fatalf("sent=%d, removed=%d", client.sentNotifications, client.removedNotifications)
	}
}

func managedReader(slot uint8) mmodem.CardReader {
	return mmodem.CardReader{Slot: slot, Managed: true}
}

func TestManagedEnableWaitsForSameReaderWithoutRefresh(t *testing.T) {
	iccid, err := sgp22.NewICCID("8985200012345678901")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		reader mmodem.CardReader
		err    error
	}{
		{mmodem.CardReader{Slot: 2}, nil},
		{managedReader(1), nil},
		{managedReader(2), nil},
		{managedReader(2), errors.Join(elpa.ErrStateUncertain, io.ErrUnexpectedEOF)},
		{managedReader(2), elpa.ErrStateUncertain},
	} {
		initial := &fakeLifecycleClient{reader: managedReader(2), eid: []byte{1}, profiles: disabledProfiles(iccid), enableErr: tc.err}
		verify := &fakeLifecycleClient{reader: tc.reader, eid: initial.eid, profiles: []*sgp22.ProfileInfo{{ICCID: iccid, ProfileState: sgp22.ProfileEnabled}}}
		m := &mmodem.Modem{PrimarySIMSlot: 2}
		l := &lifecycle{
			newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
				if !initial.released {
					return initial, nil
				}
				return verify, nil
			},
			ensureSIMVisible: func(_ context.Context, _ *mmodem.Modem, want mmodem.SIMTarget) (*mmodem.Modem, error) {
				if !initial.released || initial.invalidated || !want.RequireActiveSlot || want.Slot != 2 || want.ICCID != iccid.String() || want.RequireEUICC || want.AllowLocked {
					t.Fatalf("unexpected managed enable readiness: %+v", want)
				}
				return m, nil
			},
		}
		session, err := l.PrepareEnable(t.Context(), m, "default", iccid)
		if err != nil {
			t.Fatal(err)
		}
		_, err = session.Enable(t.Context())
		if (err == nil) != (tc.reader == initial.reader) || !verify.released || !slices.Equal(initial.enableRefreshes, []bool{false}) {
			t.Fatalf("reader %+v: err=%v, refreshes=%v, released=%v", tc.reader, err, initial.enableRefreshes, verify.released)
		}
	}
}

func TestManagedDeletionConfirmsAbsenceBeforeDelivery(t *testing.T) {
	id := mustTestICCID(t, "8985200012345678901")
	other := mustTestICCID(t, "8985200099999999999")
	rejected := errors.New("delete rejected")
	for _, tc := range []struct {
		name     string
		reader   mmodem.CardReader
		eid      byte
		present  bool
		writeErr error
		success  bool
	}{
		{name: "confirmed", reader: managedReader(2), eid: 1, success: true},
		{name: "different reader", reader: managedReader(2), eid: 2},
		{name: "physical fallback", reader: mmodem.CardReader{Slot: 2}, eid: 1},
		{name: "still present", reader: managedReader(2), eid: 1, present: true},
		{name: "write rejection", writeErr: rejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := &deletionProbe{fakeLifecycleClient: fakeLifecycleClient{
				reader: managedReader(2), eid: []byte{1}, profiles: disabledProfiles(id), deleteErr: tc.writeErr,
				notifications: []*sgp22.NotificationMetadata{{SequenceNumber: 5}},
			}}
			confirmation := &fakeLifecycleClient{
				reader: tc.reader, eid: []byte{tc.eid},
				notifications: []*sgp22.NotificationMetadata{
					{SequenceNumber: 5, ICCID: id, ProfileManagementOperation: sgp22.NotificationEventDelete},
					{SequenceNumber: 6, ICCID: other, ProfileManagementOperation: sgp22.NotificationEventDelete},
					{SequenceNumber: 7, ICCID: id, ProfileManagementOperation: sgp22.NotificationEventEnable},
					{SequenceNumber: 8, ICCID: id, ProfileManagementOperation: sgp22.NotificationEventDelete},
				},
			}
			if tc.present {
				confirmation.profiles = disabledProfiles(id)
			}
			modem := &mmodem.Modem{PrimarySIMSlot: 2, SIM: &mmodem.SIM{Identifier: other.String()}}
			l := &lifecycle{
				newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
					if !original.released {
						return original, nil
					}
					return confirmation, nil
				},
				ensureSIMVisible: func(_ context.Context, _ *mmodem.Modem, target mmodem.SIMTarget) (*mmodem.Modem, error) {
					if !original.released || target.ICCID != other.String() || target.Slot != 2 || !target.RequireActiveSlot {
						t.Fatalf("unexpected readback target: %+v", target)
					}
					return modem, nil
				},
			}
			session, err := l.PrepareDelete(t.Context(), modem, "default", id)
			if err != nil {
				t.Fatal(err)
			}
			err = session.Delete(t.Context())
			session.Close()
			if (err == nil) != tc.success || !original.released || original.deletions != 1 || confirmation.released != (tc.writeErr == nil) {
				t.Fatalf("err=%v writes=%d release=%t/%t", err, original.deletions, original.released, confirmation.released)
			}
			want := 0
			if tc.success {
				want = 1
			}
			if confirmation.sentNotifications != want || confirmation.removedNotifications != 0 {
				t.Fatalf("sent=%d removed=%d", confirmation.sentNotifications, confirmation.removedNotifications)
			}
		})
	}
}

func TestManagedEnableOnlyDeliversNotificationsObservedDuringSwitch(t *testing.T) {
	previous := mustTestICCID(t, "8985200099999999999")
	next := mustTestICCID(t, "8985200012345678901")
	m := &mmodem.Modem{PrimarySIMSlot: 2}
	client := &fakeLifecycleClient{
		reader: managedReader(2), eid: []byte{1},
		profiles: []*sgp22.ProfileInfo{{ICCID: next, ProfileState: sgp22.ProfileEnabled}},
		notifications: []*sgp22.NotificationMetadata{
			{SequenceNumber: 1, ICCID: next, ProfileManagementOperation: sgp22.NotificationEventEnable},
			{SequenceNumber: 2, ICCID: previous, ProfileManagementOperation: sgp22.NotificationEventDisable},
			{SequenceNumber: 3, ICCID: next, ProfileManagementOperation: sgp22.NotificationEventEnable},
			{SequenceNumber: 4, ICCID: next, ProfileManagementOperation: sgp22.NotificationEventDelete},
			{SequenceNumber: 5, ICCID: previous, ProfileManagementOperation: sgp22.NotificationEventEnable},
		},
	}
	l := &lifecycle{newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
		return client, nil
	}}
	s := &enableSession{l: l, reader: managedReader(2), eid: client.eid, previousICCID: previous.String(), iccid: next, lastSeq: 1}
	if err := s.confirmEnabled(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	// Another switch and a delete finish before the notification worker.
	client.notifications = append(client.notifications,
		&sgp22.NotificationMetadata{SequenceNumber: 6, ICCID: next, ProfileManagementOperation: sgp22.NotificationEventEnable},
		&sgp22.NotificationMetadata{SequenceNumber: 7, ICCID: previous, ProfileManagementOperation: sgp22.NotificationEventDelete},
	)
	if err := s.sendPendingNotifications(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	var remaining []sgp22.SequenceNumber
	for _, n := range client.notifications {
		remaining = append(remaining, n.SequenceNumber)
	}
	if client.sentNotifications != 2 || !slices.Equal(remaining, []sgp22.SequenceNumber{1, 4, 5, 6, 7}) {
		t.Fatalf("sent=%d remaining=%v", client.sentNotifications, remaining)
	}
}

func TestProfileReadbackRejectsChangedPhysicalSlot(t *testing.T) {
	m := &mmodem.Modem{PrimarySIMSlot: 2}
	client := &fakeLifecycleClient{reader: mmodem.CardReader{Slot: 2}, eid: []byte{1}}
	l := &lifecycle{newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
		return client, nil
	}}
	s := &enableSession{l: l, reader: mmodem.CardReader{Slot: 1}, eid: client.eid}
	if err := s.sendPendingNotifications(t.Context(), m); err == nil || !client.released {
		t.Fatalf("notification delivery accepted another slot or leaked its lease: %v", err)
	}
}

func TestManagedRejectedEnableLeavesActivationIntact(t *testing.T) {
	m := &mmodem.Modem{PrimarySIMSlot: 2}
	before := m.SIMIdentity()
	client := &fakeLifecycleClient{reader: managedReader(2), enableErr: sgp22.ErrCatBusy}
	s := &enableSession{modem: m, reader: managedReader(2), client: client, iccid: mustTestICCID(t, "8985200012345678901")}
	if _, err := s.Enable(t.Context()); !errors.Is(err, sgp22.ErrCatBusy) {
		t.Fatalf("enable: %v", err)
	}
	if !client.released || m.SIMIdentity() != before {
		t.Fatal("a rejected write leaked the lease or invalidated the current SIM")
	}
}

func TestManagedDeleteWithoutActiveICCIDDropsRetiredModem(t *testing.T) {
	initial := &fakeLifecycleClient{reader: managedReader(1), eid: []byte{1}}
	l := &lifecycle{newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
		return nil, lpa.ErrModemRetired
	}}
	s := &deleteSession{l: l, modem: &mmodem.Modem{}, client: initial, iccid: mustTestICCID(t, "8985200012345678901")}
	if err := s.Delete(t.Context()); !errors.Is(err, lpa.ErrModemRetired) || !initial.released {
		t.Fatalf("delete on retired modem: %v, released=%v", err, initial.released)
	}
}

func TestManagedDeletionFollowsReplacementWithoutActiveICCID(t *testing.T) {
	original := &mmodem.Modem{EquipmentIdentifier: t.Name(), PrimarySIMSlot: 1}
	replacement := &mmodem.Modem{EquipmentIdentifier: t.Name(), PrimarySIMSlot: 1}
	initial := &deletionProbe{fakeLifecycleClient: fakeLifecycleClient{reader: managedReader(1), eid: []byte{1}}}
	fresh := &deletionProbe{fakeLifecycleClient: fakeLifecycleClient{reader: managedReader(1), eid: []byte{1}}}
	l := &lifecycle{
		modems: func(context.Context) (map[string]*mmodem.Modem, error) {
			return map[string]*mmodem.Modem{"new": replacement}, nil
		},
		newClient: func(_ context.Context, m *mmodem.Modem, _ *settings.Settings, _ string) (lifecycleClient, error) {
			if m != replacement {
				return nil, lpa.ErrModemRetired
			}
			return fresh, nil
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := &deleteSession{l: l, modem: original, client: initial, iccid: mustTestICCID(t, "8985200012345678901")}
	defer s.Close()
	if err := s.Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if !initial.released || initial.deletions != 1 || s.modem != replacement || fresh.deletions != 0 {
		t.Fatal("deletion was repeated or confirmed on the wrong modem")
	}
	if err := s.followReader(ctx, 2); !errors.Is(err, mmodem.ErrSIMActivationChanged) {
		t.Fatalf("accepted a different slot: %v", err)
	}
}

func TestManagedSourceDeletionAcrossActivations(t *testing.T) {
	id := mustTestICCID(t, "8985200012345678901")
	const eid = "89000000000000000000000000000001"
	for _, tc := range []struct {
		name                                    string
		disableErr                              error
		stillEnabled, changedReader, changedEID bool
	}{
		{name: "confirmed"},
		{name: "disable outcome unknown", disableErr: elpa.ErrStateUncertain},
		{name: "still enabled", stillEnabled: true},
		{name: "reader changed", changedReader: true},
		{name: "eUICC changed", changedEID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := lpa.WithTransferTarget(lpa.WithDeletionApproval(t.Context(), id.String()), lpa.CardIdentity{Reader: managedReader(1), EID: eid})
			device := &mmodem.Modem{PrimarySIMSlot: 1, SIM: &mmodem.SIM{Identifier: id.String()}}
			before := device.SIMIdentity()
			registry := &simChangeTestRegistry{current: device}
			initial := &deletionProbe{fakeLifecycleClient: fakeLifecycleClient{
				reader: managedReader(1), eid: []byte{1}, disableErr: tc.disableErr,
				profiles: []*sgp22.ProfileInfo{{ICCID: id, ProfileState: sgp22.ProfileEnabled}},
			}}
			disabled := &deletionProbe{fakeLifecycleClient: fakeLifecycleClient{
				reader: managedReader(1), eid: []byte{1}, profiles: disabledProfiles(id),
			}}
			if tc.stillEnabled {
				disabled.profiles = initial.profiles
			}
			if tc.changedReader {
				disabled.reader.Managed = false
			}
			if tc.changedEID {
				disabled.eid = []byte{2}
			}
			removed := &deletionProbe{fakeLifecycleClient: fakeLifecycleClient{
				reader: managedReader(1), eid: []byte{1},
				notifications: []*sgp22.NotificationMetadata{
					{SequenceNumber: 1, ICCID: id, ProfileManagementOperation: sgp22.NotificationEventDisable},
					{SequenceNumber: 2, ICCID: id, ProfileManagementOperation: sgp22.NotificationEventDelete},
				},
			}}
			l := &lifecycle{newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
				if !registry.changing {
					t.Fatal("transfer source deletion lost SIM change coordination")
				}
				if !initial.released {
					return initial, nil
				}
				if !disabled.released {
					device.SIM = nil
					return disabled, nil
				}
				return removed, nil
			}}
			service := &Service{lifecycle: l, registry: registry}
			err := service.DeleteProfile(ctx, device, "default", id)
			if registry.changing || device.SIMIdentity() == before {
				t.Fatal("disable left coordination held or original activation valid")
			}
			if !initial.released || initial.disables != 1 || initial.deletions != 0 || removed.deletions != 0 {
				t.Fatal("source must be disabled once and deleted only on a fresh verified lease")
			}
			if tc.disableErr != nil || tc.stillEnabled || tc.changedReader || tc.changedEID {
				if err == nil || disabled.deletions != 0 || removed.sentNotifications != 0 {
					t.Fatalf("unsafe delete after disable, err %v", err)
				}
				return
			}
			if err != nil || !disabled.released || !removed.released || disabled.deletions != 1 || removed.sentNotifications != 2 {
				t.Fatalf("delete: %v, writes=%d, notifications=%d", err, disabled.deletions, removed.sentNotifications)
			}
		})
	}
}

func TestManagedActiveDeletionRequiresApprovalAndPolicy(t *testing.T) {
	id := mustTestICCID(t, "8985200012345678901")
	target := lpa.WithTransferTarget(t.Context(), lpa.CardIdentity{Reader: managedReader(1), EID: "89000000000000000000000000000001"})
	for _, tc := range []struct {
		ctx   context.Context
		rules sgp22.ProfilePolicyRules
		want  error
	}{
		{lpa.WithDeletionApproval(t.Context(), id.String()), sgp22.ProfilePolicyRules{}, ErrActiveProfileCannotDelete},
		{lpa.WithDeletionApproval(target, "other"), sgp22.ProfilePolicyRules{}, ErrActiveProfileCannotDelete},
		{lpa.WithDeletionApproval(target, id.String()), sgp22.ProfilePolicyRules{DeletionNotAllowed: true}, sgp22.ErrPolicyNotAllowed},
		{lpa.WithDeletionApproval(target, id.String()), sgp22.ProfilePolicyRules{DisablingNotAllowed: true}, sgp22.ErrPolicyNotAllowed},
	} {
		client := &fakeLifecycleClient{reader: managedReader(1), profiles: []*sgp22.ProfileInfo{{ICCID: id, ProfileState: sgp22.ProfileEnabled, ProfilePolicyRules: tc.rules}}}
		l := &lifecycle{newClient: func(context.Context, *mmodem.Modem, *settings.Settings, string) (lifecycleClient, error) {
			return client, nil
		}}
		if _, err := l.PrepareDelete(tc.ctx, &mmodem.Modem{}, "default", id); !errors.Is(err, tc.want) || !client.released || client.disables != 0 {
			t.Fatalf("got %v, want %v", err, tc.want)
		}
	}
}
