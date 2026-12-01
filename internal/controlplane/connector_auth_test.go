package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"
)

// seedClusterToken creates a cluster and a connector token bound to it, returning
// the cluster and the plaintext token.
func seedClusterToken(t *testing.T, store *SQLiteStore, clusterName, plaintext string, mutate func(*ConnectorToken)) *Cluster {
	t.Helper()
	ctx := context.Background()
	cluster := &Cluster{Name: clusterName, Status: ClusterStatusPending}
	if err := store.CreateCluster(ctx, cluster); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	tok := &ConnectorToken{
		ClusterID:   cluster.ID,
		TokenHash:   hashConnectorToken(testPepper, plaintext),
		TokenPrefix: plaintext[:5],
	}
	if mutate != nil {
		mutate(tok)
	}
	if err := store.CreateConnectorToken(ctx, tok); err != nil {
		t.Fatalf("create token: %v", err)
	}
	return cluster
}

func TestConnectorAuthenticator_Authenticate(t *testing.T) {
	t.Run("valid token resolves cluster", func(t *testing.T) {
		store := newTestStore(t)
		cluster := seedClusterToken(t, store, "prod", "secret-token", nil)
		authn := NewConnectorAuthenticator(store, testPepper)

		got, _, err := authn.Authenticate(context.Background(), "secret-token", "prod")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got == nil || got.ID != cluster.ID {
			t.Fatalf("expected cluster %q, got %+v", cluster.ID, got)
		}
	})

	t.Run("unknown token is invalid", func(t *testing.T) {
		store := newTestStore(t)
		authn := NewConnectorAuthenticator(store, testPepper)
		_, _, err := authn.Authenticate(context.Background(), "nope", "prod")
		if !errors.Is(err, ErrInvalidConnectorToken) {
			t.Fatalf("want ErrInvalidConnectorToken, got %v", err)
		}
	})

	t.Run("revoked token is rejected", func(t *testing.T) {
		store := newTestStore(t)
		seedClusterToken(t, store, "prod", "secret-token", func(at *ConnectorToken) {
			at.IsRevoked = true
		})
		authn := NewConnectorAuthenticator(store, testPepper)
		_, _, err := authn.Authenticate(context.Background(), "secret-token", "prod")
		if !errors.Is(err, ErrRevokedConnectorToken) {
			t.Fatalf("want ErrRevokedConnectorToken, got %v", err)
		}
	})

	t.Run("expired token is rejected", func(t *testing.T) {
		store := newTestStore(t)
		past := time.Now().Add(-time.Hour)
		seedClusterToken(t, store, "prod", "secret-token", func(at *ConnectorToken) {
			at.ExpiresAt = &past
		})
		authn := NewConnectorAuthenticator(store, testPepper)
		_, _, err := authn.Authenticate(context.Background(), "secret-token", "prod")
		if !errors.Is(err, ErrExpiredConnectorToken) {
			t.Fatalf("want ErrExpiredConnectorToken, got %v", err)
		}
	})

	t.Run("cluster name mismatch is rejected", func(t *testing.T) {
		store := newTestStore(t)
		seedClusterToken(t, store, "prod", "secret-token", nil)
		authn := NewConnectorAuthenticator(store, testPepper)
		_, _, err := authn.Authenticate(context.Background(), "secret-token", "staging")
		if !errors.Is(err, ErrClusterMismatch) {
			t.Fatalf("want ErrClusterMismatch, got %v", err)
		}
	})

	t.Run("empty requested cluster accepts bound cluster", func(t *testing.T) {
		store := newTestStore(t)
		cluster := seedClusterToken(t, store, "prod", "secret-token", nil)
		authn := NewConnectorAuthenticator(store, testPepper)
		got, _, err := authn.Authenticate(context.Background(), "secret-token", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.ID != cluster.ID {
			t.Fatalf("expected cluster %q, got %+v", cluster.ID, got)
		}
	})

	t.Run("token sealed under a different pepper does not authenticate", func(t *testing.T) {
		store := newTestStore(t)
		seedClusterToken(t, store, "prod", "secret-token", nil)
		// Verifier configured with a different pepper than the one used to seal.
		authn := NewConnectorAuthenticator(store, "a-different-pepper")
		_, _, err := authn.Authenticate(context.Background(), "secret-token", "prod")
		if !errors.Is(err, ErrInvalidConnectorToken) {
			t.Fatalf("want ErrInvalidConnectorToken, got %v", err)
		}
	})
}

func TestConnectorAuthenticator_RecordsLastUsed(t *testing.T) {
	ctx := context.Background()

	t.Run("successful auth stamps last_used_at", func(t *testing.T) {
		store := newTestStore(t)
		cluster := seedClusterToken(t, store, "prod", "secret-token", nil)
		authn := NewConnectorAuthenticator(store, testPepper)

		before := time.Now().Add(-time.Second)
		if _, _, err := authn.Authenticate(ctx, "secret-token", "prod"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		tokens, err := store.ListConnectorTokensByCluster(ctx, cluster.ID)
		if err != nil || len(tokens) != 1 {
			t.Fatalf("list tokens: %v (n=%d)", err, len(tokens))
		}
		if tokens[0].LastUsedAt == nil {
			t.Fatal("expected last_used_at to be set after successful auth")
		}
		if tokens[0].LastUsedAt.Before(before) {
			t.Fatalf("last_used_at %v predates the auth call", tokens[0].LastUsedAt)
		}
	})

	t.Run("failed auth does not stamp last_used_at", func(t *testing.T) {
		store := newTestStore(t)
		cluster := seedClusterToken(t, store, "prod", "secret-token", func(at *ConnectorToken) {
			at.IsRevoked = true
		})
		authn := NewConnectorAuthenticator(store, testPepper)

		if _, _, err := authn.Authenticate(ctx, "secret-token", "prod"); !errors.Is(err, ErrRevokedConnectorToken) {
			t.Fatalf("want ErrRevokedConnectorToken, got %v", err)
		}

		tokens, err := store.ListConnectorTokensByCluster(ctx, cluster.ID)
		if err != nil || len(tokens) != 1 {
			t.Fatalf("list tokens: %v (n=%d)", err, len(tokens))
		}
		if tokens[0].LastUsedAt != nil {
			t.Fatalf("expected last_used_at to remain nil, got %v", tokens[0].LastUsedAt)
		}
	})
}

func TestHashConnectorToken(t *testing.T) {
	t.Run("deterministic for the same pepper and token", func(t *testing.T) {
		if hashConnectorToken("pepper", "tok") != hashConnectorToken("pepper", "tok") {
			t.Fatal("expected stable digest")
		}
	})

	t.Run("pepper changes the digest", func(t *testing.T) {
		if hashConnectorToken("pepper-a", "tok") == hashConnectorToken("pepper-b", "tok") {
			t.Fatal("expected different peppers to yield different digests")
		}
	})

	t.Run("differs from an unkeyed sha256 of the token", func(t *testing.T) {
		if hashConnectorToken("pepper", "tok") == hashToken("tok") {
			t.Fatal("HMAC digest must not equal the bare sha256 digest")
		}
	})
}
