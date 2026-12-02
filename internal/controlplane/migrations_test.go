package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// auditColumns lists the column names of the audit_logs table.
func auditColumns(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info('audit_logs')`)
	if err != nil {
		t.Fatalf("read table info: %v", err)
	}
	defer rows.Close()

	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan column name: %v", err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate columns: %v", err)
	}
	return cols
}

func TestCreateSchema_AddsReasonToFreshDatabase(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	if err := createSchema(db); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	if !auditColumns(t, db)["reason"] {
		t.Error("audit_logs is missing the reason column")
	}
}

// TestCreateSchema_UpgradesExistingDatabase covers the path that matters on a
// live deployment: a database created before guardrails existed must gain the
// reason column, because CREATE TABLE IF NOT EXISTS alone would leave it behind.
func TestCreateSchema_UpgradesExistingDatabase(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	// The pre-guardrails audit_logs table.
	_, err = db.Exec(`CREATE TABLE audit_logs (
		id TEXT PRIMARY KEY, user_id TEXT, user_email TEXT NOT NULL,
		cluster_name TEXT NOT NULL, cluster_id TEXT, command TEXT NOT NULL,
		namespace TEXT, status TEXT NOT NULL, exit_code INTEGER,
		duration_ms INTEGER, error_message TEXT, client_ip TEXT,
		created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')))`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if auditColumns(t, db)["reason"] {
		t.Fatal("legacy table already has reason; the test is not exercising the upgrade")
	}

	if err := createSchema(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if !auditColumns(t, db)["reason"] {
		t.Error("upgrade did not add the reason column")
	}
}

func TestCreateSchema_IsIdempotent(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	for i := range 3 {
		if err := createSchema(db); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}
	if !auditColumns(t, db)["reason"] {
		t.Error("audit_logs is missing the reason column after repeated migration")
	}
}

func TestAuditLog_ReasonRoundTrips(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	user := &User{Email: "dev@x.com", Name: "Dev", PasswordHash: "h", IsActive: true}
	if err := store.CreateUser(ctx, user); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	entries := []*AuditLog{
		{UserID: user.ID, UserEmail: user.Email, ClusterName: "prod", Command: "delete pod p", Status: AuditStatusSuccess, Reason: "INC-4521 rollback"},
		{UserID: user.ID, UserEmail: user.Email, ClusterName: "prod", Command: "get pods", Status: AuditStatusSuccess},
	}
	for _, e := range entries {
		if err := store.CreateAuditLog(ctx, e); err != nil {
			t.Fatalf("create audit log: %v", err)
		}
	}

	logs, _, err := store.ListAuditLogs(ctx, AuditLogFilter{})
	if err != nil {
		t.Fatalf("list audit logs: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("entries = %d, want 2", len(logs))
	}

	byCommand := map[string]string{}
	for _, l := range logs {
		byCommand[l.Command] = l.Reason
	}
	if got := byCommand["delete pod p"]; got != "INC-4521 rollback" {
		t.Errorf("reason = %q, want the stored justification", got)
	}
	if got := byCommand["get pods"]; got != "" {
		t.Errorf("reason = %q, want empty for an entry written without one", got)
	}
}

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
