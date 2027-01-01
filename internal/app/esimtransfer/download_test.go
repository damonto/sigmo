package esimtransfer

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	elpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/ts43-go"

	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
	"github.com/damonto/sigmo/internal/pkg/lpa/lpatest"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

type transferDownloadClient struct {
	outcome         *elpa.ProfileResult
	notificationErr error
	closed          bool
	capacityErr     error
}

func (client *transferDownloadClient) DownloadProfile(ctx context.Context, _ *elpa.ActivationCode, opts *elpa.DownloadOptions) (*elpa.ProfileResult, error) {
	info := &sgp22.ProfileInfo{ProfileName: "Travel", ServiceProviderName: "Example"}
	if err := opts.Confirm(ctx, info, false); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return client.outcome, client.notificationErr
}

func (client *transferDownloadClient) CheckProfileCapacity(context.Context) error {
	return client.capacityErr
}

func targetOpener(client targetProfileClient) func(context.Context) (targetProfileClient, error) {
	return func(context.Context) (targetProfileClient, error) { return client, nil }
}

func (*transferDownloadClient) CheckProvisioning(ctx context.Context) error { return ctx.Err() }
func (*transferDownloadClient) Reader() mmodem.CardReader                   { return mmodem.CardReader{Slot: 1} }
func (*transferDownloadClient) EID() ([]byte, error)                        { return make([]byte, 16), nil }

func (*transferDownloadClient) Discovery(context.Context, string) ([]sgp22.EventEntry, error) {
	return nil, errors.New("unexpected SM-DS discovery")
}

func (client *transferDownloadClient) Close() error {
	client.closed = true
	return nil
}

func TestDownloadRecordSurvivesTransferFailure(t *testing.T) {
	enableErr := errors.New("target refused to enable the profile")
	deliveryErr := errors.New("carrier unavailable")
	pending := &elpa.OperationError{Notification: deliveryErr}
	for _, test := range []struct {
		name            string
		notificationErr error
		wantEnable      bool
		wantErr         error
	}{
		{name: "enable failed", wantEnable: true, wantErr: enableErr},
		{name: "notification pending", notificationErr: pending, wantErr: deliveryErr},
	} {
		t.Run(test.name, func(t *testing.T) {
			records, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "transfer.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := records.Close(); err != nil {
					t.Error(err)
				}
			})
			config := ts43.DownloadConfig{
				SMDPFQDN: "smdp.example", MatchingID: "00072",
				ProfileICCID: "8985200012345678901", IMEI: "123456789012345",
			}
			client := &transferDownloadClient{outcome: lpatest.InstallationResult(nil, true), notificationErr: test.notificationErr}
			enableCalled := false
			runner := &transferRunner{
				records: records,
				enableProfile: func(ctx context.Context, _ *mmodem.Modem, _ string, iccid sgp22.ICCID) error {
					enableCalled = true
					if !client.closed || iccid.String() != config.ProfileICCID {
						t.Error("target lease or ICCID was incorrect at enable")
					}
					record, err := records.ESIMDownloadRecord(ctx, iccid.String())
					if err != nil || record == nil {
						t.Errorf("download record unavailable before enable: %v", err)
					}
					return enableErr
				},
			}
			conn, done := transferSessionPeer(t, func(ctx context.Context, session *wsSession) error {
				active := &transferState{
					target:     &mmodem.Modem{},
					openTarget: targetOpener(client),
					targetCard: ilpa.CardIdentity{Reader: client.Reader(), EID: strings.Repeat("0", 32)},
				}
				_, err := runner.downloadAndCompleteActivation(ctx, session, active, &ts43.Result{}, config)
				return err
			})
			for _, want := range []wsMessageType{wsTypeProgress, wsTypePreview, wsTypeUserInput} {
				var message wsServerMessage
				if err := conn.ReadJSON(&message); err != nil {
					t.Fatal(err)
				}
				if message.Type != want {
					t.Fatalf("message type = %q, want %q", message.Type, want)
				}
			}
			accept := true
			if err := conn.WriteJSON(wsClientMessage{Type: wsTypeUserInput, Accept: &accept}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, test.wantErr) {
				t.Fatalf("transfer error = %v, want %v", err, test.wantErr)
			}
			if !client.closed || enableCalled != test.wantEnable {
				t.Fatalf("lease closed = %v, enable called = %v, want enable = %v", client.closed, enableCalled, test.wantEnable)
			}
			record, err := records.ESIMDownloadRecord(t.Context(), config.ProfileICCID)
			if err != nil || record == nil || record.Name != "Travel" || record.SMDP != config.SMDPFQDN || record.MatchingID != config.MatchingID {
				t.Fatalf("installed transfer record missing or incorrect: %v", err)
			}
		})
	}
}
