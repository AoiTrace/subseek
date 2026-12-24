package tgbot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const tgbotSchemaSQL = `
CREATE TABLE IF NOT EXISTS tgbot_config (
    id                    INTEGER PRIMARY KEY CHECK (id = 1),
    bot_enabled           INTEGER NOT NULL DEFAULT 0,
    bot_mode              TEXT NOT NULL DEFAULT 'webhook' CHECK (bot_mode IN ('webhook','polling')),
    bot_token_enc         TEXT NOT NULL DEFAULT '',
    webhook_secret_hash   TEXT NOT NULL DEFAULT '',
    webhook_secret_prefix TEXT NOT NULL DEFAULT '',
    webhook_url           TEXT NOT NULL DEFAULT '',
    mini_app_url          TEXT NOT NULL DEFAULT '',
    bot_username          TEXT NOT NULL DEFAULT '',
    broadcast_chat_id     TEXT NOT NULL DEFAULT '',
    reminder_enabled      INTEGER NOT NULL DEFAULT 0,
    reminder_days_json    TEXT NOT NULL DEFAULT '[7,3,1]',
    reminder_interval_sec INTEGER NOT NULL DEFAULT 300,
    poll_timeout_sec      INTEGER NOT NULL DEFAULT 25,
    updated_at            TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT OR IGNORE INTO tgbot_config (id) VALUES (1);

CREATE TABLE IF NOT EXISTS tgbot_bindings (
    tg_user_id    INTEGER PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    tg_username   TEXT NOT NULL DEFAULT '',
    tg_first_name TEXT NOT NULL DEFAULT '',
    bound_at      TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE IF NOT EXISTS tgbot_bind_tokens (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash   TEXT NOT NULL UNIQUE,
    token_prefix TEXT NOT NULL DEFAULT '',
    username     TEXT NOT NULL,
    expires_at   TEXT NOT NULL,
    used_at      TEXT,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_tgbot_bind_tokens_user ON tgbot_bind_tokens(username);
CREATE INDEX IF NOT EXISTS idx_tgbot_bind_tokens_exp ON tgbot_bind_tokens(expires_at);

CREATE TABLE IF NOT EXISTS tgbot_mini_app_sessions (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_hash TEXT NOT NULL UNIQUE,
    username     TEXT NOT NULL,
    tg_user_id   INTEGER NOT NULL DEFAULT 0,
    expires_at   TEXT NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_tgbot_sessions_exp ON tgbot_mini_app_sessions(expires_at);

CREATE TABLE IF NOT EXISTS tgbot_expiry_reminders (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    user_package_id     INTEGER NOT NULL,
    days_before         INTEGER NOT NULL,
    expires_at_snapshot TEXT NOT NULL,
    username            TEXT NOT NULL,
    tg_sent             INTEGER NOT NULL DEFAULT 0,
    tg_error            TEXT NOT NULL DEFAULT '',
    smtp_sent           INTEGER NOT NULL DEFAULT 0,
    smtp_error          TEXT NOT NULL DEFAULT '',
    sent_at             TEXT,
    UNIQUE(user_package_id, days_before, expires_at_snapshot)
);
CREATE INDEX IF NOT EXISTS idx_tgbot_reminders_user ON tgbot_expiry_reminders(username, id DESC);

CREATE TABLE IF NOT EXISTS tgbot_renewal_requests (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    username        TEXT NOT NULL,
    user_package_id INTEGER NOT NULL DEFAULT 0,
    package_name    TEXT NOT NULL DEFAULT '',
    requested_days  INTEGER NOT NULL DEFAULT 30,
    note            TEXT NOT NULL DEFAULT '',
    source          TEXT NOT NULL DEFAULT 'mini_app',
    status          TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
    redeem_code     TEXT NOT NULL DEFAULT '',
    admin_note      TEXT NOT NULL DEFAULT '',
    processed_by    TEXT NOT NULL DEFAULT '',
    processed_at    TEXT,
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_tgbot_renewals_status ON tgbot_renewal_requests(status, id DESC);
CREATE INDEX IF NOT EXISTS idx_tgbot_renewals_user ON tgbot_renewal_requests(username, id DESC);

CREATE TABLE IF NOT EXISTS announcements (
    id                      INTEGER PRIMARY KEY AUTOINCREMENT,
    title                   TEXT NOT NULL,
    content                 TEXT NOT NULL,
    scope                   TEXT NOT NULL DEFAULT 'all' CHECK (scope IN ('all','packages')),
    target_package_ids_json TEXT NOT NULL DEFAULT '[]',
    category                TEXT NOT NULL DEFAULT 'general' CHECK (category IN ('general','maintenance','gfw_blocked','gfw_recovered','promo')),
    pinned                  INTEGER NOT NULL DEFAULT 0,
    push_tg_bound_users     INTEGER NOT NULL DEFAULT 0,
    push_tg_channel_id      TEXT NOT NULL DEFAULT '',
    tg_pushed_count         INTEGER NOT NULL DEFAULT 0,
    created_by              TEXT NOT NULL DEFAULT '',
    published_at            TEXT NOT NULL DEFAULT (datetime('now')),
    created_at              TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at              TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_announcements_order ON announcements(pinned DESC, published_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS tgbot_update_offsets (
    id             INTEGER PRIMARY KEY CHECK (id = 1),
    last_update_id INTEGER NOT NULL DEFAULT 0,
    updated_at     TEXT NOT NULL DEFAULT (datetime('now'))
);
INSERT OR IGNORE INTO tgbot_update_offsets (id, last_update_id) VALUES (1, 0);
`

// EnsureSchema creates all tgbot and announcement tables idempotently.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("%w: db is required", ErrInvalidInput)
	}
	if _, err := db.ExecContext(ctx, tgbotSchemaSQL); err != nil {
		return fmt.Errorf("tgbot ensure schema: %w", err)
	}
	return nil
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func maskSecret(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	if len(token) <= 8 {
		return "****"
	}
	if idx := strings.IndexByte(token, ':'); idx > 0 && idx+4 < len(token) {
		return token[:idx+1] + token[idx+1:idx+3] + "****" + token[len(token)-2:]
	}
	return token[:4] + "****" + token[len(token)-2:]
}

func tokenPrefix(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) > 8 {
		return raw[:8]
	}
	return raw
}

func formatDBTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseDBTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func parseDBTimePtr(raw sql.NullString) *time.Time {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	t := parseDBTime(raw.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func normalizeReminderDays(days []int) []int {
	if len(days) == 0 {
		return []int{7, 3, 1}
	}
	seen := make(map[int]struct{}, len(days))
	out := make([]int, 0, len(days))
	for _, d := range days {
		if d <= 0 || d > 90 {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	if len(out) == 0 {
		return []int{7, 3, 1}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(out)))
	return out
}

func parseReminderDays(raw string) []int {
	var days []int
	if err := json.Unmarshal([]byte(raw), &days); err != nil {
		return []int{7, 3, 1}
	}
	return normalizeReminderDays(days)
}

func normalizePackageIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return []int64{}
	}
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func parsePackageIDs(raw string) []int64 {
	var ids []int64
	if strings.TrimSpace(raw) == "" {
		return []int64{}
	}
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return []int64{}
	}
	return normalizePackageIDs(ids)
}
