package internet

import (
	"context"
	"fmt"

	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

// A modem can serve several SIMs over its lifetime. Always replace the
// preferences and their owner together, even when only the route changes.
type profilePreferences struct {
	profileID string
	prefs     Preferences
}

func (s *modemState) cachePreferences(profileID string, prefs Preferences) {
	s.preferences = profilePreferences{profileID: profileID, prefs: normalizePreferences(prefs)}
}

func (c *modemSessions) cachedPreferences(modemID, profileID string) Preferences {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.modems[modemID]
	if state == nil || state.preferences.profileID != profileID {
		return Preferences{}
	}
	return state.preferences.prefs
}

func (c *Connector) savedPreference(ctx context.Context, modem internetModem) Preferences {
	return c.preferenceForProfile(ctx, modem.id(), modem.profileID())
}

func (c *Connector) preferenceForProfile(ctx context.Context, modemID, profileID string) Preferences {
	if profileID != "" {
		if saved, ok, err := c.loadInternetPreferences(ctx, profileID); err == nil && ok {
			return saved
		}
	}
	return c.sessions.cachedPreferences(modemID, profileID)
}

func (c *Connector) clearAlwaysOnState(ctx context.Context, modem internetModem) error {
	// Route handoff can update the same profile from another modem.
	defer c.host.lockRoutes()()
	modemID := modem.id()
	profileID := modem.profileID()
	prefs, found, err := c.loadInternetPreferences(ctx, profileID)
	if err != nil {
		return fmt.Errorf("read internet preferences before clearing always on: %w", err)
	}
	if !found {
		prefs = c.sessions.cachedPreferences(modemID, profileID)
	}
	prefs.AlwaysOn = false
	if err := c.saveInternetPreferences(ctx, profileID, prefs); err != nil {
		return fmt.Errorf("clear always on state: %w", err)
	}
	c.sessions.setAlwaysOnPreferenceInMemory(modemID, profileID, prefs)
	return nil
}

func (c *modemSessions) setAlwaysOnPreferenceInMemory(modemID, profileID string, prefs Preferences) {
	c.mu.Lock()
	defer c.mu.Unlock()

	state := c.modemStateLocked(modemID)
	if tracked := state.bearer; tracked != nil && tracked.activation.ICCID == profileID {
		tracked.prefs.AlwaysOn = false
	}
	if connection := state.qmap; connection != nil && connection.primary.tracked.activation.ICCID == profileID {
		updated := cloneQMAPConnection(connection)
		updated.primary.tracked.prefs.AlwaysOn = false
		state.qmap = updated
	}
	if hasInternetPreference(prefs) {
		state.cachePreferences(profileID, prefs)
	} else {
		state.preferences = profilePreferences{}
	}
}

// connectionPreferences uses only the current profile's successful preferences
// before falling back to the APN database, on both normal and QMAP data paths.
func (c *Connector) connectionPreferences(ctx context.Context, modem internetModem, profileID string, prefs Preferences) Preferences {
	if prefs.APN == "" || prefs.CustomDNS == nil {
		remembered := c.preferenceForProfile(ctx, modem.id(), profileID)
		if prefs.APN == "" {
			prefs.APN = apnForModem(modem, "", "", remembered.APN)
			if remembered.APN != "" && prefs.APNUsername == "" && prefs.APNPassword == "" && prefs.APNAuth == "" {
				prefs.APNUsername = remembered.APNUsername
				prefs.APNPassword = remembered.APNPassword
				prefs.APNAuth = remembered.APNAuth
			}
		}
		if prefs.CustomDNS == nil {
			prefs.CustomDNS = remembered.CustomDNS
		}
	}
	return preferencesWithDefaultAPNCredentials(modem, prefs)
}

func (c *Connector) bearerMigrationPreferences(ctx context.Context, modem internetModem, bearer *mmodem.Bearer) Preferences {
	if tracked, ok := c.sessions.connection(modem.id()); ok && tracked.modemGeneration == modem.generation() &&
		tracked.activation == modem.simIdentity() && tracked.bearerPath == bearer.Path() {
		return tracked.prefs
	}
	return recoverPreferences(ctx, bearer, c.savedPreference(ctx, modem))
}
