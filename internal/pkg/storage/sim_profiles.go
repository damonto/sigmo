package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/damonto/sigmo/internal/pkg/storage/query"
)

// ProfileKind identifies a stored SIM profile. An empty value means its kind is unknown.
type ProfileKind string

const (
	ProfileKindESIM     ProfileKind = "esim"
	ProfileKindPhysical ProfileKind = "physical"
)

// SIMProfile stores the last known identity and display metadata of a physical SIM or eSIM.
type SIMProfile struct {
	Icon         string
	DisplayKnown bool

	// DisplayRevision is captured before a card read when DisplayKnown is true.
	// Cached branding must never be passed back as a fresh observation.
	DisplayRevision uint64
	Region          string
	Kind            ProfileKind
	SEID            string
	ProfileID       string
	ModemID         string
	Label           string
	Number          string
}

// SIMProfileSummary contains the saved part of a modem overview. Display is
// nil until branding has been confirmed and after a nickname invalidation.
type SIMProfileSummary struct {
	Number  string
	Display *SIMDisplay
}

// SIMProfileSummaries reads all visible profile metadata in one query.
func (s *Store) SIMProfileSummaries(ctx context.Context, ids []string) (map[string]SIMProfileSummary, error) {
	result := make(map[string]SIMProfileSummary, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("encode SIM profile IDs: %w", err)
	}
	rows, err := query.New(s.db).SIMProfileSummaries(ctx, string(data))
	if err != nil {
		return nil, fmt.Errorf("read SIM profile summaries: %w", err)
	}
	for _, row := range rows {
		summary := SIMProfileSummary{Number: row.Number}
		if row.DisplayKnown != 0 {
			summary.Display = &SIMDisplay{Label: row.Label, Icon: row.Icon}
		}
		result[row.ProfileID] = summary
	}
	return result, nil
}

// SIMProfileNumbers returns known numbers for the requested ICCIDs, including inactive SIMs.
func (s *Store) SIMProfileNumbers(ctx context.Context, profileIDs []string) (map[string]string, error) {
	numbers := make(map[string]string)
	if len(profileIDs) == 0 {
		return numbers, nil
	}
	// A JSON array keeps the query below SQLite's parameter limit for large eUICCs.
	ids, err := json.Marshal(profileIDs)
	if err != nil {
		return nil, fmt.Errorf("encode SIM profile IDs: %w", err)
	}
	rows, err := query.New(s.db).SIMProfileNumbers(ctx, string(ids))
	if err != nil {
		return nil, fmt.Errorf("read SIM profile numbers: %w", err)
	}
	for _, row := range rows {
		numbers[row.ProfileID] = row.Number
	}
	return numbers, nil
}

// SaveSIMProfileNumber records an explicit edit or a fresh network observation for an ICCID.
func (s *Store) SaveSIMProfileNumber(ctx context.Context, profileID, modemID, number string) error {
	profileID, modemID, number = strings.TrimSpace(profileID), strings.TrimSpace(modemID), strings.TrimSpace(number)
	if profileID == "" || modemID == "" || number == "" {
		return errors.New("SIM profile, modem and number are required")
	}
	err := query.New(s.db).SaveSIMProfileNumber(ctx, query.SaveSIMProfileNumberParams{
		ProfileID: profileID, ModemID: modemID, Number: number,
	})
	if err != nil {
		return fmt.Errorf("save SIM profile number: %w", err)
	}
	return nil
}

// RecordSIMProfile saves confirmed SIM metadata and associates unassigned history.
// An observed card number fills an empty value without replacing a saved number.
func (s *Store) RecordSIMProfile(ctx context.Context, profile SIMProfile) error {
	return s.RecordSIMProfiles(ctx, []SIMProfile{profile})
}

// RecordSIMProfiles persists one inventory and its history associations atomically.
func (s *Store) RecordSIMProfiles(ctx context.Context, profiles []SIMProfile) error {
	if len(profiles) == 0 {
		return nil
	}
	// Lock before opening the transaction, in the same order as invalidation.
	s.simDisplayMu.RLock()
	defer s.simDisplayMu.RUnlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin SIM profile update: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // Keep SIM metadata and historical attribution together.
	queries := query.New(tx)
	for _, profile := range profiles {
		if err := recordSIMProfile(ctx, queries, profile, s.simDisplayRevision); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit SIM profile update: %w", err)
	}
	return nil
}

func recordSIMProfile(ctx context.Context, queries *query.Queries, profile SIMProfile, revision uint64) error {
	profile.ProfileID = strings.TrimSpace(profile.ProfileID)
	profile.ModemID = strings.TrimSpace(profile.ModemID)
	profile.Label = strings.TrimSpace(profile.Label)
	profile.Number = strings.TrimSpace(profile.Number)
	if profile.ProfileID == "" || profile.ModemID == "" {
		return nil
	}
	if profile.DisplayKnown && profile.DisplayRevision != revision {
		profile.Label = ""
		profile.DisplayKnown = false
	}
	if !profile.DisplayKnown {
		profile.Icon = ""
	}
	var err error
	previousRegion := ""
	if profile.Region != "" {
		previousRegion, err = queries.SIMProfileRegion(ctx, profile.ProfileID)
		if err != nil {
			return fmt.Errorf("read previous SIM region: %w", err)
		}
	}
	err = queries.RecordSIMProfile(ctx, query.RecordSIMProfileParams{
		ProfileID: profile.ProfileID, ModemID: profile.ModemID, Label: profile.Label,
		Number: profile.Number, Region: profile.Region, Kind: string(profile.Kind), SEID: profile.SEID,
		Icon: profile.Icon, DisplayKnown: int64(boolInt(profile.DisplayKnown)),
	})
	if err != nil {
		return fmt.Errorf("record SIM profile: %w", err)
	}
	if err := queries.BackfillMessageModem(ctx, query.BackfillMessageModemParams{ModemID: profile.ModemID, ProfileID: profile.ProfileID}); err != nil {
		return fmt.Errorf("backfill message device: %w", err)
	}
	if profile.Region != "" && profile.Region != previousRegion {
		if err := updateConversationKeys(ctx, queries, profile.ProfileID); err != nil {
			return err
		}
	}
	return nil
}

// SIMDisplay is confirmed eSIM branding, cached independently of live availability.
type SIMDisplay struct {
	Label string
	Icon  string
}

// ReadSIMDisplay returns persisted branding without accessing the card.
func (s *Store) ReadSIMDisplay(ctx context.Context, profileID string) (SIMDisplay, bool, error) {
	row, err := query.New(s.db).ReadSIMDisplay(ctx, profileID)
	if errors.Is(err, sql.ErrNoRows) {
		return SIMDisplay{}, false, nil
	}
	if err != nil {
		return SIMDisplay{}, false, fmt.Errorf("read SIM display: %w", err)
	}
	return SIMDisplay{Label: row.Label, Icon: row.Icon}, true, nil
}

// SIMDisplayRevision must be captured before reading branding from a card.
// It only tracks in-flight reads; persisted branding survives process restarts.
func (s *Store) SIMDisplayRevision() uint64 {
	s.simDisplayMu.RLock()
	defer s.simDisplayMu.RUnlock()
	return s.simDisplayRevision
}

// InvalidateSIMDisplay requests a fresh card read after a successful nickname change.
func (s *Store) InvalidateSIMDisplay(ctx context.Context, profileID string) error {
	s.simDisplayMu.Lock()
	defer s.simDisplayMu.Unlock()
	s.simDisplayRevision++
	if err := query.New(s.db).InvalidateSIMDisplay(ctx, profileID); err != nil {
		return fmt.Errorf("invalidate SIM display: %w", err)
	}
	return nil
}

func updateConversationKeys(ctx context.Context, queries *query.Queries, profileID string) error {
	participants, err := queries.ProfileConversationParticipants(ctx, profileID)
	if err != nil {
		return fmt.Errorf("read historical participants: %w", err)
	}
	for _, participant := range participants {
		err := queries.UpdateConversationParticipantKey(ctx, query.UpdateConversationParticipantKeyParams{
			ID: participant.ID, ParticipantKey: ParticipantKey(participant.Participant, participant.Region),
		})
		if err != nil {
			return fmt.Errorf("normalize historical participant: %w", err)
		}
	}
	return nil
}
