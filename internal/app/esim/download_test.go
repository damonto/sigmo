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

type downloadFunc func(context.Context, *elpa.ActivationCode, *elpa.DownloadOptions) (*sgp22.LoadBoundProfilePackageResponse, error)

func (download downloadFunc) DownloadProfile(ctx context.Context, code *elpa.ActivationCode, opts *elpa.DownloadOptions) (*sgp22.LoadBoundProfilePackageResponse, error) {
	return download(ctx, code, opts)
}

func TestInstallProfileArchivesOnlyConfirmedInstallations(t *testing.T) {
	installed := mustTestICCID(t, "8985200012345678901")
	other := mustTestICCID(t, "8985200012345678902")
	success := lpatest.InstallationReceipt(t, installed, true)
	withoutICCID := lpatest.InstallationReceipt(t, nil, true)
	pending := errors.Join(elpa.ErrNotificationPending, errors.New("carrier unavailable"))
	for _, test := range []struct {
		name        string
		receipt     *sgp22.LoadBoundProfilePackageResponse
		preview     sgp22.ICCID
		target      string
		submitCode  bool
		disconnect  bool
		reject      bool
		downloadErr error
		wantSaved   bool
		wantWarning bool
	}{
		{name: "receipt wins and unrequested prefill survives", receipt: success, preview: other, target: other.String(), wantSaved: true},
		{name: "submitted code overrides prefill", receipt: success, submitCode: true, wantSaved: true},
		{name: "confirmed preview fallback", receipt: withoutICCID, preview: installed, target: other.String(), wantSaved: true},
		{name: "truncated receipt ICCID uses preview", receipt: lpatest.InstallationReceipt(t, installed[:4], true), preview: installed, wantSaved: true},
		{name: "transfer target fallback", receipt: withoutICCID, target: installed.String(), wantSaved: true},
		{name: "truncated preview uses transfer target", receipt: withoutICCID, preview: other[:4], target: installed.String(), wantSaved: true},
		{name: "notification failed after disconnect", receipt: success, disconnect: true, downloadErr: pending, wantSaved: true},
		{name: "notification pending without an identifiable ICCID", receipt: withoutICCID, downloadErr: pending, wantWarning: true},
		{name: "missing identifiers", receipt: withoutICCID, wantWarning: true},
		{name: "invalid transfer target", receipt: withoutICCID, target: "unknown", wantWarning: true},
		{name: "nondecimal transfer target", receipt: withoutICCID, target: "89852000123456789ae", wantWarning: true},
		{name: "rejected preview", preview: installed, reject: true, downloadErr: elpa.ErrRejected},
		{name: "cancelled before receipt", preview: installed, downloadErr: context.Canceled},
		{name: "uncertain installation", preview: installed, downloadErr: elpa.ErrStateUncertain},
		{name: "unrelated receipt", receipt: success, downloadErr: errors.New("receipt does not match transaction")},
		{name: "notification pending without a receipt", downloadErr: pending},
		{name: "card rejected installation with pending notification", receipt: lpatest.InstallationReceipt(t, installed, false), downloadErr: elpa.ErrNotificationPending},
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
			client := downloadFunc(func(ctx context.Context, _ *elpa.ActivationCode, opts *elpa.DownloadOptions) (*sgp22.LoadBoundProfilePackageResponse, error) {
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
				return test.receipt, test.downloadErr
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
			wantErr := test.downloadErr
			var wantNotificationErr error
			if test.wantSaved || test.wantWarning {
				wantNotificationErr, wantErr = test.downloadErr, nil
			}
			if !errors.Is(err, wantErr) || !errors.Is(result.NotificationError, wantNotificationErr) || result.RecordNotSaved != test.wantWarning {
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
	for _, notificationErr := range []error{nil, elpa.ErrNotificationPending} {
		client := downloadFunc(func(context.Context, *elpa.ActivationCode, *elpa.DownloadOptions) (*sgp22.LoadBoundProfilePackageResponse, error) {
			return lpatest.InstallationReceipt(t, iccid, true), notificationErr
		})
		result, err := InstallProfile(t.Context(), client, db, nil, DownloadOptions{})
		if err != nil || !result.RecordNotSaved || !errors.Is(result.NotificationError, notificationErr) || result.ICCID.String() != iccid.String() {
			t.Fatalf("installed result = %+v, error = %v, want notification error %v", result, err, notificationErr)
		}
	}
}
