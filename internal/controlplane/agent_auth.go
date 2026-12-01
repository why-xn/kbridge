package controlplane

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
)

// Agent token authentication errors.
var (
	ErrInvalidAgentToken = errors.New("invalid agent token")
	ErrRevokedAgentToken = errors.New("agent token revoked")
	ErrExpiredAgentToken = errors.New("agent token expired")
	ErrClusterMismatch   = errors.New("token not valid for requested cluster")
	// ErrAgentTokenNotFound is returned when revoking an id no token has.
	ErrAgentTokenNotFound = errors.New("agent token not found")
	// ErrUserTokenNotFound is returned when no user token has the hash.
	ErrUserTokenNotFound = errors.New("user token not found")
	// ErrUserTokenAsAgent is returned when a user token is presented to connect a cluster.
	ErrUserTokenAsAgent = errors.New("this is a user token: it signs in a user and cannot connect a cluster")
)

// AgentAuthenticator validates agent registration tokens against the persistent
// store and resolves the cluster a token is bound to.
type AgentAuthenticator struct {
	store  Store
	pepper string
}

// NewAgentAuthenticator creates an AgentAuthenticator backed by the given store.
// pepper is the server-side secret used to HMAC tokens for lookup; it must match
// the pepper used when tokens were created.
func NewAgentAuthenticator(store Store, pepper string) *AgentAuthenticator {
	return &AgentAuthenticator{store: store, pepper: pepper}
}

// hashAgentToken derives the at-rest digest of an agent token as
// HMAC-SHA256(pepper, token). Using a keyed MAC instead of a bare hash means a
// stolen database alone cannot be used to verify guessed tokens — the attacker
// also needs the pepper, which lives in config, not the database.
func hashAgentToken(pepper, token string) string {
	mac := hmac.New(sha256.New, []byte(pepper))
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

// Authenticate verifies a plaintext agent token and returns the cluster it is
// bound to and the token's id. requestedCluster, when non-empty, must match
// the token's cluster.
func (a *AgentAuthenticator) Authenticate(ctx context.Context, plaintext, requestedCluster string) (*Cluster, string, error) {
	hash := hashAgentToken(a.pepper, plaintext)
	token, err := a.store.GetAgentTokenByHash(ctx, hash)
	if err != nil {
		return nil, "", err
	}
	if token == nil {
		return nil, "", a.notAnAgentToken(ctx, hash)
	}
	if token.IsRevoked {
		return nil, "", ErrRevokedAgentToken
	}
	if token.ExpiresAt != nil && time.Now().After(*token.ExpiresAt) {
		return nil, "", ErrExpiredAgentToken
	}

	cluster, err := a.store.GetClusterByID(ctx, token.ClusterID)
	if err != nil {
		return nil, "", err
	}
	if cluster == nil {
		return nil, "", ErrInvalidAgentToken
	}
	if requestedCluster != "" && requestedCluster != cluster.Name {
		return nil, "", ErrClusterMismatch
	}

	// Record last use for staleness detection. Best-effort: a failed touch must
	// not deny an otherwise valid agent.
	_ = a.store.TouchAgentToken(ctx, token.ID, time.Now().UTC())

	return cluster, token.ID, nil
}

// notAnAgentToken names the mistake when the value is a user token, so the
// person who pasted it learns which token they hold; anything else is invalid.
func (a *AgentAuthenticator) notAnAgentToken(ctx context.Context, hash string) error {
	if _, err := a.store.GetUserTokenByHash(ctx, hash); err == nil {
		return ErrUserTokenAsAgent
	}
	return ErrInvalidAgentToken
}
