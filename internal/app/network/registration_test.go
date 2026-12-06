package network

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/httpapi"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
	"github.com/damonto/sigmo/internal/pkg/networkprefs"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

func TestRegistrationIgnoresLegacyModemPreference(t *testing.T) {
	t.Parallel()
	probe := &registrarProbe{selectionErr: wwan.ErrUnsupported}
	n, store := newRegistrationTestNetwork(t, probe)
	legacy := networkRegistrationPreference{Mode: RegistrationModeManual, OperatorCode: "46001"}
	if err := store.Put(t.Context(), "modem:imei-1", networkRegistrationKey, legacy); err != nil {
		t.Fatalf("save legacy preference: %v", err)
	}
	result, err := n.Registration(t.Context(), &mmodem.Modem{EquipmentIdentifier: "imei-1"})
	if err != nil {
		t.Fatalf("Registration() error = %v", err)
	}
	if *result != (RegistrationResponse{Mode: RegistrationModeAutomatic}) {
		t.Fatalf("Registration() = %+v, want automatic", result)
	}
}

func TestSetRegistrationHTTPRequiresActiveSIM(t *testing.T) {
	t.Parallel()
	probe := &registrarProbe{}
	n, _ := newRegistrationTestNetwork(t, probe)
	h := &Handler{registry: staticModemFinder{modem: &mmodem.Modem{EquipmentIdentifier: "imei-1"}}, networks: n}
	server := echo.New()
	server.HTTPErrorHandler = httpapi.HTTPErrorHandler
	server.PUT("/modems/:id/network-settings/registration", h.SetRegistration)

	req := httptest.NewRequest(http.MethodPut, "/modems/imei-1/network-settings/registration", strings.NewReader(`{"mode":"automatic"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, req)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"error_code":"sim_profile_not_found"`) {
		t.Fatalf("response = %d %s, want a SIM profile not found error", response.Code, response.Body.String())
	}
	if got := probe.recorded(); len(got) != 0 {
		t.Fatalf("modem calls = %v, want none", got)
	}
}

func TestRunRegistrationRestoreRequiresStorage(t *testing.T) {
	t.Parallel()

	err := RunRegistrationRestore(t.Context(), nil, nil)
	if err == nil {
		t.Fatal("RunRegistrationRestore() error = nil, want storage error")
	}
	if !errors.Is(err, errNetworkRegistrationStorageRequired) {
		t.Fatalf("RunRegistrationRestore() error = %v, want storage error", err)
	}
}

func TestNewNetworkRequiresDependencies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		preferences func(t *testing.T) *networkprefs.Store
		store       func(t *testing.T) *storage.Store
		want        error
	}{
		{
			name: "preferences required",
			store: func(t *testing.T) *storage.Store {
				t.Helper()
				return openNetworkTestStore(t)
			},
			want: errNetworkPreferencesRequired,
		},
		{
			name: "storage required",
			preferences: func(t *testing.T) *networkprefs.Store {
				t.Helper()
				prefs, err := networkprefs.New(openNetworkTestStore(t))
				if err != nil {
					t.Fatalf("networkprefs.New() error = %v", err)
				}
				return prefs
			},
			want: errNetworkRegistrationStorageRequired,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var preferences *networkprefs.Store
			if tt.preferences != nil {
				preferences = tt.preferences(t)
			}
			var store *storage.Store
			if tt.store != nil {
				store = tt.store(t)
			}
			_, err := newNetwork(preferences, store, nil)
			if err == nil {
				t.Fatal("newNetwork() error = nil, want dependency error")
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("newNetwork() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func openNetworkTestStore(t *testing.T) *storage.Store {
	t.Helper()

	db, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "sigmo.db"))
	if err != nil {
		t.Fatalf("storage.Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	})
	return db
}
