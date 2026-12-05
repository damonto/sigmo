package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/damonto/sigmo/internal/pkg/storage/query"
)

// migrateNotificationChannels retains the old keys as IDs so route selections
// and existing authentication policies survive the upgrade.
func migrateNotificationChannels(ctx context.Context, tx *sql.Tx) error {
	const scope, key = "global", "delivery.channels"
	q := query.New(tx)
	raw, err := q.AppStateValue(ctx, query.AppStateValueParams{Scope: scope, Key: key})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read delivery channels: %w", err)
	}

	names := map[string]string{
		"telegram": "Telegram", "bark": "Bark", "gotify": "Gotify", "sc3": "ServerChan³",
		"lark": "Lark", "wecom": "WeCom", "http": "HTTP Webhook", "email": "Email",
	}
	var channels map[string]map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &channels); err != nil {
		return fmt.Errorf("decode delivery channels: %w", err)
	}
	for id, config := range channels {
		if config == nil {
			config = make(map[string]json.RawMessage)
			channels[id] = config
		}
		name := names[id]
		if name == "" {
			name = id
		}
		// Encoding strings cannot fail.
		config["type"], _ = json.Marshal(id)
		config["name"], _ = json.Marshal(name)
		config["enabled"] = json.RawMessage("true")
	}
	data, err := json.Marshal(channels)
	if err != nil {
		return fmt.Errorf("encode delivery channels: %w", err)
	}
	if err := q.SaveAppState(ctx, query.SaveAppStateParams{
		Scope: scope, Key: key, ValueJSON: string(data), UpdatedAt: nowText(),
	}); err != nil {
		return fmt.Errorf("save delivery channels: %w", err)
	}
	return nil
}
