package internet

import (
	"errors"
	"reflect"
	"testing"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func TestConnectorAlwaysOnStatePolicy(t *testing.T) {
	t.Parallel()

	const modemID = "modem-1"
	const profileID = "8901000000000000000"

	tests := []struct {
		name      string
		run       func(t *testing.T, c *Connector)
		wantState bool
		wantPrefs Preferences
	}{
		{
			name: "sync enabled writes state",
			run: func(t *testing.T, c *Connector) {
				t.Helper()

				prefs := Preferences{APN: "internet", DefaultRoute: true, ProxyEnabled: true, AlwaysOn: true}
				if err := c.saveInternetPreferences(t.Context(), profileID, prefs); err != nil {
					t.Fatalf("saveInternetPreferences() error = %v", err)
				}
				c.sessions.modems[modemID] = &modemState{preferences: profilePreferences{profileID: profileID, prefs: prefs}}
			},
			wantState: true,
			wantPrefs: Preferences{APN: "internet", DefaultRoute: true, ProxyEnabled: true, AlwaysOn: true},
		},
		{
			name: "manual clear saves preferences with always on disabled",
			run: func(t *testing.T, c *Connector) {
				t.Helper()

				prefs := Preferences{APN: "internet", DefaultRoute: true, ProxyEnabled: true, AlwaysOn: true}
				if err := c.saveInternetPreferences(t.Context(), profileID, prefs); err != nil {
					t.Fatalf("saveInternetPreferences() error = %v", err)
				}
				modem := fakeInternetModem{modemID: modemID, iccidValue: profileID}
				if err := c.clearAlwaysOnState(t.Context(), modem); err != nil {
					t.Fatalf("clearAlwaysOnState() error = %v", err)
				}
			},
			wantPrefs: Preferences{APN: "internet", DefaultRoute: true, ProxyEnabled: true},
		},
		{
			name: "saving disabled preferences removes the always-on request",
			run: func(t *testing.T, c *Connector) {
				t.Helper()

				prefs := Preferences{APN: "internet", AlwaysOn: true}
				if err := c.saveInternetPreferences(t.Context(), profileID, prefs); err != nil {
					t.Fatalf("saveInternetPreferences() setup error = %v", err)
				}
				if err := c.saveInternetPreferences(t.Context(), profileID, Preferences{APN: "internet"}); err != nil {
					t.Fatalf("saveInternetPreferences() error = %v", err)
				}
				c.sessions.modems[modemID] = &modemState{preferences: profilePreferences{profileID: profileID, prefs: Preferences{APN: "internet"}}}
			},
			wantPrefs: Preferences{APN: "internet"},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, err := NewConnector(ConnectorConfig{State: testStore(t)})
			if err != nil {
				t.Fatalf("NewConnector() error = %v", err)
			}
			tt.run(t, c)

			_, ok, err := c.loadAlwaysOnStateForProfile(t.Context(), profileID)
			if err != nil {
				t.Fatalf("loadAlwaysOnStateForProfile() error = %v", err)
			}
			if ok != tt.wantState {
				t.Fatalf("loadAlwaysOnStateForProfile() ok = %t, want %t", ok, tt.wantState)
			}
			restarted, err := NewConnector(ConnectorConfig{State: c.state})
			if err != nil {
				t.Fatalf("restart connector: %v", err)
			}
			active := fakeInternetModem{modemID: modemID, iccidValue: profileID}
			if got := restarted.savedPreference(t.Context(), active); !reflect.DeepEqual(got, tt.wantPrefs) {
				t.Fatalf("preferences after restart = %+v, want %+v", got, tt.wantPrefs)
			}
			active.iccidValue = "8901000000000000001"
			if got := restarted.savedPreference(t.Context(), active); !reflect.DeepEqual(got, Preferences{}) {
				t.Fatalf("other SIM preferences = %+v, want defaults", got)
			}
			if got := c.sessions.cachedPreferences(modemID, profileID); !reflect.DeepEqual(got, tt.wantPrefs) {
				t.Fatalf("preference() = %#v, want %#v", got, tt.wantPrefs)
			}
		})
	}
}

func TestAlwaysOnStateUsesCurrentProfile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		modem   fakeInternetModem
		states  map[string]Preferences
		wantAPN string
	}{
		{
			name:  "first profile",
			modem: fakeInternetModem{modemID: "modem-1", iccidValue: "8901000000000000001"},
			states: map[string]Preferences{
				"8901000000000000001": {APN: "first", AlwaysOn: true},
				"8901000000000000002": {APN: "second", AlwaysOn: true},
			},
			wantAPN: "first",
		},
		{
			name:  "second profile",
			modem: fakeInternetModem{modemID: "modem-1", iccidValue: "8901000000000000002"},
			states: map[string]Preferences{
				"8901000000000000001": {APN: "first", AlwaysOn: true},
				"8901000000000000002": {APN: "second", AlwaysOn: true},
			},
			wantAPN: "second",
		},
		{
			name:  "unknown profile falls back to runtime preference",
			modem: fakeInternetModem{modemID: "modem-1", iccidValue: "8901000000000000003"},
			states: map[string]Preferences{
				"8901000000000000001": {APN: "first", AlwaysOn: true},
			},
			wantAPN: "runtime",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, err := NewConnector(ConnectorConfig{State: testStore(t)})
			if err != nil {
				t.Fatalf("NewConnector() error = %v", err)
			}
			c.sessions.modems[tt.modem.id()] = &modemState{preferences: profilePreferences{profileID: tt.modem.profileID(), prefs: Preferences{APN: "runtime"}}}
			for profileID, prefs := range tt.states {
				if err := c.saveInternetPreferences(t.Context(), profileID, prefs); err != nil {
					t.Fatalf("saveInternetPreferences(%s) error = %v", profileID, err)
				}
			}

			got, err := c.current(t.Context(), tt.modem)
			if err != nil {
				t.Fatalf("current() error = %v", err)
			}
			if got.APN != tt.wantAPN {
				t.Fatalf("current() APN = %q, want %q", got.APN, tt.wantAPN)
			}
		})
	}
}

func TestConnectPreferencesRequireProfileID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		prefs          Preferences
		wantProfileErr bool
	}{
		{name: "always on requires profile", prefs: Preferences{APN: "internet", AlwaysOn: true}, wantProfileErr: true},
		{name: "custom DNS requires profile", prefs: Preferences{APN: "internet", CustomDNS: []string{"9.9.9.9"}}, wantProfileErr: true},
		{name: "carrier DNS does not require profile", prefs: Preferences{APN: "internet", CustomDNS: []string{}}},
		{name: "manual connection does not require profile", prefs: Preferences{APN: "internet"}},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, err := NewConnector(ConnectorConfig{State: testStore(t)})
			if err != nil {
				t.Fatalf("NewConnector() error = %v", err)
			}
			_, err = c.connectBearerLocked(t.Context(), fakeInternetModem{modemID: "modem-1"}, mmodem.SIMIdentity{}, tt.prefs, connectPersistent)
			if errors.Is(err, ErrProfileIDRequired) != tt.wantProfileErr {
				t.Fatalf("connectBearerLocked() error = %v, profile error = %t, want %t", err, errors.Is(err, ErrProfileIDRequired), tt.wantProfileErr)
			}
		})
	}
}

func TestDisconnectClearsAlwaysOnButRestoreCleanupKeepsProfileState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		clearAlwaysOn     bool
		wantAlwaysOnState bool
	}{
		{name: "restore cleanup keeps state", clearAlwaysOn: false, wantAlwaysOnState: true},
		{name: "manual disconnect clears state", clearAlwaysOn: true},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, err := NewConnector(ConnectorConfig{State: testStore(t)})
			if err != nil {
				t.Fatalf("NewConnector() error = %v", err)
			}
			modem := fakeInternetModem{modemID: "modem-1", iccidValue: "8901000000000000000"}
			prefs := Preferences{APN: "internet", AlwaysOn: true}
			if err := c.saveInternetPreferences(t.Context(), modem.iccidValue, prefs); err != nil {
				t.Fatalf("saveInternetPreferences() error = %v", err)
			}

			if err := c.disconnect(t.Context(), modem, tt.clearAlwaysOn); err != nil {
				t.Fatalf("disconnect() error = %v", err)
			}

			_, ok, err := c.loadAlwaysOnStateForProfile(t.Context(), modem.iccidValue)
			if err != nil {
				t.Fatalf("loadAlwaysOnStateForProfile() error = %v", err)
			}
			if ok != tt.wantAlwaysOnState {
				t.Fatalf("loadAlwaysOnStateForProfile() ok = %t, want %t", ok, tt.wantAlwaysOnState)
			}
		})
	}
}

func TestRestoreAlwaysOnRespectsManualClear(t *testing.T) {
	t.Parallel()

	const modemID = "modem-1"
	const profileID = "8901000000000000000"

	c, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatalf("NewConnector() error = %v", err)
	}
	prefs := Preferences{APN: "internet", DefaultRoute: true, AlwaysOn: true}
	if err := c.saveInternetPreferences(t.Context(), profileID, prefs); err != nil {
		t.Fatalf("saveInternetPreferences() error = %v", err)
	}
	modem := &mmodem.Modem{EquipmentIdentifier: modemID, SIM: &mmodem.SIM{Identifier: profileID}}
	if err := c.clearAlwaysOnState(t.Context(), modemAccess{modem: modem}); err != nil {
		t.Fatalf("clearAlwaysOnState() error = %v", err)
	}

	if err := c.restoreAlwaysOn(t.Context(), modem); err != nil {
		t.Fatalf("restoreAlwaysOn() error = %v", err)
	}
	_, ok, err := c.loadAlwaysOnStateForProfile(t.Context(), profileID)
	if err != nil {
		t.Fatalf("loadAlwaysOnStateForProfile() error = %v", err)
	}
	if ok {
		t.Fatal("loadAlwaysOnStateForProfile() ok = true, want false")
	}
}

func TestDisconnectPreservesUnreadablePreferences(t *testing.T) {
	c, err := NewConnector(ConnectorConfig{State: testStore(t)})
	if err != nil {
		t.Fatal(err)
	}
	m := fakeInternetModem{modemID: "modem", iccidValue: "profile"}
	saved := Preferences{APN: "existing-apn", AlwaysOn: true, CustomDNS: []string{"invalid-dns"}}
	ctx := t.Context()
	if err := c.state.Put(ctx, profileScope(m.profileID()), internetPreferencesKey, saved); err != nil {
		t.Fatal(err)
	}
	if err := c.disconnect(ctx, m, true); !errors.Is(err, ErrInvalidCustomDNS) {
		t.Errorf("disconnect error = %v, want invalid saved DNS", err)
	}
	var got Preferences
	if err := c.state.Get(ctx, profileScope(m.profileID()), internetPreferencesKey, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, saved) {
		t.Fatalf("disconnect overwrote saved preferences: %+v", got)
	}
}
