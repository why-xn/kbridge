package controlplane

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

const timeFormat = "2006-01-02T15:04:05Z"

// SQLiteStore implements Store using SQLite.
type SQLiteStore struct {
	db *sql.DB
}

// NewSQLiteStore opens a SQLite database and returns a store.
func NewSQLiteStore(path string) (*SQLiteStore, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Serialise all DB access through a single connection to prevent "database is
	// locked" errors under concurrent HTTP+gRPC writes on WAL-mode SQLite. Do not
	// raise this limit without migrating to PostgreSQL first.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA busy_timeout = 5000"); err != nil {
		return nil, fmt.Errorf("set busy timeout: %w", err)
	}
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		return nil, fmt.Errorf("enable foreign keys: %w", err)
	}
	if _, err := db.Exec("PRAGMA journal_mode = WAL"); err != nil {
		return nil, fmt.Errorf("set journal mode: %w", err)
	}
	return &SQLiteStore{db: db}, nil
}

// Migrate creates the schema.
func (s *SQLiteStore) Migrate(ctx context.Context) error {
	return createSchema(s.db)
}

// Close closes the database connection.
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func parseNullableTime(str *string) *time.Time {
	if str == nil || *str == "" {
		return nil
	}
	t, err := time.Parse(timeFormat, *str)
	if err != nil {
		return nil
	}
	return &t
}

func formatNullableTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(timeFormat)
	return &s
}

// --- Users ---

func (s *SQLiteStore) CreateUser(ctx context.Context, user *User) error {
	if user.ID == "" {
		user.ID = uuid.New().String()
	}
	if user.SignIn == "" {
		user.SignIn = SignInPassword
	}
	now := time.Now().UTC().Format(timeFormat)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (id, email, password_hash, name, is_active, is_admin, sign_in, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		user.ID, user.Email, user.PasswordHash, user.Name, user.IsActive, user.IsAdmin, user.SignIn, now, now,
	)
	if err != nil {
		return fmt.Errorf("create user: %w", err)
	}
	user.CreatedAt, _ = time.Parse(timeFormat, now)
	user.UpdatedAt = user.CreatedAt
	return nil
}

func (s *SQLiteStore) GetUserByID(ctx context.Context, id string) (*User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx,
		`SELECT id, email, password_hash, name, is_active, is_admin, sign_in, created_at, updated_at
		 FROM users WHERE id = ?`, id))
}

// GetUserByEmail ignores case. Rows from before emails were stored
// lower-cased may differ only by case; the exact spelling then wins.
func (s *SQLiteStore) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx,
		`SELECT id, email, password_hash, name, is_active, is_admin, sign_in, created_at, updated_at
		 FROM users WHERE email = ? COLLATE NOCASE ORDER BY email = ? DESC LIMIT 1`, email, email))
}

func (s *SQLiteStore) scanUser(row *sql.Row) (*User, error) {
	var u User
	var isActive, isAdmin int
	var createdAt, updatedAt string
	err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Name, &isActive, &isAdmin, &u.SignIn, &createdAt, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan user: %w", err)
	}
	u.IsActive = isActive != 0
	u.IsAdmin = isAdmin != 0
	u.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	u.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
	return &u, nil
}

func (s *SQLiteStore) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, email, password_hash, name, is_active, is_admin, sign_in, created_at, updated_at FROM users`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	return s.scanUsers(rows)
}

func (s *SQLiteStore) scanUsers(rows *sql.Rows) ([]*User, error) {
	var users []*User
	for rows.Next() {
		var u User
		var isActive, isAdmin int
		var createdAt, updatedAt string
		err := rows.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Name, &isActive, &isAdmin, &u.SignIn, &createdAt, &updatedAt)
		if err != nil {
			return nil, fmt.Errorf("scan user row: %w", err)
		}
		u.IsActive = isActive != 0
		u.IsAdmin = isAdmin != 0
		u.CreatedAt, _ = time.Parse(timeFormat, createdAt)
		u.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
		users = append(users, &u)
	}
	return users, rows.Err()
}

func (s *SQLiteStore) UpdateUser(ctx context.Context, user *User) error {
	now := time.Now().UTC().Format(timeFormat)
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET email = ?, name = ?, password_hash = ?, is_active = ?, is_admin = ?, updated_at = ? WHERE id = ?`,
		user.Email, user.Name, user.PasswordHash, user.IsActive, user.IsAdmin, now, user.ID,
	)
	if err != nil {
		return fmt.Errorf("update user: %w", err)
	}
	user.UpdatedAt, _ = time.Parse(timeFormat, now)
	return nil
}

func (s *SQLiteStore) DeleteUser(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	return nil
}

// --- Clusters ---

func (s *SQLiteStore) CreateCluster(ctx context.Context, cluster *Cluster) error {
	if cluster.ID == "" {
		cluster.ID = uuid.New().String()
	}
	now := time.Now().UTC().Format(timeFormat)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO clusters (id, name, status, connector_id, last_seen_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		cluster.ID, cluster.Name, cluster.Status, nilIfEmpty(cluster.ConnectorID),
		formatNullableTime(cluster.LastSeenAt), now, now,
	)
	if err != nil {
		return fmt.Errorf("create cluster: %w", err)
	}
	cluster.CreatedAt, _ = time.Parse(timeFormat, now)
	cluster.UpdatedAt = cluster.CreatedAt
	return nil
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *SQLiteStore) GetClusterByID(ctx context.Context, id string) (*Cluster, error) {
	return s.scanCluster(s.db.QueryRowContext(ctx,
		`SELECT id, name, status, connector_id, last_seen_at, created_at, updated_at
		 FROM clusters WHERE id = ?`, id))
}

func (s *SQLiteStore) GetClusterByName(ctx context.Context, name string) (*Cluster, error) {
	return s.scanCluster(s.db.QueryRowContext(ctx,
		`SELECT id, name, status, connector_id, last_seen_at, created_at, updated_at
		 FROM clusters WHERE name = ?`, name))
}

func (s *SQLiteStore) scanCluster(row *sql.Row) (*Cluster, error) {
	var c Cluster
	var connectorID, lastSeen *string
	var createdAt, updatedAt string
	err := row.Scan(&c.ID, &c.Name, &c.Status, &connectorID, &lastSeen, &createdAt, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan cluster: %w", err)
	}
	c.ConnectorID = derefStr(connectorID)
	c.LastSeenAt = parseNullableTime(lastSeen)
	c.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	c.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
	return &c, nil
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (s *SQLiteStore) ListClusters(ctx context.Context) ([]*Cluster, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, status, connector_id, last_seen_at, created_at, updated_at
		 FROM clusters`)
	if err != nil {
		return nil, fmt.Errorf("list clusters: %w", err)
	}
	defer rows.Close()

	var clusters []*Cluster
	for rows.Next() {
		var c Cluster
		var connectorID, lastSeen *string
		var createdAt, updatedAt string
		err := rows.Scan(&c.ID, &c.Name, &c.Status, &connectorID, &lastSeen, &createdAt, &updatedAt)
		if err != nil {
			return nil, fmt.Errorf("scan cluster row: %w", err)
		}
		c.ConnectorID = derefStr(connectorID)
		c.LastSeenAt = parseNullableTime(lastSeen)
		c.CreatedAt, _ = time.Parse(timeFormat, createdAt)
		c.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
		clusters = append(clusters, &c)
	}
	return clusters, rows.Err()
}

func (s *SQLiteStore) UpdateCluster(ctx context.Context, cluster *Cluster) error {
	now := time.Now().UTC().Format(timeFormat)
	_, err := s.db.ExecContext(ctx,
		`UPDATE clusters SET name = ?, status = ?, connector_id = ?, last_seen_at = ?, updated_at = ?
		 WHERE id = ?`,
		cluster.Name, cluster.Status, nilIfEmpty(cluster.ConnectorID),
		formatNullableTime(cluster.LastSeenAt), now, cluster.ID,
	)
	if err != nil {
		return fmt.Errorf("update cluster: %w", err)
	}
	cluster.UpdatedAt, _ = time.Parse(timeFormat, now)
	return nil
}

func (s *SQLiteStore) DeleteCluster(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM clusters WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete cluster: %w", err)
	}
	return nil
}

// --- Connector Tokens ---

func (s *SQLiteStore) CreateConnectorToken(ctx context.Context, token *ConnectorToken) error {
	if token.ID == "" {
		token.ID = uuid.New().String()
	}
	now := time.Now().UTC().Format(timeFormat)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO connector_tokens (id, cluster_id, token_hash, token_prefix, description, is_revoked, last_used_at, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		token.ID, token.ClusterID, token.TokenHash, token.TokenPrefix,
		nilIfEmpty(token.Description), token.IsRevoked,
		formatNullableTime(token.LastUsedAt), formatNullableTime(token.ExpiresAt), now,
	)
	if err != nil {
		return fmt.Errorf("create connector token: %w", err)
	}
	token.CreatedAt, _ = time.Parse(timeFormat, now)
	return nil
}

func (s *SQLiteStore) GetConnectorTokenByHash(ctx context.Context, tokenHash string) (*ConnectorToken, error) {
	var t ConnectorToken
	var isRevoked int
	var desc, lastUsed, expiresAt *string
	var createdAt string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, cluster_id, token_hash, token_prefix, description, is_revoked, last_used_at, expires_at, created_at
		 FROM connector_tokens WHERE token_hash = ?`, tokenHash,
	).Scan(&t.ID, &t.ClusterID, &t.TokenHash, &t.TokenPrefix, &desc,
		&isRevoked, &lastUsed, &expiresAt, &createdAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get connector token: %w", err)
	}
	t.Description = derefStr(desc)
	t.IsRevoked = isRevoked != 0
	t.LastUsedAt = parseNullableTime(lastUsed)
	t.ExpiresAt = parseNullableTime(expiresAt)
	t.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	return &t, nil
}

func (s *SQLiteStore) ListConnectorTokensByCluster(ctx context.Context, clusterID string) ([]*ConnectorToken, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, cluster_id, token_hash, token_prefix, description, is_revoked, last_used_at, expires_at, created_at
		 FROM connector_tokens WHERE cluster_id = ?`, clusterID)
	if err != nil {
		return nil, fmt.Errorf("list connector tokens: %w", err)
	}
	defer rows.Close()

	var tokens []*ConnectorToken
	for rows.Next() {
		var t ConnectorToken
		var isRevoked int
		var desc, lastUsed, expiresAt *string
		var createdAt string
		err := rows.Scan(&t.ID, &t.ClusterID, &t.TokenHash, &t.TokenPrefix, &desc,
			&isRevoked, &lastUsed, &expiresAt, &createdAt)
		if err != nil {
			return nil, fmt.Errorf("scan connector token row: %w", err)
		}
		t.Description = derefStr(desc)
		t.IsRevoked = isRevoked != 0
		t.LastUsedAt = parseNullableTime(lastUsed)
		t.ExpiresAt = parseNullableTime(expiresAt)
		t.CreatedAt, _ = time.Parse(timeFormat, createdAt)
		tokens = append(tokens, &t)
	}
	return tokens, rows.Err()
}

// RevokeConnectorToken marks a token revoked; revoking it again is not an error.
// It returns ErrConnectorTokenNotFound when no token has the id.
func (s *SQLiteStore) RevokeConnectorToken(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE connector_tokens SET is_revoked = 1 WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("revoke connector token: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("revoke connector token: %w", err)
	}
	if n == 0 {
		return ErrConnectorTokenNotFound
	}
	return nil
}

func (s *SQLiteStore) TouchConnectorToken(ctx context.Context, id string, usedAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE connector_tokens SET last_used_at = ? WHERE id = ?`,
		usedAt.UTC().Format(timeFormat), id)
	if err != nil {
		return fmt.Errorf("touch connector token: %w", err)
	}
	return nil
}

// --- User Tokens ---

const userTokenCols = `id, user_id, token_hash, token_prefix, expires_at, created_at, last_used_at, revoked_at`

func (s *SQLiteStore) CreateUserToken(ctx context.Context, t *UserToken) error {
	return insertUserToken(ctx, s.db, t)
}

// sqlConn is what a statement needs: the database or one connection of it.
type sqlConn interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func insertUserToken(ctx context.Context, c sqlConn, t *UserToken) error {
	if t.ID == "" {
		t.ID = uuid.New().String()
	}
	now := time.Now().UTC().Format(timeFormat)
	_, err := c.ExecContext(ctx,
		`INSERT INTO user_tokens (`+userTokenCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.UserID, t.TokenHash, t.TokenPrefix, t.ExpiresAt.UTC().Format(timeFormat), now,
		formatNullableTime(t.LastUsedAt), formatNullableTime(t.RevokedAt),
	)
	if err != nil {
		return fmt.Errorf("create user token: %w", err)
	}
	t.CreatedAt, _ = time.Parse(timeFormat, now)
	return nil
}

// RotateUserToken lists the user's tokens, inserts t and applies the expiries
// ends returns for the listed ones, all in one BEGIN IMMEDIATE transaction, so
// a failure changes nothing and concurrent rotations run one after the other.
func (s *SQLiteStore) RotateUserToken(ctx context.Context, t *UserToken, ends func([]*UserToken) map[string]time.Time) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("rotate user token: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("rotate user token: %w", err)
	}
	if err := rotateUserToken(ctx, conn, t, ends); err != nil {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		return fmt.Errorf("rotate user token: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		return fmt.Errorf("rotate user token: %w", err)
	}
	return nil
}

func rotateUserToken(ctx context.Context, c sqlConn, t *UserToken, ends func([]*UserToken) map[string]time.Time) error {
	existing, err := listUserTokens(ctx, c, t.UserID)
	if err != nil {
		return err
	}
	if err := insertUserToken(ctx, c, t); err != nil {
		return err
	}
	for id, at := range ends(existing) {
		if err := setUserTokenExpiry(ctx, c, id, at); err != nil {
			return err
		}
	}
	return nil
}

func scanUserToken(r rowScanner) (*UserToken, error) {
	var t UserToken
	var expiresAt, createdAt string
	var lastUsed, revoked *string
	if err := r.Scan(&t.ID, &t.UserID, &t.TokenHash, &t.TokenPrefix, &expiresAt, &createdAt, &lastUsed, &revoked); err != nil {
		return nil, err
	}
	t.ExpiresAt, _ = time.Parse(timeFormat, expiresAt)
	t.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	t.LastUsedAt = parseNullableTime(lastUsed)
	t.RevokedAt = parseNullableTime(revoked)
	return &t, nil
}

func (s *SQLiteStore) GetUserTokenByHash(ctx context.Context, hash string) (*UserToken, error) {
	t, err := scanUserToken(s.db.QueryRowContext(ctx,
		`SELECT `+userTokenCols+` FROM user_tokens WHERE token_hash = ?`, hash))
	if err == sql.ErrNoRows {
		return nil, ErrUserTokenNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get user token: %w", err)
	}
	return t, nil
}

// ListUserTokens returns the user's tokens, newest first.
func (s *SQLiteStore) ListUserTokens(ctx context.Context, userID string) ([]*UserToken, error) {
	return listUserTokens(ctx, s.db, userID)
}

func listUserTokens(ctx context.Context, c sqlConn, userID string) ([]*UserToken, error) {
	rows, err := c.QueryContext(ctx,
		`SELECT `+userTokenCols+` FROM user_tokens WHERE user_id = ? ORDER BY created_at DESC, rowid DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list user tokens: %w", err)
	}
	defer rows.Close()
	var tokens []*UserToken
	for rows.Next() {
		t, err := scanUserToken(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user token row: %w", err)
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

func setUserTokenExpiry(ctx context.Context, c sqlConn, id string, at time.Time) error {
	_, err := c.ExecContext(ctx,
		`UPDATE user_tokens SET expires_at = ? WHERE id = ?`, at.UTC().Format(timeFormat), id)
	if err != nil {
		return fmt.Errorf("set user token expiry: %w", err)
	}
	return nil
}

// RevokeUserTokens revokes every token of the user that is not already revoked.
func (s *SQLiteStore) RevokeUserTokens(ctx context.Context, userID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE user_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		at.UTC().Format(timeFormat), userID)
	if err != nil {
		return fmt.Errorf("revoke user tokens: %w", err)
	}
	return nil
}

func (s *SQLiteStore) TouchUserToken(ctx context.Context, id string, usedAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE user_tokens SET last_used_at = ? WHERE id = ?`, usedAt.UTC().Format(timeFormat), id)
	if err != nil {
		return fmt.Errorf("touch user token: %w", err)
	}
	return nil
}

// --- Refresh Tokens ---

func (s *SQLiteStore) CreateRefreshToken(ctx context.Context, rt *RefreshToken) error {
	if rt.ID == "" {
		rt.ID = uuid.New().String()
	}
	now := time.Now().UTC().Format(timeFormat)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		rt.ID, rt.UserID, rt.TokenHash, rt.ExpiresAt.UTC().Format(timeFormat), now,
	)
	if err != nil {
		return fmt.Errorf("create refresh token: %w", err)
	}
	rt.CreatedAt, _ = time.Parse(timeFormat, now)
	return nil
}

func (s *SQLiteStore) GetRefreshTokenByHash(ctx context.Context, tokenHash string) (*RefreshToken, error) {
	var rt RefreshToken
	var expiresAt, createdAt string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, token_hash, expires_at, created_at
		 FROM refresh_tokens WHERE token_hash = ?`, tokenHash,
	).Scan(&rt.ID, &rt.UserID, &rt.TokenHash, &expiresAt, &createdAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get refresh token: %w", err)
	}
	rt.ExpiresAt, _ = time.Parse(timeFormat, expiresAt)
	rt.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	return &rt, nil
}

func (s *SQLiteStore) DeleteRefreshToken(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM refresh_tokens WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete refresh token: %w", err)
	}
	return nil
}

func (s *SQLiteStore) DeleteRefreshTokensByUser(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM refresh_tokens WHERE user_id = ?`, userID)
	if err != nil {
		return fmt.Errorf("delete refresh tokens by user: %w", err)
	}
	return nil
}

func (s *SQLiteStore) CleanupExpiredRefreshTokens(ctx context.Context) error {
	now := time.Now().UTC().Format(timeFormat)
	_, err := s.db.ExecContext(ctx, `DELETE FROM refresh_tokens WHERE expires_at < ?`, now)
	if err != nil {
		return fmt.Errorf("cleanup expired refresh tokens: %w", err)
	}
	return nil
}

// --- Audit Logs ---

func (s *SQLiteStore) CreateAuditLog(ctx context.Context, log *AuditLog) error {
	if log.ID == "" {
		log.ID = uuid.New().String()
	}
	now := time.Now().UTC().Format(timeFormat)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_logs (id, user_id, user_email, cluster_name, cluster_id, command, namespace, status, exit_code, duration_ms, error_message, client_ip, reason, grant_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		log.ID, nilIfEmpty(log.UserID), log.UserEmail, log.ClusterName,
		nilIfEmpty(log.ClusterID), log.Command, nilIfEmpty(log.Namespace),
		log.Status, log.ExitCode, log.DurationMs,
		nilIfEmpty(log.ErrorMessage), nilIfEmpty(log.ClientIP),
		nilIfEmpty(log.Reason), nilIfEmpty(log.GrantID), now,
	)
	if err != nil {
		return fmt.Errorf("create audit log: %w", err)
	}
	log.CreatedAt, _ = time.Parse(timeFormat, now)
	return nil
}

func (s *SQLiteStore) ListAuditLogs(ctx context.Context, filter AuditLogFilter) ([]*AuditLog, int, error) {
	where, args := buildAuditFilter(filter)

	// Count total
	countQuery := "SELECT COUNT(*) FROM audit_logs" + where
	var total int
	if err := s.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count audit logs: %w", err)
	}

	// Fetch page
	query := `SELECT id, user_id, user_email, cluster_name, cluster_id, command, namespace, status, exit_code, duration_ms, error_message, client_ip, reason, grant_id, created_at
		 FROM audit_logs` + where + ` ORDER BY created_at DESC`
	pageArgs := append([]any{}, args...)
	if filter.PerPage > 0 {
		query += " LIMIT ? OFFSET ?"
		offset := 0
		if filter.Page > 1 {
			offset = (filter.Page - 1) * filter.PerPage
		}
		pageArgs = append(pageArgs, filter.PerPage, offset)
	}

	rows, err := s.db.QueryContext(ctx, query, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list audit logs: %w", err)
	}
	defer rows.Close()

	var logs []*AuditLog
	for rows.Next() {
		log, err := scanAuditRow(rows)
		if err != nil {
			return nil, 0, err
		}
		logs = append(logs, log)
	}
	return logs, total, rows.Err()
}

// maxCommandFilterLen bounds the LIKE pattern a caller can make the database scan with.
const maxCommandFilterLen = 200

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func buildAuditFilter(f AuditLogFilter) (string, []any) {
	var clauses []string
	var args []any
	if f.UserEmail != "" {
		clauses = append(clauses, "user_email = ? COLLATE NOCASE")
		args = append(args, f.UserEmail)
	}
	if f.ClusterName != "" {
		clauses = append(clauses, "cluster_name = ?")
		args = append(args, f.ClusterName)
	}
	if f.Status != "" {
		clauses = append(clauses, "status = ?")
		args = append(args, f.Status)
	}
	if f.GrantID != "" {
		clauses = append(clauses, "grant_id = ?")
		args = append(args, f.GrantID)
	}
	if f.Namespace != "" {
		clauses = append(clauses, "namespace = ? COLLATE NOCASE")
		args = append(args, f.Namespace)
	}
	if f.Command != "" {
		clauses = append(clauses, `command LIKE ? ESCAPE '\' COLLATE NOCASE`)
		args = append(args, "%"+likeEscaper.Replace(truncateRunes(f.Command, maxCommandFilterLen))+"%")
	}
	if f.From != nil {
		clauses = append(clauses, "created_at >= ?")
		args = append(args, f.From.UTC().Format(timeFormat))
	}
	if f.To != nil {
		clauses = append(clauses, "created_at <= ?")
		args = append(args, f.To.UTC().Format(timeFormat))
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func scanAuditRow(rows *sql.Rows) (*AuditLog, error) {
	var l AuditLog
	var userID, clusterID, ns, errMsg, clientIP, reason, grantID *string
	var createdAt string
	err := rows.Scan(&l.ID, &userID, &l.UserEmail, &l.ClusterName, &clusterID,
		&l.Command, &ns, &l.Status, &l.ExitCode, &l.DurationMs,
		&errMsg, &clientIP, &reason, &grantID, &createdAt)
	if err != nil {
		return nil, fmt.Errorf("scan audit log: %w", err)
	}
	l.UserID = derefStr(userID)
	l.ClusterID = derefStr(clusterID)
	l.Namespace = derefStr(ns)
	l.ErrorMessage = derefStr(errMsg)
	l.ClientIP = derefStr(clientIP)
	l.Reason = derefStr(reason)
	l.GrantID = derefStr(grantID)
	l.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	return &l, nil
}

func (s *SQLiteStore) CleanupOldAuditLogs(ctx context.Context, before time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM audit_logs WHERE created_at < ?`, before.UTC().Format(timeFormat))
	if err != nil {
		return 0, fmt.Errorf("cleanup old audit logs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected: %w", err)
	}
	return int(n), nil
}

// UserActivity is a user's latest audit entry plus their recent denials.
type UserActivity struct {
	LastCommand   string
	LastCluster   string
	LastCommandAt time.Time
	DeniedSince   int // denied entries at or after since
}

const userActivityQuery = `SELECT a.user_email, a.command, a.cluster_name, a.created_at, d.denied
	 FROM audit_logs a
	 JOIN (SELECT user_email, MAX(created_at) AS m,
	              SUM(status = 'denied' AND created_at >= ?) AS denied
	       FROM audit_logs GROUP BY user_email) d
	   ON a.user_email = d.user_email AND a.created_at = d.m`

func (s *SQLiteStore) UserActivity(ctx context.Context, since time.Time) (map[string]UserActivity, error) {
	rows, err := s.db.QueryContext(ctx, userActivityQuery, since.UTC().Format(timeFormat))
	if err != nil {
		return nil, fmt.Errorf("query user activity: %w", err)
	}
	defer rows.Close()
	out := map[string]UserActivity{}
	for rows.Next() {
		var email, at string
		var u UserActivity
		if err := rows.Scan(&email, &u.LastCommand, &u.LastCluster, &at, &u.DeniedSince); err != nil {
			return nil, fmt.Errorf("scan user activity: %w", err)
		}
		u.LastCommandAt, _ = time.Parse(timeFormat, at)
		out[email] = u
	}
	return out, rows.Err()
}
