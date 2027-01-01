package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/damonto/sigmo/internal/pkg/phonenumber"
	"github.com/damonto/sigmo/internal/pkg/storage/query"
)

// ProfileDeletionState records a deletion and any subsequent history assignment.
type ProfileDeletionState string

// The zero value denotes a profile without a recorded deletion.
const (
	ProfileDeletionNone      ProfileDeletionState = ""
	ProfileDeletionPending   ProfileDeletionState = "pending"
	ProfileDeletionConfirmed ProfileDeletionState = "deleted"
	ProfileDeletionAssigned  ProfileDeletionState = "assigned"
)

// SIMLine includes archived identities. Present is established by a fresh inventory.
type SIMLine struct {
	ProfileID     string               `json:"profileId"`
	ModemID       string               `json:"modemId"`
	Label         string               `json:"label"`
	Number        string               `json:"number"`
	Region        string               `json:"region"`
	Kind          ProfileKind          `json:"kind"`
	SEID          string               `json:"seId"`
	DeletionState ProfileDeletionState `json:"deletionState"`
	SuccessorID   string               `json:"successorId"`
	MessageCount  int                  `json:"messageCount"`
	CallCount     int                  `json:"callCount"`
	Present       bool                 `json:"present"`
	Active        bool                 `json:"active"`
	CanMessage    bool                 `json:"canMessage"`
	CanCall       bool                 `json:"canCall"`
}

// SIMLines reads cached identities without contacting modems.
func (s *Store) SIMLines(ctx context.Context) ([]SIMLine, error) {
	rows, err := query.New(s.db).ListSIMLines(ctx)
	if err != nil {
		return nil, fmt.Errorf("list SIM lines: %w", err)
	}
	items := make([]SIMLine, 0, len(rows))
	for _, row := range rows {
		number := phonenumber.NormalizeOwnNumber(row.Number, row.Region)
		items = append(items, SIMLine{
			ProfileID: row.ProfileID, ModemID: row.ModemID, Label: row.Label, Number: number,
			Region: row.Region, Kind: ProfileKind(row.Kind), SEID: row.SEID,
			DeletionState: ProfileDeletionState(row.DeletionState), SuccessorID: row.SuccessorID,
			MessageCount: int(row.MessageCount), CallCount: int(row.CallCount),
		})
	}
	return items, nil
}

// MarkProfileDeletion persists intent before hardware changes and the confirmed result afterwards.
func (s *Store) MarkProfileDeletion(ctx context.Context, profileID string, state ProfileDeletionState) error {
	err := query.New(s.db).MarkProfileDeletion(ctx, query.MarkProfileDeletionParams{State: string(state), ProfileID: profileID})
	if err != nil {
		return fmt.Errorf("record profile deletion: %w", err)
	}
	return nil
}

// ConfirmESIMProfileDeletion records absence only at the last confirmed location.
// Completed history assignments remain intact when a client retries deletion.
func (s *Store) ConfirmESIMProfileDeletion(ctx context.Context, profileID, modemID, seID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin eSIM deletion confirmation: %w", err)
	}
	defer tx.Rollback()
	q := query.New(tx)
	err = q.ConfirmESIMProfileDeletion(ctx, query.ConfirmESIMProfileDeletionParams{
		ProfileID: profileID, ModemID: modemID, SEID: seID,
	})
	if err != nil {
		return fmt.Errorf("confirm eSIM profile deletion: %w", err)
	}
	if err := stopDeletedSIMAutomations(ctx, q, profileID, modemID, seID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit eSIM deletion confirmation: %w", err)
	}
	return nil
}

// ReconcileProfileDeletion applies an inventory result only if the profile's
// location, deletion state and successor still match the observation.
func (s *Store) ReconcileProfileDeletion(ctx context.Context, observed SIMLine, state ProfileDeletionState) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin profile deletion reconciliation: %w", err)
	}
	defer tx.Rollback()
	q := query.New(tx)
	count, err := q.ReconcileProfileDeletion(ctx, query.ReconcileProfileDeletionParams{
		ProfileID: observed.ProfileID, ModemID: observed.ModemID, SEID: observed.SEID,
		ExpectedState: string(observed.DeletionState), ExpectedSuccessor: observed.SuccessorID, NewState: string(state),
	})
	if err != nil {
		return false, fmt.Errorf("reconcile profile deletion: %w", err)
	}
	if count == 0 {
		return false, nil
	}
	if state == ProfileDeletionConfirmed {
		if err := stopDeletedSIMAutomations(ctx, q, observed.ProfileID, observed.ModemID, observed.SEID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit profile deletion reconciliation: %w", err)
	}
	return true, nil
}

// HistoryAssignment names an already-deleted source and a freshly verified target.
type HistoryAssignment struct {
	SourceProfileID string
	TargetProfileID string
}

// ErrInvalidAssignment prevents accidental movement of live or unidentified histories.
var ErrInvalidAssignment = errors.New("history assignment requires a deleted source and a different existing target")

// AssignHistory preserves carrier identities, read state and recording keys.
func (s *Store) AssignHistory(ctx context.Context, assignment HistoryAssignment) error {
	source, target := assignment.SourceProfileID, assignment.TargetProfileID
	if source == "" || target == "" || source == target {
		return ErrInvalidAssignment
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin history assignment: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	queries := query.New(tx)
	origin, err := queries.ReadAssignmentSource(ctx, source)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidAssignment
	}
	if err != nil {
		return fmt.Errorf("read assignment source: %w", err)
	}
	state := ProfileDeletionState(origin.DeletionState)
	if state == ProfileDeletionAssigned && origin.SuccessorID == target {
		return nil
	}
	if state != ProfileDeletionConfirmed {
		return ErrInvalidAssignment
	}
	valid, err := queries.ValidAssignmentTarget(ctx, target)
	if err != nil {
		return fmt.Errorf("read assignment target: %w", err)
	}
	if !valid {
		return ErrInvalidAssignment
	}
	if err := queries.AssignMessageHistory(ctx, query.AssignMessageHistoryParams{Target: target, Source: source}); err != nil {
		return fmt.Errorf("assign message history: %w", err)
	}
	if err := queries.AssignCallHistory(ctx, query.AssignCallHistoryParams{Target: target, Source: source}); err != nil {
		return fmt.Errorf("assign call history: %w", err)
	}
	if err := queries.AssignProfileSuccessors(ctx, query.AssignProfileSuccessorsParams{Target: target, Source: source}); err != nil {
		return fmt.Errorf("assign profile successors: %w", err)
	}
	if err := queries.CompleteHistoryAssignment(ctx, query.CompleteHistoryAssignmentParams{Target: target, Source: source}); err != nil {
		return fmt.Errorf("complete history assignment: %w", err)
	}
	if err := advanceMessageState(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit history assignment: %w", err)
	}
	return nil
}

// CallHistory returns records independently of currently enabled SIMs.
func (s *Store) CallHistory(ctx context.Context, filter HistoryFilter) ([]Call, string, error) {
	limit, cursor, err := pageCursor(filter)
	if err != nil {
		return nil, "", err
	}
	queries := query.New(s.db)
	if cursor.ID == "" {
		cursor.Snapshot, err = queries.ReadCallSnapshot(ctx)
		if err != nil {
			return nil, "", fmt.Errorf("read call snapshot: %w", err)
		}
	}
	var missed int64
	if filter.Missed {
		missed = 1
	}
	rows, err := queries.ListCallHistory(ctx, query.ListCallHistoryParams{ProfileID: filter.ProfileID, ModemID: filter.ModemID, Search: filter.Query, SearchPattern: likePattern(filter.Query), Missed: missed, Snapshot: cursor.Snapshot, CursorID: cursor.ID, CursorTimestamp: cursor.Timestamp, PageLimit: int64(limit + 1)})
	if err != nil {
		return nil, "", fmt.Errorf("list call history: %w", err)
	}
	items := make([]Call, 0, len(rows))
	for _, row := range rows {
		call, err := storedCall(query.ReadCallRow(row))
		if err != nil {
			return nil, "", err
		}
		items = append(items, call)
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeHistoryCursor(historyCursor{Snapshot: cursor.Snapshot, Timestamp: timeText(last.StartedAt), ID: last.ID})
	}
	return items, next, nil
}

// CommunicationTime uses the confirmed operation's time instead of a delayed poll's time.
func CommunicationTime(value time.Time) string { return timeText(value) }
