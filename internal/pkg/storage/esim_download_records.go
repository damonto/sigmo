package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/damonto/sigmo/internal/pkg/storage/query"
)

// ESIMDownloadRecord holds a profile's activation parameters at installation time.
type ESIMDownloadRecord struct {
	ICCID            string    `json:"iccid"`
	Name             string    `json:"name"`
	SMDP             string    `json:"smdp"`
	MatchingID       string    `json:"matchingId"`
	ConfirmationCode string    `json:"confirmationCode"`
	DownloadedAt     time.Time `json:"downloadedAt"`
}

// SaveESIMDownloadRecord replaces all fields together, including empty codes.
func (s *Store) SaveESIMDownloadRecord(ctx context.Context, record ESIMDownloadRecord) error {
	if s == nil || s.db == nil {
		return errors.New("download record storage is unavailable")
	}
	if record.ICCID == "" || record.DownloadedAt.IsZero() {
		return errors.New("missing download ICCID or timestamp")
	}
	err := query.New(s.db).SaveESIMDownloadRecord(ctx, query.SaveESIMDownloadRecordParams{
		Iccid:            record.ICCID,
		Name:             record.Name,
		Smdp:             record.SMDP,
		MatchingID:       record.MatchingID,
		ConfirmationCode: record.ConfirmationCode,
		DownloadedAt:     record.DownloadedAt.UnixNano(),
	})
	if err != nil {
		return fmt.Errorf("save eSIM download record: %w", err)
	}
	return nil
}

// ESIMDownloadRecord returns nil when this server has no record for the ICCID.
func (s *Store) ESIMDownloadRecord(ctx context.Context, iccid string) (*ESIMDownloadRecord, error) {
	row, err := query.New(s.db).GetESIMDownloadRecord(ctx, iccid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read eSIM download record: %w", err)
	}
	return &ESIMDownloadRecord{
		ICCID:            row.Iccid,
		Name:             row.Name,
		SMDP:             row.Smdp,
		MatchingID:       row.MatchingID,
		ConfirmationCode: row.ConfirmationCode,
		DownloadedAt:     time.Unix(0, row.DownloadedAt).UTC(),
	}, nil
}
