package esim

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	elpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/pkg/lpa/lpatest"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

type downloadFunc func(context.Context, *elpa.ActivationCode, *elpa.DownloadOptions) (*elpa.ProfileResult, error)

func (download downloadFunc) DownloadProfile(ctx context.Context, code *elpa.ActivationCode, opts *elpa.DownloadOptions) (*elpa.ProfileResult, error) {
	return download(ctx, code, opts)
}

func TestInstallProfileArchivesOnlyConfirmedInstallations(t *testing.T) {
	installed := mustTestICCID(t, "8985200012345678901")
	other := mustTestICCID(t, "8985200012345678902")
	success := lpatest.InstallationResult(installed, true)
	withoutICCID := lpatest.InstallationResult(nil, true)
	notificationErr := errors.New("carrier unavailable")
	pending := &elpa.OperationError{Notification: notificationErr}
	followupErr := errors.New("follow-up management failed")
	combined := &elpa.OperationError{Notification: notificationErr, FollowupRPM: followupErr}
	for _, test := range []struct {
		name             string
		outcome          *elpa.ProfileResult
		preview          sgp22.ICCID
		target           string
		submitCode       bool
		disconnect       bool
		reject           bool
		downloadErr      error
		wantSaved        bool
		wantWarning      bool
		wantErr          error
		wantNotification error
	}{
		{name: "receipt wins and unrequested prefill survives", outcome: success, preview: other, target: other.String(), wantSaved: true},
		{name: "submitted code overrides prefill", outcome: success, submitCode: true, wantSaved: true},
		{name: "confirmed preview fallback", outcome: withoutICCID, preview: installed, target: other.String(), wantSaved: true},
		{name: "truncated receipt ICCID uses preview", outcome: lpatest.InstallationResult(installed[:4], true), preview: installed, wantSaved: true},
		{name: "transfer target fallback", outcome: withoutICCID, target: installed.String(), wantSaved: true},
		{name: "truncated preview uses transfer target", outcome: withoutICCID, preview: other[:4], target: installed.String(), wantSaved: true},
		{name: "notification failed after disconnect", outcome: success, disconnect: true, downloadErr: pending, wantSaved: true, wantNotification: notificationErr},
		{name: "notification pending without an identifiable ICCID", outcome: withoutICCID, downloadErr: pending, wantWarning: true, wantNotification: notificationErr},
		{name: "missing identifiers", outcome: withoutICCID, wantWarning: true},
		{name: "invalid transfer target", outcome: withoutICCID, target: "unknown", wantWarning: true},
		{name: "nondecimal transfer target", outcome: withoutICCID, target: "89852000123456789ae", wantWarning: true},
		{name: "rejected preview", preview: installed, reject: true, downloadErr: elpa.ErrRejected},
		{name: "cancelled before receipt", preview: installed, downloadErr: context.Canceled},
		{name: "uncertain installation", preview: installed, downloadErr: elpa.ErrStateUncertain},
		{name: "unrelated receipt", outcome: lpatest.InstallationResult(installed, false), downloadErr: elpa.ErrStateUncertain},
		{name: "confirmed with two follow-up failures", outcome: success, downloadErr: combined, wantSaved: true, wantErr: followupErr, wantNotification: notificationErr},
		{name: "management receipt pending after installation", outcome: success, downloadErr: &elpa.OperationError{Notification: errors.Join(elpa.ErrFollowupRPM, notificationErr)}, wantSaved: true, wantErr: elpa.ErrFollowupRPM},
		{name: "unidentifiable with follow-up failure", outcome: withoutICCID, downloadErr: combined, wantWarning: true, wantErr: followupErr, wantNotification: notificationErr},
		{name: "notification pending without a receipt", downloadErr: pending},
		{name: "card rejected installation with pending notification", outcome: lpatest.InstallationResult(installed, false), downloadErr: elpa.ErrNotificationPending},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "archive.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			old := storage.ESIMDownloadRecord{
				ICCID: installed.String(), Name: "Previous", DownloadedAt: time.Unix(1, 0).UTC(),
				MatchingID: "previous", ConfirmationCode: "old",
			}
			if err := db.SaveESIMDownloadRecord(t.Context(), old); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := downloadFunc(func(ctx context.Context, _ *elpa.ActivationCode, opts *elpa.DownloadOptions) (*elpa.ProfileResult, error) {
				if err := opts.Confirm(ctx, &sgp22.ProfileInfo{ICCID: test.preview, ProfileName: "Travel"}, false); err != nil {
					return nil, err
				}
				if test.submitCode {
					if _, err := opts.GetConfirmationCode(ctx); err != nil {
						return nil, err
					}
				}
				if test.disconnect {
					cancel()
				}
				return test.outcome, test.downloadErr
			})
			result, err := InstallProfile(ctx, client, db, &elpa.ActivationCode{SMDP: &url.URL{Scheme: "https", Host: "smdp.example"}, MatchingID: "00072"}, DownloadOptions{
				TargetICCID: test.target, ConfirmationCode: "00031",
				Interaction: elpa.DownloadOptions{
					Confirm: func(context.Context, *sgp22.ProfileInfo, bool) error {
						if test.reject {
							return elpa.ErrRejected
						}
						return nil
					},
					GetConfirmationCode: func(context.Context) (string, error) { return "00042", nil },
				},
			})
			wantErr := test.wantErr
			if !test.wantSaved && !test.wantWarning {
				wantErr = test.downloadErr
			}
			if !errors.Is(err, wantErr) || !errors.Is(result.NotificationError, test.wantNotification) || result.RecordNotSaved != test.wantWarning ||
				errors.Is(result.NotificationError, elpa.ErrNotificationPending) != (test.wantNotification != nil) {
				t.Fatalf("result = %+v, error = %v", result, err)
			}
			record, err := db.ESIMDownloadRecord(t.Context(), old.ICCID)
			if err != nil || record == nil {
				t.Fatalf("record missing: %v", err)
			}
			for _, iccid := range []string{test.target, test.preview.String()} {
				if iccid == old.ICCID {
					continue
				}
				if unused, err := db.ESIMDownloadRecord(t.Context(), iccid); err != nil || unused != nil {
					t.Fatalf("unexpected record for unused ICCID %q: %v", iccid, err)
				}
			}
			if !test.wantSaved {
				if *record != old {
					t.Error("unsuccessful or unidentifiable install replaced the previous record")
				}
				return
			}
			wantCode := "00031"
			if test.submitCode {
				wantCode = "00042"
			}
			if result.ICCID.String() != old.ICCID || record.Name != "Travel" || record.SMDP != "smdp.example" ||
				record.MatchingID != "00072" || record.ConfirmationCode != wantCode || !record.DownloadedAt.After(old.DownloadedAt) {
				t.Error("record did not preserve the current installation")
			}
		})
	}
}

func TestInstalledProfileStillSucceedsWhenArchiveUnavailable(t *testing.T) {
	iccid := mustTestICCID(t, "8985200012345678901")
	db, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "unavailable.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, notificationErr := range []error{nil, errors.New("undelivered")} {
		client := downloadFunc(func(context.Context, *elpa.ActivationCode, *elpa.DownloadOptions) (*elpa.ProfileResult, error) {
			result := lpatest.InstallationResult(iccid, true)
			if notificationErr != nil {
				return result, &elpa.OperationError{Notification: notificationErr}
			}
			return result, nil
		})
		result, err := InstallProfile(t.Context(), client, db, nil, DownloadOptions{})
		if err != nil || !result.RecordNotSaved || !errors.Is(result.NotificationError, notificationErr) || result.ICCID.String() != iccid.String() {
			t.Fatalf("installed result = %+v, error = %v, want notification error %v", result, err, notificationErr)
		}
	}
}
