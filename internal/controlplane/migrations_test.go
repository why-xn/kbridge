package controlplane

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// v031SchemaSQL is how v0.3.1 created the two tables the connector rename
// touches. Lines marked pre-rename keep their names through the rename script.
const v031SchemaSQL = `
CREATE TABLE clusters (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    status       TEXT NOT NULL DEFAULT 'disconnected',
    agent_id     TEXT, -- pre-rename
    last_seen_at TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE TABLE agent_tokens ( -- pre-rename
    id           TEXT PRIMARY KEY,
    cluster_id   TEXT NOT NULL REFERENCES clusters(id) ON DELETE CASCADE,
    token_hash   TEXT NOT NULL,
    token_prefix TEXT NOT NULL,
    description  TEXT,
    is_revoked   INTEGER NOT NULL DEFAULT 0,
    last_used_at TEXT,
    expires_at   TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX idx_agent_tokens_cluster_id ON agent_tokens(cluster_id); -- pre-rename
CREATE INDEX idx_agent_tokens_token_hash ON agent_tokens(token_hash); -- pre-rename
`

const v031Token = "kbat_0123456789abcdef0123456789abcdef"

// newV031Store opens a database as v0.3.1 left it: one cluster and one
// connector token minted with the old kbat_ prefix.
func newV031Store(t *testing.T) *SQLiteStore {
	t.Helper()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "v031.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	if _, err := store.db.Exec(v031SchemaSQL); err != nil {
		t.Fatalf("create v0.3.1 schema: %v", err)
	}
	if _, err := store.db.Exec(`INSERT INTO clusters (id, name, status, agent_id) VALUES ('c1', 'prod', 'connected', 'conn-1')`); err != nil { // pre-rename
		t.Fatalf("seed cluster: %v", err)
	}
	if _, err := store.db.Exec(`INSERT INTO agent_tokens (id, cluster_id, token_hash, token_prefix) VALUES ('t1', 'c1', ?, 'kbat_')`, // pre-rename
		hashConnectorToken(testPepper, v031Token)); err != nil {
		t.Fatalf("seed token: %v", err)
	}
	return store
}

func TestMigrateRenamesAgentTokens(t *testing.T) { // pre-rename
	ctx := context.Background()
	store := newV031Store(t)
	for i := 0; i < 2; i++ { // a second start must be a no-op
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate (start %d): %v", i+1, err)
		}
	}
	tests := []struct {
		name  string
		query string
		want  int
	}{
		{"old table is gone", `SELECT COUNT(*) FROM sqlite_master WHERE name = 'agent_tokens'`, 0},             // pre-rename
		{"old indexes are gone", `SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'idx_agent_tokens_%'`, 0}, // pre-rename
		{"one connector_tokens table", `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'connector_tokens'`, 1},
		{"its rows are kept", `SELECT COUNT(*) FROM connector_tokens WHERE id = 't1'`, 1},
		{"its new indexes exist", `SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'idx_connector_tokens_%'`, 2},
		{"cluster keeps its connector id", `SELECT COUNT(*) FROM clusters WHERE connector_id = 'conn-1'`, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got int
			if err := store.db.QueryRowContext(ctx, tt.query).Scan(&got); err != nil {
				t.Fatalf("query: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
	t.Run("old token still connects its cluster", func(t *testing.T) {
		cluster, id, err := NewConnectorAuthenticator(store, testPepper).Authenticate(ctx, v031Token, "prod")
		if err != nil || id != "t1" || cluster.ConnectorID != "conn-1" {
			t.Fatalf("Authenticate = %v, %q, %v; want cluster prod, t1, nil", cluster, id, err)
		}
	})
	t.Run("old token is still refused as a user token", func(t *testing.T) {
		if _, err := NewUserTokens(store, testPepper).Authenticate(ctx, v031Token); !errors.Is(err, ErrConnectorTokenAsUser) {
			t.Fatalf("err = %v, want ErrConnectorTokenAsUser", err)
		}
	})
}
