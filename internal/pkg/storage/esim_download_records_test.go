package storage

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestDownloadRecordsSurviveUpgradeDeletionAndRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "sigmo.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := newMigrationProvider(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}
	before, err := store.MessagesState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER reject_archive_migration BEFORE INSERT ON goose_db_version
		WHEN NEW.version_id = 16 BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err == nil {
		t.Fatal("expected migration failure")
	}
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = 'esim_download_records'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("tables after rollback = %d, %v", tables, err)
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER reject_archive_migration`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := store.MessagesState(ctx)
	if err != nil || before != after {
		t.Fatalf("previous message state changed: %v", err)
	}
	first := ESIMDownloadRecord{
		ICCID: "8986000000000000001", Name: "First trip", SMDP: "first.example",
		MatchingID: "0001", ConfirmationCode: "0002", DownloadedAt: time.Unix(1, 0).UTC(),
	}
	if record, err := store.ESIMDownloadRecord(ctx, first.ICCID); err != nil || record != nil {
		t.Fatalf("expected missing download record after upgrade, got %+v, %v", record, err)
	}
	second := first
	second.ICCID = "8986000000000000002"
	second.DownloadedAt = first.DownloadedAt.Add(time.Second)
	replacement := ESIMDownloadRecord{
		ICCID: first.ICCID, SMDP: "next.example", DownloadedAt: second.DownloadedAt.Add(time.Second),
	}
	for _, record := range []ESIMDownloadRecord{first, second, replacement, first} {
		if err := store.SaveESIMDownloadRecord(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordSIMProfile(ctx, SIMProfile{Kind: "esim", ProfileID: first.ICCID, ModemID: "modem", SEID: "default"}); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmESIMProfileDeletion(ctx, first.ICCID, "modem", "default"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, want := range []ESIMDownloadRecord{replacement, second} {
		record, err := store.ESIMDownloadRecord(ctx, want.ICCID)
		if err != nil || record == nil || *record != want {
			t.Errorf("incorrect download record for %s after restart: %v", want.ICCID, err)
		}
	}
}
