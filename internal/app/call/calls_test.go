package call

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	pims "github.com/damonto/sigmo/internal/app/ims"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

func TestDialRejectsInvalidRequestsBeforeRouting(t *testing.T) {
	tests := []struct {
		name    string
		number  string
		route   string
		wantErr error
	}{
		{name: "number required", number: "", route: RouteAuto, wantErr: ErrNumberRequired},
		{name: "invalid route", number: "+12242255559", route: "satellite", wantErr: ErrInvalidRoute},
		{name: "star ussd uses ussd api", number: "*123#", route: RouteAuto, wantErr: ErrUSSDDialString},
		{name: "hash ussd uses ussd api", number: "#123", route: RouteModem, wantErr: ErrUSSDDialString},
		{name: "auto route has no connected backend", number: "+12242255559", route: RouteAuto, wantErr: ErrNoRouteAvailable},
		{name: "wifi calling route disconnected", number: "+12242255559", route: RouteWiFiCalling, wantErr: ErrWiFiCallingNotConnected},
		{name: "volte route disconnected", number: "+12242255559", route: RouteVoLTE, wantErr: ErrVoLTENotConnected},
		{name: "modem route unavailable", number: "+12242255559", route: RouteModem, wantErr: ErrModemCallingUnavailable},
	}

	service := New(nil, fakeIMSVoice{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := service.Dial(t.Context(), nil, tt.number, tt.route)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Dial() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestDialSelectsIMSRoute(t *testing.T) {
	tests := []struct {
		name       string
		route      string
		wifiStatus pims.VoiceStatus
		wantRoute  string
	}{
		{
			name:      "explicit volte",
			route:     RouteVoLTE,
			wantRoute: RouteVoLTE,
		},
		{
			name:       "auto prefers connected wifi calling",
			route:      RouteAuto,
			wifiStatus: pims.VoiceStatus{Connected: true},
			wantRoute:  RouteWiFiCalling,
		},
		{
			name:       "auto falls back to volte",
			route:      RouteAuto,
			wifiStatus: pims.VoiceStatus{},
			wantRoute:  RouteVoLTE,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wifi := fakeIMSVoice{
				status: pims.VoiceStatus{Connected: true},
				voiceCall: pims.VoiceCall{
					ID:        "wifi-call",
					Route:     RouteWiFiCalling,
					ModemID:   "modem-1",
					ProfileID: "profile-1",
					Direction: DirectionOutgoing,
					State:     StateDialing,
					StartedAt: time.Now(),
					UpdatedAt: time.Now(),
				},
			}
			wifi.status = tt.wifiStatus
			volte := fakeIMSVoice{
				status: pims.VoiceStatus{Connected: true},
				voiceCall: pims.VoiceCall{
					ID:        "volte-call",
					Route:     RouteVoLTE,
					ModemID:   "modem-1",
					ProfileID: "profile-1",
					Direction: DirectionOutgoing,
					State:     StateDialing,
					StartedAt: time.Now(),
					UpdatedAt: time.Now(),
				},
			}
			service := New(testStore(t), wifi, VoiceRoute{Route: RouteVoLTE, Voice: volte})

			call, err := service.Dial(t.Context(), nil, "+12242255559", tt.route)
			if err != nil {
				t.Fatalf("Dial() error = %v", err)
			}
			if call.Route != tt.wantRoute {
				t.Fatalf("Dial() route = %q, want %q", call.Route, tt.wantRoute)
			}
		})
	}
}

func TestDialPropagatesRouteStatusErrors(t *testing.T) {
	errStatus := errors.New("read IMS status")
	tests := []struct {
		name  string
		route string
		wifi  fakeIMSVoice
		volte fakeIMSVoice
	}{
		{
			name:  "explicit wifi calling",
			route: RouteWiFiCalling,
			wifi:  fakeIMSVoice{statusErr: errStatus},
		},
		{
			name:  "explicit volte",
			route: RouteVoLTE,
			volte: fakeIMSVoice{statusErr: errStatus},
		},
		{
			name:  "automatic wifi calling check",
			route: RouteAuto,
			wifi:  fakeIMSVoice{statusErr: errStatus},
		},
		{
			name:  "automatic volte check",
			route: RouteAuto,
			volte: fakeIMSVoice{statusErr: errStatus},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := New(nil, tt.wifi, VoiceRoute{Route: RouteVoLTE, Voice: tt.volte})
			_, err := service.Dial(t.Context(), nil, "+12242255559", tt.route)
			if !errors.Is(err, errStatus) {
				t.Fatalf("Dial() error = %v, want %v", err, errStatus)
			}
		})
	}
}

func TestDialTreatsUnavailableRouteStatusAsDisconnected(t *testing.T) {
	tests := []struct {
		name    string
		route   string
		wifi    fakeIMSVoice
		volte   fakeIMSVoice
		wantErr error
	}{
		{
			name:    "wifi calling unavailable",
			route:   RouteWiFiCalling,
			wifi:    fakeIMSVoice{statusErr: pims.ErrUnavailable},
			wantErr: ErrWiFiCallingNotConnected,
		},
		{
			name:    "wifi calling profile missing",
			route:   RouteWiFiCalling,
			wifi:    fakeIMSVoice{statusErr: mmodem.ErrProfileIDMissing},
			wantErr: ErrWiFiCallingNotConnected,
		},
		{
			name:    "volte unavailable",
			route:   RouteVoLTE,
			volte:   fakeIMSVoice{statusErr: pims.ErrUnavailable},
			wantErr: ErrVoLTENotConnected,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := New(nil, tt.wifi, VoiceRoute{Route: RouteVoLTE, Voice: tt.volte})
			_, err := service.Dial(t.Context(), nil, "+12242255559", tt.route)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Dial() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestDialMapsBackendDisconnectedAfterRouteSelected(t *testing.T) {
	service := New(nil, fakeIMSVoice{
		status:  pims.VoiceStatus{Connected: true},
		dialErr: pims.ErrNotConnected,
	})

	_, err := service.Dial(t.Context(), nil, "+12242255559", RouteAuto)
	if !errors.Is(err, ErrWiFiCallingNotConnected) {
		t.Fatalf("Dial() error = %v, want %v", err, ErrWiFiCallingNotConnected)
	}
}

func TestNormalizeDialString(t *testing.T) {
	tests := []struct {
		name    string
		number  string
		want    string
		wantErr error
	}{
		{name: "compacts formatted international dial string", number: " +1 (224) 225-5559 ", want: "+12242255559"},
		{name: "keeps local dial string", number: "2242255559", want: "2242255559"},
		{name: "keeps short code", number: "777", want: "777"},
		{name: "keeps 011 international access dial string", number: "0118613800138000", want: "0118613800138000"},
		{name: "keeps formatted 011 international access dial string", number: "011 86 138 0013 8000", want: "0118613800138000"},
		{name: "keeps double zero international access dial string", number: "0086 138 0013 8000", want: "008613800138000"},
		{name: "keeps carrier service prefix dial string", number: "12583113788889999", want: "12583113788889999"},
		{name: "keeps sms service style dial string", number: "10690760295102", want: "10690760295102"},
		{name: "rejects lone plus", number: "+", wantErr: ErrInvalidNumber},
		{name: "rejects letters", number: "12583A13788889999", wantErr: ErrInvalidNumber},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeDialString(tt.number)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("normalizeDialString() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeDialString() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("normalizeDialString() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunPersistsAndPublishesWiFiCallingVoiceEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "sigmo.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	subscriberCh := make(chan pims.VoiceEventFunc, 1)
	service := New(store, fakeIMSVoice{
		subscribe: func(fn pims.VoiceEventFunc) func() {
			subscriberCh <- fn
			return func() {}
		},
	})
	events, unsubscribe := service.Subscribe(SubscriptionConfig{Buffer: 1})
	defer unsubscribe()

	done := make(chan error, 1)
	go func() {
		done <- service.Run(ctx)
	}()
	var subscriber pims.VoiceEventFunc
	select {
	case subscriber = <-subscriberCh:
	case <-time.After(time.Second):
		t.Fatal("SubscribeVoiceEvents was not called")
	}

	voiceCall := pims.VoiceCall{
		ID:        "call-1",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Direction: DirectionIncoming,
		Number:    "+12242255559",
		State:     StateRinging,
		StartedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
	}
	subscriber(pims.VoiceEvent{Call: voiceCall})

	stored, err := store.Call(ctx, "call-1")
	if err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	if stored.Route != RouteWiFiCalling || stored.State != StateRinging || stored.Number != "+12242255559" || stored.Hold != HoldNone {
		t.Fatalf("stored call = %+v, want Wi-Fi Calling ringing call", stored)
	}

	select {
	case event := <-events:
		if event.Call.ID != "call-1" || event.Call.Route != RouteWiFiCalling {
			t.Fatalf("published event = %+v, want call-1 over Wi-Fi Calling", event)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for call event")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRunPublishesWiFiCallingVoiceEventsWhenPersistenceFails(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := testStore(t)
	subscriberCh := make(chan pims.VoiceEventFunc, 1)
	service := New(store, fakeIMSVoice{
		subscribe: func(fn pims.VoiceEventFunc) func() {
			subscriberCh <- fn
			return func() {}
		},
	})
	events, unsubscribe := service.Subscribe(SubscriptionConfig{Buffer: 1})
	defer unsubscribe()

	done := make(chan error, 1)
	go func() {
		done <- service.Run(ctx)
	}()
	var subscriber pims.VoiceEventFunc
	select {
	case subscriber = <-subscriberCh:
	case <-time.After(time.Second):
		t.Fatal("SubscribeVoiceEvents was not called")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	subscriber(pims.VoiceEvent{Call: pims.VoiceCall{
		ID:        "call-after-store-close",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Direction: DirectionIncoming,
		Number:    "+12242255559",
		State:     StateRinging,
		StartedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
	}})

	select {
	case event := <-events:
		if event.Call.ID != "call-after-store-close" {
			t.Fatalf("published event = %+v, want call-after-store-close", event)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for call event")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestRunPublishesDTMFWithoutSavingCall(t *testing.T) {
	for _, route := range []string{RouteWiFiCalling, RouteVoLTE} {
		t.Run(route, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			store := testStore(t)
			subscriberCh := make(chan pims.VoiceEventFunc, 1)
			voice := fakeIMSVoice{subscribe: func(fn pims.VoiceEventFunc) func() {
				subscriberCh <- fn
				return func() {}
			}}
			service := New(store, nil, VoiceRoute{Route: route, Voice: voice})
			events, unsubscribe := service.Subscribe(SubscriptionConfig{Kind: EventKindDTMF, Buffer: 2})
			defer unsubscribe()
			var wg sync.WaitGroup
			wg.Go(func() {
				if err := service.Run(ctx); err != nil {
					t.Errorf("Run() error = %v", err)
				}
			})
			defer func() {
				cancel()
				wg.Wait()
			}()
			var subscriber pims.VoiceEventFunc
			select {
			case subscriber = <-subscriberCh:
			case <-time.After(time.Second):
				t.Fatal("SubscribeVoiceEvents was not called")
			}
			at := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
			voiceCall := pims.VoiceCall{
				ID: "call-1", ModemID: "modem-1", ProfileID: "profile-1", Route: route,
				Direction: DirectionIncoming, State: StateActive, StartedAt: at, UpdatedAt: at,
			}
			// Seed a terminal record to detect stale DTMF snapshots being saved or suppressed.
			stored := callFromIMS(voiceCall)
			stored.State = StateEnded
			stored.EndedAt = at.Add(time.Minute)
			stored.UpdatedAt = stored.EndedAt
			if err := store.SaveCall(ctx, stored); err != nil {
				t.Fatalf("SaveCall() error = %v", err)
			}
			dtmf := &pims.VoiceDTMF{Digit: "5", At: at.Add(time.Second)}
			snapshot, err := store.Call(ctx, stored.ID)
			if err != nil {
				t.Fatal(err)
			}
			stored = snapshot
			subscriber(pims.VoiceEvent{Call: voiceCall, DTMF: dtmf})
			voiceCall.ID = "unpersisted-call"
			subscriber(pims.VoiceEvent{Call: voiceCall, DTMF: dtmf})
			for _, callID := range []string{"call-1", "unpersisted-call"} {
				select {
				case event := <-events:
					if event.Call.ID != callID || event.Call.Route != route || event.DTMF == nil {
						t.Fatalf("event = %+v, want DTMF for %s over %s", event, callID, route)
					}
					if *event.DTMF != (DTMF{Digit: dtmf.Digit, At: dtmf.At}) {
						t.Fatalf("DTMF = %+v, want %+v", event.DTMF, dtmf)
					}
				case <-time.After(time.Second):
					t.Fatal("no DTMF event")
				}
			}
			if got, err := store.Call(ctx, stored.ID); err != nil || got != stored {
				t.Fatalf("Call() = %+v, %v; want unchanged %+v", got, err, stored)
			}
			if _, err := store.Call(ctx, voiceCall.ID); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("Call() error = %v, want no record for DTMF", err)
			}
		})
	}
}

func TestDialPersistsRouteAndPublishesEvent(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	service := New(store, fakeIMSVoice{
		status: pims.VoiceStatus{Connected: true},
		voiceCall: pims.VoiceCall{
			ID:        "call-2",
			ProfileID: "profile-a",
			ModemID:   "modem-1",
			Direction: DirectionOutgoing,
			Number:    "+12242255559",
			State:     StateDialing,
			StartedAt: time.Date(2026, 5, 27, 11, 0, 0, 0, time.UTC),
			UpdatedAt: time.Date(2026, 5, 27, 11, 0, 0, 0, time.UTC),
		},
	})
	events, unsubscribe := service.Subscribe(SubscriptionConfig{Buffer: 1})
	defer unsubscribe()

	call, err := service.Dial(ctx, nil, " +12242255559 ", RouteAuto)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	if call.ID != "call-2" || call.Route != RouteWiFiCalling || call.Number != "+12242255559" {
		t.Fatalf("Dial() = %+v, want persisted Wi-Fi Calling call", call)
	}

	stored, err := store.Call(ctx, "call-2")
	if err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	if stored.Route != RouteWiFiCalling || stored.Direction != DirectionOutgoing {
		t.Fatalf("stored call = %+v, want outgoing Wi-Fi Calling call", stored)
	}

	select {
	case event := <-events:
		if event.Call.ID != "call-2" {
			t.Fatalf("event call id = %q, want call-2", event.Call.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for dial event")
	}
}

func TestDialPersistsSelectedRouteFailure(t *testing.T) {
	tests := []struct {
		name      string
		voiceCall pims.VoiceCall
		dialErr   error
		wantErr   string
	}{
		{
			name: "wifi calling setup fails after route selection",
			voiceCall: pims.VoiceCall{
				ID:        "failed-call-1",
				ProfileID: "profile-a",
				ModemID:   "modem-1",
				Direction: DirectionOutgoing,
				Number:    "+12242255559",
				State:     StateFailed,
				Reason:    "sip rejected",
				StartedAt: time.Date(2026, 5, 27, 12, 0, 0, 0, time.UTC),
				EndedAt:   time.Date(2026, 5, 27, 12, 0, 1, 0, time.UTC),
				UpdatedAt: time.Date(2026, 5, 27, 12, 0, 1, 0, time.UTC),
			},
			dialErr: errors.New("sip rejected"),
			wantErr: "sip rejected",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			service := New(store, fakeIMSVoice{
				status:    pims.VoiceStatus{Connected: true},
				voiceCall: tt.voiceCall,
				dialErr:   tt.dialErr,
			})
			events, unsubscribe := service.Subscribe(SubscriptionConfig{Buffer: 1})
			defer unsubscribe()

			_, err := service.Dial(ctx, nil, "+12242255559", RouteAuto)
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("Dial() error = %v, want %q", err, tt.wantErr)
			}

			stored, err := store.Call(ctx, tt.voiceCall.ID)
			if err != nil {
				t.Fatalf("Call() error = %v", err)
			}
			if stored.State != StateFailed || stored.Reason != "sip rejected" || stored.Route != RouteWiFiCalling {
				t.Fatalf("stored call = %+v, want failed Wi-Fi Calling call", stored)
			}

			select {
			case event := <-events:
				if event.Call.ID != tt.voiceCall.ID || event.Call.State != StateFailed {
					t.Fatalf("event = %+v, want failed call event", event)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for failed dial event")
			}
		})
	}
}

func TestDialReportsRejectionWhenSavingFailedCallFails(t *testing.T) {
	rejection := errors.New("carrier declined the call")
	// An incomplete record fails storage validation.
	service := New(testStore(t), fakeIMSVoice{
		status:    pims.VoiceStatus{Connected: true},
		voiceCall: pims.VoiceCall{ID: "failed-call"},
		dialErr:   rejection,
	})
	_, err := service.Dial(t.Context(), nil, "+12242255559", RouteAuto)
	if !errors.Is(err, rejection) || err.Error() != rejection.Error() {
		t.Fatalf("Dial() error = %v, want %v", err, rejection)
	}
}

func TestMapWiFiCallingMediaError(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		wantErr error
		want    string
	}{
		{name: "nil", err: nil, wantErr: nil},
		{name: "unsupported codec", err: pims.ErrUnsupportedCodec, wantErr: ErrUnsupportedCodec},
		{name: "media unavailable", err: pims.ErrUnavailable, wantErr: ErrMediaUnavailable},
		{name: "wifi calling disconnected", err: pims.ErrNotConnected, wantErr: ErrWiFiCallingNotConnected},
		{name: "unexpected", err: errors.New("rtp transport"), want: "open Wi-Fi Calling media: rtp transport"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mapIMSMediaError(RouteWiFiCalling, tt.err)
			if tt.want != "" {
				if err == nil || err.Error() != tt.want {
					t.Fatalf("mapIMSMediaError() error = %v, want %q", err, tt.want)
				}
				return
			}
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("mapIMSMediaError() error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("mapIMSMediaError() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestEndUnavailableWiFiCallingMediaClosesStoredCall(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	service := New(store, fakeIMSVoice{})
	events, unsubscribe := service.Subscribe(SubscriptionConfig{Buffer: 1})
	defer unsubscribe()

	startedAt := time.Date(2026, 5, 28, 13, 10, 0, 0, time.UTC)
	call := storage.Call{
		ID:        "call-media-gone",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Route:     RouteWiFiCalling,
		Direction: DirectionIncoming,
		Number:    "+12242255559",
		State:     StateActive,
		StartedAt: startedAt,
		UpdatedAt: startedAt,
	}
	if err := store.SaveCall(ctx, call); err != nil {
		t.Fatalf("SaveCall() error = %v", err)
	}

	service.media.endUnavailable(ctx, call)

	stored, err := store.Call(ctx, call.ID)
	if err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	if stored.State != StateEnded || stored.Reason != ErrMediaUnavailable.Error() {
		t.Fatalf("stored call state = %q/%q, want ended/media unavailable", stored.State, stored.Reason)
	}
	if stored.EndedAt.IsZero() || stored.UpdatedAt.Before(startedAt) {
		t.Fatalf("stored call times = ended %v updated %v, want closed after %v", stored.EndedAt, stored.UpdatedAt, startedAt)
	}

	select {
	case event := <-events:
		if event.Call.ID != call.ID || event.Call.State != StateEnded {
			t.Fatalf("event = %+v, want ended call", event)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ended call event")
	}
}

func TestEndUnavailableWiFiCallingMediaIgnoresTerminalCall(t *testing.T) {
	store := testStore(t)
	service := New(store, fakeIMSVoice{})
	events, unsubscribe := service.Subscribe(SubscriptionConfig{Buffer: 1})
	defer unsubscribe()

	service.media.endUnavailable(t.Context(), storage.Call{
		ID:        "call-ended",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Route:     RouteWiFiCalling,
		Direction: DirectionIncoming,
		Number:    "+12242255559",
		State:     StateEnded,
	})

	select {
	case event := <-events:
		t.Fatalf("event = %+v, want no event for terminal call", event)
	default:
	}
}

func TestHangupEndsWiFiCallingCallLocally(t *testing.T) {
	tests := []struct {
		name   string
		hangup func(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error)
	}{
		{
			name: "backend disconnected",
			hangup: func(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error) {
				return pims.VoiceCall{}, pims.ErrNotConnected
			},
		},
		{
			name: "call already unavailable",
			hangup: func(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error) {
				return pims.VoiceCall{}, pims.ErrUnavailable
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			service := New(store, fakeIMSVoice{hangup: tt.hangup})
			events, unsubscribe := service.Subscribe(SubscriptionConfig{Buffer: 1})
			defer unsubscribe()
			call := storage.Call{
				ID:        "call-hangup",
				ProfileID: "profile-a",
				ModemID:   "modem-1",
				Route:     RouteWiFiCalling,
				Direction: DirectionOutgoing,
				Number:    "+12242255559",
				State:     StateActive,
				StartedAt: time.Date(2026, 5, 28, 14, 0, 0, 0, time.UTC),
				UpdatedAt: time.Date(2026, 5, 28, 14, 0, 0, 0, time.UTC),
			}
			if err := store.SaveCall(ctx, call); err != nil {
				t.Fatalf("SaveCall() error = %v", err)
			}
			modem := &mmodem.Modem{
				EquipmentIdentifier: call.ModemID,
				SIM:                 &mmodem.SIM{Identifier: call.ProfileID},
			}

			ended, err := service.UpdateForClient(ctx, modem, ClientUpdate{
				CallID: call.ID,
				Update: UpdateRequest{State: StateEnded},
			})
			if err != nil {
				t.Fatalf("UpdateForClient() error = %v", err)
			}
			if ended.State != StateEnded || ended.EndedAt.IsZero() || !ended.UpdatedAt.Equal(ended.EndedAt) {
				t.Fatalf("UpdateForClient() = %+v, want locally ended call", ended)
			}

			stored, err := store.Call(ctx, call.ID)
			if err != nil {
				t.Fatalf("Call() error = %v", err)
			}
			if stored.State != StateEnded || stored.EndedAt.IsZero() {
				t.Fatalf("stored call = %+v, want ended call", stored)
			}

			select {
			case event := <-events:
				if event.Call.ID != call.ID || event.Call.State != StateEnded {
					t.Fatalf("event = %+v, want ended call", event)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for ended call event")
			}
		})
	}
}

func TestHangupDoesNotWaitForWiFiCallingCleanup(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	hangupStarted := make(chan struct{})
	releaseHangup := make(chan struct{})
	service := New(store, fakeIMSVoice{
		hangup: func(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error) {
			close(hangupStarted)
			<-releaseHangup
			return pims.VoiceCall{}, nil
		},
	})
	call := storage.Call{
		ID:        "call-slow-hangup",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Route:     RouteWiFiCalling,
		Direction: DirectionOutgoing,
		Number:    "+12242255559",
		State:     StateActive,
		StartedAt: time.Date(2026, 5, 28, 14, 5, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 5, 28, 14, 5, 0, 0, time.UTC),
	}
	if err := store.SaveCall(ctx, call); err != nil {
		t.Fatalf("SaveCall() error = %v", err)
	}
	modem := &mmodem.Modem{
		EquipmentIdentifier: call.ModemID,
		SIM:                 &mmodem.SIM{Identifier: call.ProfileID},
	}

	done := make(chan error, 1)
	go func() {
		_, err := service.UpdateForClient(ctx, modem, ClientUpdate{
			CallID: call.ID,
			Update: UpdateRequest{State: StateEnded},
		})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("UpdateForClient() error = %v", err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("UpdateForClient() waited for Wi-Fi Calling cleanup")
	}
	select {
	case <-hangupStarted:
	case <-time.After(time.Second):
		t.Fatal("HangupCall was not started")
	}
	close(releaseHangup)
}

func TestSaveAndPublishKeepsTerminalCallClosed(t *testing.T) {
	tests := []struct {
		name          string
		existingState string
		nextState     string
		wantState     string
		wantPublish   bool
	}{
		{name: "ended ignores active", existingState: StateEnded, nextState: StateActive, wantState: StateEnded},
		{name: "failed ignores ringing", existingState: StateFailed, nextState: StateRinging, wantState: StateFailed},
		{name: "ended accepts failed", existingState: StateEnded, nextState: StateFailed, wantState: StateFailed, wantPublish: true},
		{name: "active accepts ended", existingState: StateActive, nextState: StateEnded, wantState: StateEnded, wantPublish: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			service := New(store, fakeIMSVoice{})
			events, unsubscribe := service.Subscribe(SubscriptionConfig{Buffer: 1})
			defer unsubscribe()
			existing := storage.Call{
				ID:        "call-terminal",
				ProfileID: "profile-a",
				ModemID:   "modem-1",
				Route:     RouteWiFiCalling,
				Direction: DirectionOutgoing,
				Number:    "+12242255559",
				State:     tt.existingState,
				StartedAt: time.Date(2026, 5, 28, 15, 0, 0, 0, time.UTC),
				EndedAt:   time.Date(2026, 5, 28, 15, 1, 0, 0, time.UTC),
				UpdatedAt: time.Date(2026, 5, 28, 15, 1, 0, 0, time.UTC),
			}
			if err := store.SaveCall(ctx, existing); err != nil {
				t.Fatalf("SaveCall() error = %v", err)
			}
			next := existing
			next.State = tt.nextState
			next.EndedAt = time.Time{}
			if isTerminalCallState(tt.nextState) {
				next.EndedAt = time.Date(2026, 5, 28, 15, 2, 0, 0, time.UTC)
			}
			next.UpdatedAt = time.Date(2026, 5, 28, 15, 2, 0, 0, time.UTC)

			got, err := service.records.saveAndPublish(ctx, next)
			if err != nil {
				t.Fatalf("saveAndPublish() error = %v", err)
			}
			if got.State != tt.wantState {
				t.Fatalf("saveAndPublish() state = %q, want %q", got.State, tt.wantState)
			}
			stored, err := store.Call(ctx, existing.ID)
			if err != nil {
				t.Fatalf("Call() error = %v", err)
			}
			if stored.State != tt.wantState {
				t.Fatalf("stored state = %q, want %q", stored.State, tt.wantState)
			}

			select {
			case event := <-events:
				if !tt.wantPublish {
					t.Fatalf("event = %+v, want no event", event)
				}
				if event.Call.State != tt.wantState {
					t.Fatalf("event state = %q, want %q", event.Call.State, tt.wantState)
				}
			default:
				if tt.wantPublish {
					t.Fatal("missing published call event")
				}
			}
		})
	}
}

func TestUpdateRejectsUnsupportedState(t *testing.T) {
	service := New(nil, fakeIMSVoice{})
	_, err := service.Update(t.Context(), nil, "call-1", UpdateRequest{State: StateFailed})
	if !errors.Is(err, ErrInvalidCallState) {
		t.Fatalf("Update() error = %v, want %v", err, ErrInvalidCallState)
	}
}

func TestUpdateRejectsStateAndHoldTogether(t *testing.T) {
	service := New(nil, fakeIMSVoice{})
	_, err := service.Update(t.Context(), nil, "call-1", UpdateRequest{State: StateActive, Hold: HoldLocal})
	if !errors.Is(err, ErrCallUpdateConflict) {
		t.Fatalf("Update() error = %v, want %v", err, ErrCallUpdateConflict)
	}
}

func TestSetHoldRejectsInvalidHold(t *testing.T) {
	service := New(nil, fakeIMSVoice{})
	_, err := service.SetHold(t.Context(), nil, "call-1", HoldRemote)
	if !errors.Is(err, ErrInvalidCallHold) {
		t.Fatalf("SetHold() error = %v, want %v", err, ErrInvalidCallHold)
	}
}

func TestSendDTMFRejectsInvalidDigitsBeforeLookup(t *testing.T) {
	tests := []struct {
		name    string
		digits  string
		wantErr error
	}{
		{name: "empty", wantErr: ErrDTMFDigitsRequired},
		{name: "whitespace", digits: "  ", wantErr: ErrDTMFDigitsRequired},
		{name: "letter outside dtmf range", digits: "12x", wantErr: ErrInvalidDTMFDigit},
		{name: "unicode digit", digits: "１", wantErr: ErrInvalidDTMFDigit},
	}

	service := New(nil, fakeIMSVoice{})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := service.SendDTMF(t.Context(), nil, "call-1", tt.digits)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("SendDTMF() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidDTMFDigits(t *testing.T) {
	tests := []struct {
		name   string
		digits string
		want   bool
	}{
		{name: "numeric star pound", digits: "123*0#", want: true},
		{name: "upper abcd", digits: "ABCD", want: true},
		{name: "lower abcd", digits: "abcd", want: true},
		{name: "empty", want: true},
		{name: "invalid letter", digits: "E", want: false},
		{name: "plus", digits: "+", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := validDTMFDigits(tt.digits); got != tt.want {
				t.Fatalf("validDTMFDigits(%q) = %v, want %v", tt.digits, got, tt.want)
			}
		})
	}
}

func TestSendDTMFValidatesStoredCallAndRoutesToWiFiCalling(t *testing.T) {
	baseCall := storage.Call{
		ID:        "call-1",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Route:     RouteWiFiCalling,
		Direction: DirectionOutgoing,
		Number:    "+12242255559",
		State:     StateActive,
		Hold:      HoldNone,
		StartedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
	}
	tests := []struct {
		name       string
		call       *storage.Call
		digits     string
		wantErr    error
		wantCalled bool
	}{
		{name: "call not found", digits: "1", wantErr: ErrCallNotFound},
		{name: "modem route unavailable", call: callWith(baseCall, func(call *storage.Call) { call.Route = RouteModem }), digits: "1", wantErr: ErrModemCallingUnavailable},
		{name: "local hold blocks dtmf", call: callWith(baseCall, func(call *storage.Call) { call.Hold = HoldLocal }), digits: "1", wantErr: ErrCallOnHold},
		{name: "local remote hold blocks dtmf", call: callWith(baseCall, func(call *storage.Call) { call.Hold = HoldLocalRemote }), digits: "1", wantErr: ErrCallOnHold},
		{name: "ended state blocks dtmf", call: callWith(baseCall, func(call *storage.Call) { call.State = StateEnded }), digits: "1", wantErr: ErrInvalidDTMFCallState},
		{name: "early media can send dtmf", call: callWith(baseCall, func(call *storage.Call) { call.State = StateEarlyMedia }), digits: "1", wantCalled: true},
		{name: "active can send dtmf", call: &baseCall, digits: "*#", wantCalled: true},
		{name: "confirmed can send dtmf", call: callWith(baseCall, func(call *storage.Call) { call.State = StateConfirmed }), digits: "A", wantCalled: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			if tt.call != nil {
				if err := store.SaveCall(ctx, *tt.call); err != nil {
					t.Fatalf("SaveCall() error = %v", err)
				}
			}
			called := false
			service := New(store, fakeIMSVoice{
				sendDTMF: func(callID string, digits string) error {
					called = true
					if callID != baseCall.ID || digits != tt.digits {
						t.Fatalf("SendCallDTMF() = callID %q digits %q, want %q/%q", callID, digits, baseCall.ID, tt.digits)
					}
					return nil
				},
			})
			modem := &mmodem.Modem{
				EquipmentIdentifier: baseCall.ModemID,
				SIM:                 &mmodem.SIM{Identifier: baseCall.ProfileID},
			}

			err := service.SendDTMF(ctx, modem, baseCall.ID, tt.digits)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("SendDTMF() error = %v, want %v", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("SendDTMF() error = %v", err)
			}
			if called != tt.wantCalled {
				t.Fatalf("SendCallDTMF called = %v, want %v", called, tt.wantCalled)
			}
		})
	}
}

func TestSendDTMFMapsWiFiCallingError(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	call := storage.Call{
		ID:        "call-1",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Route:     RouteWiFiCalling,
		Direction: DirectionOutgoing,
		Number:    "+12242255559",
		State:     StateActive,
		Hold:      HoldNone,
		StartedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
	}
	if err := store.SaveCall(ctx, call); err != nil {
		t.Fatalf("SaveCall() error = %v", err)
	}
	service := New(store, fakeIMSVoice{dtmfErr: pims.ErrNotConnected})
	modem := &mmodem.Modem{
		EquipmentIdentifier: call.ModemID,
		SIM:                 &mmodem.SIM{Identifier: call.ProfileID},
	}

	err := service.SendDTMF(ctx, modem, call.ID, "1")
	if !errors.Is(err, ErrWiFiCallingNotConnected) {
		t.Fatalf("SendDTMF() error = %v, want %v", err, ErrWiFiCallingNotConnected)
	}
}

func callWith(call storage.Call, update func(*storage.Call)) *storage.Call {
	update(&call)
	return &call
}

func TestDeleteRemovesTerminalCallRecords(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	service := New(store, fakeIMSVoice{})
	call := storage.Call{
		ID:        "call-ended",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Route:     RouteWiFiCalling,
		Direction: DirectionOutgoing,
		Number:    "+12242255559",
		State:     StateEnded,
		StartedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
		EndedAt:   time.Date(2026, 5, 27, 10, 1, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 5, 27, 10, 1, 0, 0, time.UTC),
	}
	if err := store.SaveCall(ctx, call); err != nil {
		t.Fatalf("SaveCall() error = %v", err)
	}

	if err := service.records.deleteCall(ctx, call); err != nil {
		t.Fatalf("deleteCall() error = %v", err)
	}
	if _, err := store.Call(ctx, call.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Call(deleted) error = %v, want %v", err, storage.ErrNotFound)
	}
}

func TestDeleteRejectsActiveCallRecords(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	service := New(store, fakeIMSVoice{})
	call := storage.Call{
		ID:        "call-active",
		ProfileID: "profile-a",
		ModemID:   "modem-1",
		Route:     RouteWiFiCalling,
		Direction: DirectionOutgoing,
		Number:    "+12242255559",
		State:     StateActive,
		StartedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 5, 27, 10, 0, 0, 0, time.UTC),
	}
	if err := store.SaveCall(ctx, call); err != nil {
		t.Fatalf("SaveCall() error = %v", err)
	}

	err := service.records.deleteCall(ctx, call)
	if !errors.Is(err, ErrCallRecordActive) {
		t.Fatalf("deleteCall() error = %v, want %v", err, ErrCallRecordActive)
	}
	if _, err := store.Call(ctx, call.ID); err != nil {
		t.Fatalf("Call(active) error = %v", err)
	}
}

func TestSubscribeUnsubscribeLeavesChannelOpen(t *testing.T) {
	tests := []struct {
		name string
		kind EventKind
		dtmf *DTMF
	}{
		{name: "state", kind: EventKindCall},
		{name: "dtmf", kind: EventKindDTMF, dtmf: &DTMF{Digit: "5"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := New(nil, fakeIMSVoice{})
			events, unsubscribe := service.Subscribe(SubscriptionConfig{Kind: tt.kind, Buffer: 1})
			unsubscribe()
			unsubscribe()
			service.events.publish(Event{Call: storage.Call{ID: "call-1"}, DTMF: tt.dtmf})

			select {
			case _, ok := <-events:
				if !ok {
					t.Fatal("Subscribe() channel was closed")
				}
				t.Fatal("event delivered after unsubscribe")
			default:
			}
		})
	}
}

func TestMapWiFiCallingActionError(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		wantErr error
		want    string
	}{
		{name: "nil", err: nil, wantErr: nil},
		{name: "wifi calling disconnected", err: pims.ErrNotConnected, wantErr: ErrWiFiCallingNotConnected},
		{name: "call unavailable", err: pims.ErrUnavailable, wantErr: ErrCallNotFound},
		{name: "dtmf unsupported", err: pims.ErrUnsupportedDTMF, wantErr: ErrUnsupportedDTMF},
		{name: "unexpected", err: errors.New("sip transaction"), want: "answer Wi-Fi Calling: sip transaction"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mapIMSActionError(RouteWiFiCalling, "answer", tt.err)
			if tt.want != "" {
				if err == nil || err.Error() != tt.want {
					t.Fatalf("mapIMSActionError() error = %v, want %q", err, tt.want)
				}
				return
			}
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("mapIMSActionError() error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("mapIMSActionError() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

type fakeIMSVoice struct {
	status     pims.VoiceStatus
	statusErr  error
	dialErr    error
	voiceCall  pims.VoiceCall
	answerCall pims.VoiceCall
	rejectCall pims.VoiceCall
	hangupCall pims.VoiceCall
	holdCall   pims.VoiceCall
	resumeCall pims.VoiceCall
	dtmfErr    error
	sendDTMF   func(string, string) error
	hangup     func(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error)
	mediaErr   error
	subscribe  func(pims.VoiceEventFunc) func()
}

func (f fakeIMSVoice) Status(context.Context, *mmodem.Modem) (pims.VoiceStatus, error) {
	return f.status, f.statusErr
}
func (f fakeIMSVoice) DialCall(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error) {
	return f.voiceCall, f.dialErr
}
func (f fakeIMSVoice) AnswerCall(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error) {
	return f.answerCall, nil
}
func (f fakeIMSVoice) RejectCall(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error) {
	return f.rejectCall, nil
}
func (f fakeIMSVoice) HangupCall(ctx context.Context, modem *mmodem.Modem, callID string) (pims.VoiceCall, error) {
	if f.hangup != nil {
		return f.hangup(ctx, modem, callID)
	}
	return f.hangupCall, nil
}
func (f fakeIMSVoice) HoldCall(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error) {
	return f.holdCall, nil
}
func (f fakeIMSVoice) ResumeCall(context.Context, *mmodem.Modem, string) (pims.VoiceCall, error) {
	return f.resumeCall, nil
}
func (f fakeIMSVoice) SendCallDTMF(ctx context.Context, modem *mmodem.Modem, callID string, digits string) error {
	if f.sendDTMF != nil {
		return f.sendDTMF(callID, digits)
	}
	return f.dtmfErr
}
func (f fakeIMSVoice) OpenCallMedia(context.Context, *mmodem.Modem, string) (pims.MediaSession, error) {
	if f.mediaErr != nil {
		return nil, f.mediaErr
	}
	return nil, pims.ErrUnavailable
}
func (f fakeIMSVoice) SubscribeVoiceEvents(fn pims.VoiceEventFunc) func() {
	if f.subscribe != nil {
		return f.subscribe(fn)
	}
	return func() {}
}

func testStore(t *testing.T) *storage.Store {
	t.Helper()
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "sigmo.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	})
	return store
}
