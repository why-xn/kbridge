package controlplane

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
)

// Connector token authentication errors.
var (
	ErrInvalidConnectorToken = errors.New("invalid connector token")
	ErrRevokedConnectorToken = errors.New("connector token revoked")
	ErrExpiredConnectorToken = errors.New("connector token expired")
	ErrClusterMismatch       = errors.New("token not valid for requested cluster")
	// ErrConnectorTokenNotFound is returned when revoking an id no token has.
	ErrConnectorTokenNotFound = errors.New("connector token not found")
)

// ConnectorAuthenticator validates connector registration tokens against the persistent
// store and resolves the cluster a token is bound to.
type ConnectorAuthenticator struct {
	store  Store
	pepper string
}

// NewConnectorAuthenticator creates a ConnectorAuthenticator backed by the given store.
// pepper is the server-side secret used to HMAC tokens for lookup; it must match
// the pepper used when tokens were created.
func NewConnectorAuthenticator(store Store, pepper string) *ConnectorAuthenticator {
	return &ConnectorAuthenticator{store: store, pepper: pepper}
}

// hashConnectorToken derives the at-rest digest of a connector token as
// HMAC-SHA256(pepper, token). Using a keyed MAC instead of a bare hash means a
// stolen database alone cannot be used to verify guessed tokens — the attacker
// also needs the pepper, which lives in config, not the database.
func hashConnectorToken(pepper, token string) string {
	mac := hmac.New(sha256.New, []byte(pepper))
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

// Authenticate verifies a plaintext connector token and returns the cluster it is
// bound to and the token's id. requestedCluster, when non-empty, must match
// the token's cluster.
func (a *ConnectorAuthenticator) Authenticate(ctx context.Context, plaintext, requestedCluster string) (*Cluster, string, error) {
	token, err := a.store.GetConnectorTokenByHash(ctx, hashConnectorToken(a.pepper, plaintext))
	if err != nil {
		return nil, "", err
	}
	if token == nil {
		return nil, "", ErrInvalidConnectorToken
	}
	if token.IsRevoked {
		return nil, "", ErrRevokedConnectorToken
	}
	if token.ExpiresAt != nil && time.Now().After(*token.ExpiresAt) {
		return nil, "", ErrExpiredConnectorToken
	}

	cluster, err := a.store.GetClusterByID(ctx, token.ClusterID)
	if err != nil {
		return nil, "", err
	}
	if cluster == nil {
		return nil, "", ErrInvalidConnectorToken
	}
	if requestedCluster != "" && requestedCluster != cluster.Name {
		return nil, "", ErrClusterMismatch
	}

	// Record last use for staleness detection. Best-effort: a failed touch must
	// not deny an otherwise valid connector.
	_ = a.store.TouchConnectorToken(ctx, token.ID, time.Now().UTC())

	return cluster, token.ID, nil
}
