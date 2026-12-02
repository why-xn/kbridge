package controlplane

import (
	"database/sql"
	"fmt"
	"strings"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS users (
    id            TEXT PRIMARY KEY,
    email         TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    name          TEXT NOT NULL,
    is_active     INTEGER NOT NULL DEFAULT 1,
    is_admin      INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email ON users(email);

CREATE TABLE IF NOT EXISTS clusters (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    status       TEXT NOT NULL DEFAULT 'disconnected',
    connector_id     TEXT,
    last_seen_at TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_clusters_name ON clusters(name);
CREATE INDEX IF NOT EXISTS idx_clusters_status ON clusters(status);

CREATE TABLE IF NOT EXISTS connector_tokens (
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
CREATE INDEX IF NOT EXISTS idx_connector_tokens_cluster_id ON connector_tokens(cluster_id);
CREATE INDEX IF NOT EXISTS idx_connector_tokens_token_hash ON connector_tokens(token_hash);

CREATE TABLE IF NOT EXISTS user_tokens (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL,
    token_hash   TEXT NOT NULL,
    token_prefix TEXT NOT NULL,
    expires_at   TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    last_used_at TEXT,
    revoked_at   TEXT,
    FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_user_tokens_user_id ON user_tokens(user_id);
CREATE INDEX IF NOT EXISTS idx_user_tokens_token_hash ON user_tokens(token_hash);

CREATE TABLE IF NOT EXISTS audit_logs (
    id            TEXT PRIMARY KEY,
    user_id       TEXT REFERENCES users(id) ON DELETE SET NULL,
    user_email    TEXT NOT NULL,
    cluster_name  TEXT NOT NULL,
    cluster_id    TEXT REFERENCES clusters(id) ON DELETE SET NULL,
    command       TEXT NOT NULL,
    namespace     TEXT,
    status        TEXT NOT NULL,
    exit_code     INTEGER,
    duration_ms   INTEGER,
    error_message TEXT,
    client_ip     TEXT,
    reason        TEXT,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_audit_logs_user_id ON audit_logs(user_id);
CREATE INDEX IF NOT EXISTS idx_audit_logs_cluster_id ON audit_logs(cluster_id);
CREATE INDEX IF NOT EXISTS idx_audit_logs_created_at ON audit_logs(created_at);
CREATE INDEX IF NOT EXISTS idx_audit_logs_user_email ON audit_logs(user_email);

CREATE TABLE IF NOT EXISTS grants (
    id            TEXT PRIMARY KEY,
    subject       TEXT NOT NULL,
    user_id       TEXT REFERENCES users(id) ON DELETE SET NULL,
    cluster_name  TEXT NOT NULL,
    namespace     TEXT,
    status        TEXT NOT NULL,
    reason        TEXT NOT NULL,
    duration_ns   INTEGER NOT NULL,
    requested_at  TEXT NOT NULL,
    decided_at    TEXT,
    decided_by    TEXT,
    decision_note TEXT,
    expires_at    TEXT
);
CREATE INDEX IF NOT EXISTS idx_grants_subject ON grants(subject);
CREATE INDEX IF NOT EXISTS idx_grants_status ON grants(status);
CREATE INDEX IF NOT EXISTS idx_grants_expires_at ON grants(expires_at);

CREATE TABLE IF NOT EXISTS refresh_tokens (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_refresh_tokens_user_id ON refresh_tokens(user_id);
CREATE INDEX IF NOT EXISTS idx_refresh_tokens_token_hash ON refresh_tokens(token_hash);
`

// addedColumns are columns introduced after the initial schema. CREATE TABLE
// covers fresh databases; these ALTERs bring existing ones forward.
var addedColumns = []struct{ table, column, definition string }{
	{"users", "is_admin", "INTEGER NOT NULL DEFAULT 0"},
	{"audit_logs", "reason", "TEXT"},
	{"audit_logs", "grant_id", "TEXT"},
}

func createSchema(db *sql.DB) error {
	// Before schemaSQL, or a v0.3.1 database gains an empty second token table.
	if err := migrateConnectorRename(db); err != nil {
		return err
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	for _, c := range addedColumns {
		if err := addColumn(db, c.table, c.column, c.definition); err != nil {
			return err
		}
	}
	if err := addSignInColumn(db); err != nil {
		return err
	}
	// Drop obsolete tables if they exist (no-op on fresh DBs).
	for _, tbl := range []string{"user_roles", "permissions", "roles"} {
		if _, err := db.Exec("DROP TABLE IF EXISTS " + tbl); err != nil {
			return fmt.Errorf("drop table %s: %w", tbl, err)
		}
	}
	return nil
}

// addColumn adds a column, treating "already there" as success so the migration
// is idempotent across both fresh and existing databases.
func addColumn(db *sql.DB, table, column, definition string) error {
	stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition)
	if _, err := db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return fmt.Errorf("add %s.%s column: %w", table, column, err)
	}
	return nil
}

func addSignInColumn(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE users ADD COLUMN sign_in TEXT NOT NULL DEFAULT 'password'`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return fmt.Errorf("add sign_in column: %w", err)
	}
	return nil
}

// migrateConnectorRename carries a v0.3.1 database over the rename of the
// in-cluster component to connector, keeping its tokens and cluster rows.
// Lines marked pre-rename keep the old names through the rename script.
func migrateConnectorRename(db *sql.DB) error {
	if err := renameConnectorTokensTable(db); err != nil {
		return err
	}
	return renameConnectorIDColumn(db)
}

// renameConnectorTokensTable renames the old table only while the new one does
// not exist, so a database never holds both.
func renameConnectorTokensTable(db *sql.DB) error {
	oldTable, err := countRows(db, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'agent_tokens'`) // pre-rename
	if err != nil {
		return err
	}
	newTable, err := countRows(db, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'connector_tokens'`)
	if err != nil || oldTable == 0 || newTable == 1 {
		return err
	}
	// schemaSQL recreates the indexes under their new names.
	return execAll(db, "rename connector token table",
		`ALTER TABLE agent_tokens RENAME TO connector_tokens`, // pre-rename
		`DROP INDEX IF EXISTS idx_agent_tokens_cluster_id`,    // pre-rename
		`DROP INDEX IF EXISTS idx_agent_tokens_token_hash`)    // pre-rename
}

func renameConnectorIDColumn(db *sql.DB) error {
	oldColumn, err := countRows(db, `SELECT COUNT(*) FROM pragma_table_info('clusters') WHERE name = 'agent_id'`) // pre-rename
	if err != nil || oldColumn == 0 {
		return err
	}
	return execAll(db, "rename connector id column",
		`ALTER TABLE clusters RENAME COLUMN agent_id TO connector_id`) // pre-rename
}

func countRows(db *sql.DB, query string) (int, error) {
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		return 0, fmt.Errorf("inspect schema: %w", err)
	}
	return n, nil
}

func execAll(db *sql.DB, what string, stmts ...string) error {
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
	}
	return nil
}
