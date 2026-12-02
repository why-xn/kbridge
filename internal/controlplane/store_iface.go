package controlplane

import (
	"context"
	"time"
)

// Store defines the persistence interface for kbridge.
type Store interface {
	// Users
	CreateUser(ctx context.Context, user *User) error
	GetUserByID(ctx context.Context, id string) (*User, error)
	GetUserByEmail(ctx context.Context, email string) (*User, error)
	ListUsers(ctx context.Context) ([]*User, error)
	UpdateUser(ctx context.Context, user *User) error
	DeleteUser(ctx context.Context, id string) error

	// Clusters
	CreateCluster(ctx context.Context, cluster *Cluster) error
	GetClusterByID(ctx context.Context, id string) (*Cluster, error)
	GetClusterByName(ctx context.Context, name string) (*Cluster, error)
	ListClusters(ctx context.Context) ([]*Cluster, error)
	UpdateCluster(ctx context.Context, cluster *Cluster) error
	DeleteCluster(ctx context.Context, id string) error

	// User Tokens
	CreateUserToken(ctx context.Context, t *UserToken) error
	GetUserTokenByHash(ctx context.Context, hash string) (*UserToken, error)
	ListUserTokens(ctx context.Context, userID string) ([]*UserToken, error)
	RotateUserToken(ctx context.Context, t *UserToken, ends func([]*UserToken) map[string]time.Time) error
	RevokeUserTokens(ctx context.Context, userID string, at time.Time) error
	TouchUserToken(ctx context.Context, id string, usedAt time.Time) error

	// Connector Tokens
	CreateConnectorToken(ctx context.Context, token *ConnectorToken) error
	GetConnectorTokenByHash(ctx context.Context, tokenHash string) (*ConnectorToken, error)
	ListConnectorTokensByCluster(ctx context.Context, clusterID string) ([]*ConnectorToken, error)
	RevokeConnectorToken(ctx context.Context, id string) error
	TouchConnectorToken(ctx context.Context, id string, usedAt time.Time) error

	// Refresh Tokens
	CreateRefreshToken(ctx context.Context, rt *RefreshToken) error
	GetRefreshTokenByHash(ctx context.Context, tokenHash string) (*RefreshToken, error)
	DeleteRefreshToken(ctx context.Context, id string) error
	DeleteRefreshTokensByUser(ctx context.Context, userID string) error
	CleanupExpiredRefreshTokens(ctx context.Context) error

	// Grants
	CreateGrant(ctx context.Context, g *Grant) error
	GetGrant(ctx context.Context, id string) (*Grant, error)
	UpdateGrant(ctx context.Context, g *Grant) error
	ListGrants(ctx context.Context, f GrantFilter) ([]*Grant, error)

	// Audit Logs
	CreateAuditLog(ctx context.Context, log *AuditLog) error
	ListAuditLogs(ctx context.Context, filter AuditLogFilter) ([]*AuditLog, int, error)
	UserActivity(ctx context.Context, since time.Time) (map[string]UserActivity, error)
	CleanupOldAuditLogs(ctx context.Context, before time.Time) (int, error)

	// Lifecycle
	Migrate(ctx context.Context) error
	Close() error
}
