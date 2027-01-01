package lpa

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/damonto/euicc-go/bertlv"
	"github.com/damonto/euicc-go/driver"
	euicclpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

func TestOpenAPDUChannelRejectsATPrimaryPort(t *testing.T) {
	modem := &mmodem.Modem{
		PrimaryPort: "/dev/ttyUSB0",
		Ports: []mmodem.ModemPort{
			{PortType: wwanmodem.PortAT, Device: "/dev/ttyUSB0"},
		},
	}

	_, err := modem.OpenAPDUChannel(t.Context(), 1)
	if !errors.Is(err, wwanmodem.ErrNotSupported) {
		t.Fatalf("OpenAPDUChannel() error = %v, want %v", err, wwanmodem.ErrNotSupported)
	}
}

func TestLockedChannelDisconnectOnce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		channel *fakeSmartCardChannel
		wantErr error
	}{
		{
			name:    "disconnect succeeds once",
			channel: &fakeSmartCardChannel{},
		},
		{
			name:    "disconnect error is returned once",
			channel: &fakeSmartCardChannel{disconnectErr: errFakeDisconnect},
			wantErr: errFakeDisconnect,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := "test:" + tt.name
			operationLocks.Lock(key)
			channel := &lockedChannel{SmartCardChannel: tt.channel, reservation: channelReservation{key: key}}

			err := channel.Disconnect()
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Disconnect() error = %v, want %v", err, tt.wantErr)
			}
			if err := channel.Disconnect(); err != nil {
				t.Fatalf("second Disconnect() error = %v", err)
			}
			if tt.channel.disconnects != 1 {
				t.Fatalf("disconnects = %d, want 1", tt.channel.disconnects)
			}
			assertLockReleased(t, key)
		})
	}
}

func TestClientCloseReleasesSIMSlotOnce(t *testing.T) {
	m := new(mmodem.Modem)
	releaseSIMSlot, err := m.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatalf("ReserveSIMSlot() error = %v", err)
	}
	client := &Client{release: releaseSIMSlot}
	if err := client.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}

	release, err := m.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatalf("ReserveSIMSlot() after Close error = %v", err)
	}
	release()
}

func TestClientDiscardSkipsInvalidatedLogicalChannel(t *testing.T) {
	channel := &fakeSmartCardChannel{logicalChannel: 3}
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{AID: supportedAIDs[0]}, func(context.Context) (driver.SmartCardChannel, error) {
		return channel, nil
	})
	if err != nil {
		t.Fatalf("NewWithChannelFactory() error = %v", err)
	}
	if err := client.discard(); err != nil {
		t.Fatalf("discard() error = %v", err)
	}
	if channel.closeLogicalChannels != 0 {
		t.Fatalf("logical channel close calls = %d, want 0", channel.closeLogicalChannels)
	}
	if channel.disconnects != 1 {
		t.Fatalf("disconnect calls = %d, want 1", channel.disconnects)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close() after discard error = %v", err)
	}
	if channel.disconnects != 1 {
		t.Fatalf("disconnect calls after Close = %d, want 1", channel.disconnects)
	}
}

func TestContextSmartCardChannelStopsNewOperationsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	underlying := &fakeSmartCardChannel{}
	channel := &contextSmartCardChannel{cleanup: mmodem.SIMCleanupContext(ctx), SmartCardChannel: underlying}

	if err := channel.Connect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect() error = %v, want %v", err, context.Canceled)
	}
	if _, err := channel.OpenLogicalChannel(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("OpenLogicalChannel() error = %v, want %v", err, context.Canceled)
	}
	if _, err := channel.Transmit(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Transmit() error = %v, want %v", err, context.Canceled)
	}
	if err := channel.CloseLogicalChannel(1); err != nil {
		t.Fatalf("CloseLogicalChannel() error = %v", err)
	}
	if err := channel.Disconnect(); err != nil {
		t.Fatalf("Disconnect() error = %v", err)
	}
	if underlying.disconnects != 1 {
		t.Fatalf("disconnects = %d, want cleanup after cancellation", underlying.disconnects)
	}
}

func TestAIDProbeStopsOnChannelTimeout(t *testing.T) {
	attempts := 0
	_, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		attempts++
		return &fakeSmartCardChannel{openLogicalChannelErr: context.DeadlineExceeded}, nil
	})
	if attempts != 1 || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoSupportedAID) {
		t.Fatalf("timed-out channel open: attempts = %d, error = %v", attempts, err)
	}
}

func TestQMIProbeOnlyRetriesAIDRejection(t *testing.T) {
	hardwareErr := errors.New("channel unavailable")
	for _, tt := range []struct {
		name       string
		openErrors []error
		closeErr   error
		wantErr    error
	}{
		{"first transport failure", []error{hardwareErr}, nil, hardwareErr},
		{"rejection then failure", []error{errAIDNotSupported, hardwareErr}, nil, hardwareErr},
		{"cleanup failure", []error{errAIDNotSupported}, errFakeDisconnect, errFakeDisconnect},
		{"fallback succeeds", []error{errAIDNotSupported, nil}, nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attempts := 0
			client, err := NewWithChannelFactory(t.Context(), ChannelConfig{requireAIDRejection: true}, func(context.Context) (driver.SmartCardChannel, error) {
				if attempts == len(tt.openErrors) {
					t.Fatal("unexpected further AID probe")
				}
				openErr := tt.openErrors[attempts]
				attempts++
				return &fakeSmartCardChannel{logicalChannel: 1, openLogicalChannelErr: openErr, disconnectErr: tt.closeErr}, nil
			})
			if !errors.Is(err, tt.wantErr) || errors.Is(err, ErrNoSupportedAID) || attempts != len(tt.openErrors) {
				t.Fatalf("attempts = %d, error = %v", attempts, err)
			}
			if client != nil {
				if err := client.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestNoSupportedAIDCacheability(t *testing.T) {
	tests := []struct {
		name          string
		openErr       error
		disconnectErr error
		cacheable     bool
	}{
		{name: "transport error is retryable", openErr: errors.New("transport unavailable")},
		{name: "cleanup failure is retryable", openErr: errAIDNotSupported, disconnectErr: errFakeDisconnect},
		{name: "protocol rejection is cacheable", openErr: errAIDNotSupported, cacheable: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var channels []*fakeSmartCardChannel
			_, err := NewWithChannelFactory(t.Context(), ChannelConfig{
				Logger: slog.Default(),
			}, func(context.Context) (driver.SmartCardChannel, error) {
				channel := &fakeSmartCardChannel{openLogicalChannelErr: tt.openErr, disconnectErr: tt.disconnectErr}
				channels = append(channels, channel)
				return channel, nil
			})
			if !errors.Is(err, ErrNoSupportedAID) {
				t.Fatalf("NewWithChannelFactory() error = %v, want %v", err, ErrNoSupportedAID)
			}
			if !errors.Is(err, tt.openErr) {
				t.Fatalf("error %v does not wrap probe failure %v", err, tt.openErr)
			}
			if tt.cacheable && err.Error() != ErrNoSupportedAID.Error() {
				t.Fatalf("unsupported card detail = %q", err)
			}
			if got := errors.Is(err, errCacheableNoSupportedAID); got != tt.cacheable {
				t.Fatalf("cacheable error = %v, want %v", got, tt.cacheable)
			}
			if len(channels) != len(supportedAIDs) {
				t.Fatalf("channels created = %d, want %d", len(channels), len(supportedAIDs))
			}
			for i, channel := range channels {
				if channel.disconnects != 1 {
					t.Fatalf("channel %d disconnects = %d, want 1", i, channel.disconnects)
				}
			}
		})
	}
}

func TestNewWithChannelFactoryUsesFreshChannelForAIDFallback(t *testing.T) {
	channels := []*fakeSmartCardChannel{
		{openLogicalChannelErr: errAIDNotSupported},
		{logicalChannel: 2},
	}
	next := 0
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		if next >= len(channels) {
			t.Fatal("channel factory called after successful AID attempt")
		}
		channel := channels[next]
		next++
		return channel, nil
	})
	if err != nil {
		t.Fatalf("NewWithChannelFactory() error = %v", err)
	}
	if channels[0].disconnects != 1 {
		t.Fatalf("failed channel disconnects = %d, want 1", channels[0].disconnects)
	}
	if channels[1].disconnects != 0 {
		t.Fatalf("active channel disconnects = %d, want 0", channels[1].disconnects)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if channels[1].disconnects != 1 {
		t.Fatalf("closed active channel disconnects = %d, want 1", channels[1].disconnects)
	}
}

func TestNewWithChannelFactoryDisconnectsWhenOptionsAreInvalid(t *testing.T) {
	channel := &fakeSmartCardChannel{}
	_, err := NewWithChannelFactory(t.Context(), ChannelConfig{
		AID:      supportedAIDs[0],
		ConfigID: "invalid-mss",
		Settings: &settings.Settings{Modems: map[string]settings.Modem{"invalid-mss": {MSS: 256}}},
	}, func(context.Context) (driver.SmartCardChannel, error) {
		return channel, nil
	})
	if err == nil {
		t.Fatal("NewWithChannelFactory() error = nil, want invalid MSS error")
	}
	if channel.disconnects != 1 {
		t.Fatalf("disconnects = %d, want 1", channel.disconnects)
	}
}

func TestNewWithChannelFactoryReleasesLockAfterFactoryFailure(t *testing.T) {
	key := "test:channel-factory-failure"
	factoryErr := errors.New("channel unavailable")
	first := &fakeSmartCardChannel{openLogicalChannelErr: errAIDNotSupported}
	calls := 0
	_, err := NewWithChannelFactory(t.Context(), ChannelConfig{LockKey: key}, func(context.Context) (driver.SmartCardChannel, error) {
		calls++
		if calls == 1 {
			return first, nil
		}
		return nil, factoryErr
	})
	if !errors.Is(err, factoryErr) {
		t.Fatalf("NewWithChannelFactory() error = %v, want %v", err, factoryErr)
	}
	if first.disconnects != 1 {
		t.Fatalf("first channel disconnects = %d, want 1", first.disconnects)
	}
	assertLockReleased(t, key)
}

func TestLeaseBindsNotificationRequestContext(t *testing.T) {
	device := &mmodem.Modem{PrimarySIMSlot: 1}
	pool := newInventoryPool()
	pool.addInventoryCard(device, 1, SEIDDefault, &inventoryCard{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	leased, err := pool.Acquire(ctx, device, SEIDDefault)
	if err != nil {
		t.Fatal(err)
	}
	defer leased.Close()
	leased.client.HTTP.Client.Transport = notificationTransport(func(req *http.Request) (*http.Response, error) {
		cancel()
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("HTTP request outlived its lease")
	})
	err = leased.HandleNotification(&sgp22.PendingNotification{
		Notification:        &sgp22.NotificationMetadata{Address: "example.invalid"},
		PendingNotification: bertlv.NewValue(bertlv.ContextSpecific.Primitive(0), []byte{1}),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("HandleNotification() error = %v, want cancellation", err)
	}
}

type notificationTransport func(*http.Request) (*http.Response, error)

func (transport notificationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestStandaloneDownloadHonorsClientLifetime(t *testing.T) {
	ctx, retire := context.WithCancelCause(t.Context())
	defer retire(nil)
	card := new(recordingAPDUChannel)
	client, err := NewWithChannelFactory(ctx, ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	retire(mmodem.ErrModemRetired)
	_, err = client.DownloadProfile(t.Context(), nil, &euicclpa.DownloadOptions{})
	if !errors.Is(err, mmodem.ErrModemRetired) || card.transmitCtx != nil {
		t.Fatalf("download on retired client: error = %v, card accessed = %t", err, card.transmitCtx != nil)
	}
}

func TestNewWithChannelFactoryStopsWaitingForLockAfterCancellation(t *testing.T) {
	key := "test:new-with-channel-factory-cancellation"
	operationLocks.Lock(key)
	t.Cleanup(func() { operationLocks.Unlock(key) })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	called := false
	_, err := NewWithChannelFactory(ctx, ChannelConfig{
		LockKey: key,
		Logger:  slog.Default(),
	}, func(context.Context) (driver.SmartCardChannel, error) {
		called = true
		return &fakeSmartCardChannel{}, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("NewWithChannelFactory() error = %v, want %v", err, context.Canceled)
	}
	if called {
		t.Fatal("channel factory called before lock acquisition")
	}
}

func TestLockedChannelCloseLogicalChannelReleasesOnError(t *testing.T) {
	t.Parallel()

	key := "test:close-logical-channel-error"
	operationLocks.Lock(key)
	channel := &fakeSmartCardChannel{closeLogicalChannelErr: errFakeCloseLogicalChannel}
	locked := &lockedChannel{SmartCardChannel: channel, reservation: channelReservation{key: key}}

	err := locked.CloseLogicalChannel(1)
	if !errors.Is(err, errFakeCloseLogicalChannel) {
		t.Fatalf("CloseLogicalChannel() error = %v, want %v", err, errFakeCloseLogicalChannel)
	}
	if channel.disconnects != 1 {
		t.Fatalf("disconnects = %d, want 1", channel.disconnects)
	}
	if err := locked.Disconnect(); err != nil {
		t.Fatalf("Disconnect() error = %v", err)
	}
	if channel.disconnects != 1 {
		t.Fatalf("disconnects after second release = %d, want 1", channel.disconnects)
	}
	assertLockReleased(t, key)
}

func TestNewWithChannelFactoryLogger(t *testing.T) {
	tests := []struct {
		name    string
		channel *fakeSmartCardChannel
		run     func(t *testing.T, client *Client)
		want    string
		wantErr error
	}{
		{
			name:    "LPA creation logs IMEI",
			channel: &fakeSmartCardChannel{openLogicalChannelErr: errFakeOpenLogicalChannel},
			want:    "msg=\"failed to create LPA client\"",
			wantErr: ErrNoSupportedAID,
		},
		{
			name:    "euicc APDU logs IMEI",
			channel: &fakeSmartCardChannel{logicalChannel: 1},
			run: func(t *testing.T, client *Client) {
				t.Helper()
				if _, err := client.rawClient().APDU.TransmitRaw(t.Context(), []byte{0x01}); err != nil {
					t.Fatalf("TransmitRaw() error = %v", err)
				}
			},
			want: "msg=\"send APDU\"",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			defer slog.SetDefault(previous)

			client, err := NewWithChannelFactory(t.Context(), ChannelConfig{
				LockKey: "test:" + tt.name,
				AID:     supportedAIDs[0],
				Logger:  mmodem.LoggerForIMEI("860588043408833"),
			}, func(context.Context) (driver.SmartCardChannel, error) {
				return tt.channel, nil
			})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("NewWithChannelFactory() error = %v, want %v", err, tt.wantErr)
			}
			if err == nil {
				defer func() {
					if cerr := client.Close(); cerr != nil {
						t.Fatalf("Close() error = %v", cerr)
					}
				}()
				tt.run(t, client)
			}

			got := logs.String()
			for _, want := range []string{tt.want, "imei=860588043408833"} {
				if !strings.Contains(got, want) {
					t.Fatalf("logs = %s, want it to contain %q", got, want)
				}
			}
		})
	}
}

func assertLockReleased(t *testing.T, key string) {
	t.Helper()

	acquired := make(chan struct{})
	go func() {
		operationLocks.Lock(key)
		defer operationLocks.Unlock(key)
		close(acquired)
	}()

	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("lock was not released")
	}
}

var errFakeDisconnect = errors.New("disconnect")
var errFakeCloseLogicalChannel = errors.New("close logical channel")
var errFakeOpenLogicalChannel = errors.New("open logical channel")

type fakeSmartCardChannel struct {
	disconnectErr          error
	closeLogicalChannelErr error
	openLogicalChannelErr  error
	transmitResponse       []byte
	logicalChannel         byte
	closeLogicalChannels   int
	disconnects            int
}

func (f *fakeSmartCardChannel) Connect(ctx context.Context) error {
	return ctx.Err()
}

func (f *fakeSmartCardChannel) Disconnect() error {
	f.disconnects++
	return f.disconnectErr
}

func (f *fakeSmartCardChannel) OpenLogicalChannel(ctx context.Context, _ []byte) (byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if f.openLogicalChannelErr != nil {
		return 0, f.openLogicalChannelErr
	}
	if f.logicalChannel != 0 {
		return f.logicalChannel, nil
	}
	return 1, nil
}

func (f *fakeSmartCardChannel) Transmit(ctx context.Context, _ []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.transmitResponse != nil {
		return f.transmitResponse, nil
	}
	return []byte{0x90, 0x00}, nil
}

func (f *fakeSmartCardChannel) CloseLogicalChannel(byte) error {
	f.closeLogicalChannels++
	return f.closeLogicalChannelErr
}

func TestChannelOpenFailureReleasesReservations(t *testing.T) {
	m := &mmodem.Modem{
		EquipmentIdentifier: t.Name(),
		PrimaryPort:         "/dev/ttyUSB0",
		Ports:               []mmodem.ModemPort{{PortType: wwanmodem.PortAT, Device: "/dev/ttyUSB0"}},
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, _, err := NewChannel(ctx, m); !errors.Is(err, wwanmodem.ErrNotSupported) {
		t.Fatalf("NewChannel() error = %v", err)
	}
	assertLockReleased(t, m.EquipmentIdentifier)
	if _, err := New(ctx, m, nil); !errors.Is(err, wwanmodem.ErrNotSupported) {
		t.Fatalf("New() error = %v", err)
	}
	assertLockReleased(t, m.EquipmentIdentifier)
	release, err := m.ReserveSIMSlot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

type recordingAPDUChannel struct {
	fakeSmartCardChannel
	openCtx, transmitCtx, closeCtx context.Context
}

func (c *recordingAPDUChannel) OpenLogicalChannel(ctx context.Context, aid []byte) (byte, error) {
	c.openCtx = ctx
	return c.fakeSmartCardChannel.OpenLogicalChannel(ctx, aid)
}

func (c *recordingAPDUChannel) Transmit(ctx context.Context, command []byte) ([]byte, error) {
	c.transmitCtx = ctx
	return c.fakeSmartCardChannel.Transmit(ctx, command)
}

func (c *recordingAPDUChannel) CloseLogicalChannelContext(ctx context.Context, channel byte) error {
	c.closeCtx = ctx
	return c.CloseLogicalChannel(channel)
}

func TestClientForwardsOperationContextToAPDUChannel(t *testing.T) {
	card := &recordingAPDUChannel{}
	client, err := NewWithChannelFactory(t.Context(), ChannelConfig{}, func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if card.openCtx != t.Context() {
		t.Error("open did not receive the factory context")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := client.rawClient().APDU.TransmitRaw(ctx, []byte{0x01}); err != nil {
		t.Fatal(err)
	}
	if card.transmitCtx != ctx {
		t.Error("transmit did not receive the lease context")
	}
	cancel()
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if card.closeCtx == nil || card.closeCtx.Err() != nil || card.disconnects != 1 {
		t.Fatalf("cleanup context = %v, disconnects = %d", card.closeCtx, card.disconnects)
	}
}
