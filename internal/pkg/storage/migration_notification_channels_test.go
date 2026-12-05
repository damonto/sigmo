package storage

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestNotificationChannelMigrationPreservesRoutesAndRetries(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "migration.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	provider, err := newMigrationProvider(db)
	if err != nil {
		t.Fatal(err)
	}
	// Starting before authentication migration also exercises the legacy enable flag.
	if _, err := provider.UpTo(ctx, 4); err != nil {
		t.Fatal(err)
	}
	initial := map[string]json.RawMessage{
		"auth.settings":         json.RawMessage(`{"otpRequired":true,"authProviders":["telegram"],"tokenValidityDays":30}`),
		"notification.channels": json.RawMessage(`{"telegram":{"botToken":"preserve-me","recipients":["42"],"enabled":false},"http":{"endpoint":"https://example.test/notify"}}`),
	}
	if err := s.PutBatch(ctx, "global", initial); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	read := func(key string) string {
		t.Helper()
		var data json.RawMessage
		if err := s.Get(ctx, "global", key, &data); err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	oldChannels := read("delivery.channels")
	oldAuth, oldRoutes := read("auth.settings"), read("notification.settings")
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER reject_channel_migration BEFORE INSERT ON goose_db_version
		WHEN NEW.version_id = 15 BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err == nil || read("delivery.channels") != oldChannels {
		t.Fatal("failed migration did not roll back the channel records")
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER reject_channel_migration`); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var channels map[string]struct {
		Type       string
		Name       string
		Enabled    bool
		BotToken   string
		Recipients []string
		Endpoint   string
	}
	migrated := read("delivery.channels")
	if err := json.Unmarshal([]byte(migrated), &channels); err != nil {
		t.Fatal(err)
	}
	telegram, webhook := channels["telegram"], channels["http"]
	if telegram.Type != "telegram" || telegram.Name != "Telegram" || !telegram.Enabled ||
		telegram.BotToken != "preserve-me" || len(telegram.Recipients) != 1 || telegram.Recipients[0] != "42" ||
		webhook.Type != "http" || !webhook.Enabled || webhook.Endpoint != "https://example.test/notify" ||
		read("auth.settings") != oldAuth || read("notification.settings") != oldRoutes {
		t.Fatal("upgrade changed existing configurations or route selections")
	}
	if err := s.Migrate(ctx); err != nil || read("delivery.channels") != migrated {
		t.Fatalf("restart changed migrated channels: %v", err)
	}
}
