package speedbench

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const speedbenchSchemaSQL = `
CREATE TABLE IF NOT EXISTS speedbench_batches (
    id                TEXT PRIMARY KEY,
    source            TEXT NOT NULL DEFAULT 'master_local',
    tester_id         INTEGER NOT NULL DEFAULT 0,
    threads           INTEGER NOT NULL DEFAULT 8,
    packet_size_mb    INTEGER NOT NULL DEFAULT 4,
    duration_sec      INTEGER NOT NULL DEFAULT 8,
    latency_only      INTEGER NOT NULL DEFAULT 0,
    test_url          TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','completed','cancelled','failed')),
    total             INTEGER NOT NULL DEFAULT 0,
    completed         INTEGER NOT NULL DEFAULT 0,
    succeeded         INTEGER NOT NULL DEFAULT 0,
    failed            INTEGER NOT NULL DEFAULT 0,
    cancelled         INTEGER NOT NULL DEFAULT 0,
    current_node_id   INTEGER NOT NULL DEFAULT 0,
    current_node_name TEXT NOT NULL DEFAULT '',
    current_mbps      REAL NOT NULL DEFAULT 0,
    created_by        TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at        TEXT NOT NULL DEFAULT (datetime('now')),
    finished_at       TEXT
);

CREATE TABLE IF NOT EXISTS speedbench_batch_items (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    batch_id             TEXT NOT NULL REFERENCES speedbench_batches(id) ON DELETE CASCADE,
    node_id              INTEGER NOT NULL,
    node_name            TEXT NOT NULL DEFAULT '',
    seq                  INTEGER NOT NULL DEFAULT 0,
    status               TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','ok','failed','cancelled')),
    down_mbps            REAL NOT NULL DEFAULT 0,
    latency_ms           INTEGER NOT NULL DEFAULT -1,
    latency_samples_json TEXT NOT NULL DEFAULT '[]',
    bytes                INTEGER NOT NULL DEFAULT 0,
    duration_ms          INTEGER NOT NULL DEFAULT 0,
    egress_ip            TEXT NOT NULL DEFAULT '',
    egress_location      TEXT NOT NULL DEFAULT '',
    error                TEXT NOT NULL DEFAULT '',
    started_at           TEXT,
    finished_at          TEXT
);
CREATE INDEX IF NOT EXISTS idx_speedbench_items_batch ON speedbench_batch_items(batch_id, seq ASC);

CREATE TABLE IF NOT EXISTS speedbench_history (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    batch_id             TEXT NOT NULL DEFAULT '',
    node_id              INTEGER NOT NULL,
    node_name            TEXT NOT NULL DEFAULT '',
    source               TEXT NOT NULL DEFAULT 'master_local',
    tester_id            INTEGER NOT NULL DEFAULT 0,
    threads              INTEGER NOT NULL DEFAULT 8,
    packet_size_mb       INTEGER NOT NULL DEFAULT 4,
    duration_sec         INTEGER NOT NULL DEFAULT 8,
    latency_only         INTEGER NOT NULL DEFAULT 0,
    down_mbps            REAL NOT NULL DEFAULT 0,
    latency_ms           INTEGER NOT NULL DEFAULT -1,
    latency_samples_json TEXT NOT NULL DEFAULT '[]',
    bytes                INTEGER NOT NULL DEFAULT 0,
    duration_ms          INTEGER NOT NULL DEFAULT 0,
    egress_ip            TEXT NOT NULL DEFAULT '',
    egress_location      TEXT NOT NULL DEFAULT '',
    status               TEXT NOT NULL DEFAULT 'ok',
    error                TEXT NOT NULL DEFAULT '',
    tested_by            TEXT NOT NULL DEFAULT '',
    created_at           TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX IF NOT EXISTS idx_speedbench_history_node ON speedbench_history(node_id, id DESC);
`

// EnsureSchema creates all speedbench tables idempotently.
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("%w: db is required", ErrInvalidInput)
	}
	if _, err := db.ExecContext(ctx, speedbenchSchemaSQL); err != nil {
		return fmt.Errorf("speedbench ensure schema: %w", err)
	}
	return nil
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

func encodeSamples(samples []int64) string {
	if len(samples) == 0 {
		return "[]"
	}
	raw, err := json.Marshal(samples)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func decodeSamples(raw string) []int64 {
	var out []int64
	if strings.TrimSpace(raw) == "" {
		return []int64{}
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []int64{}
	}
	if out == nil {
		return []int64{}
	}
	return out
}
