package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newTestAdminHandlers(t *testing.T) (*AdminHandlers, *SQLiteStore) {
	t.Helper()
	store := newTestStore(t)
	return NewAdminHandlers(store, testPepper, NewConnectorStore()), store
}

// doRequest runs a single request against a router that has the given route registered.
func doRequest(t *testing.T, method, path string, handler gin.HandlerFunc, reqMethod, reqPath string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	_, r := gin.CreateTestContext(w)
	r.Handle(method, path, handler)
	req, _ := http.NewRequest(reqMethod, reqPath, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

func TestAdminHandler_CreateConnectorToken(t *testing.T) {
	t.Run("valid request creates token and cluster", func(t *testing.T) {
		ah, store := newTestAdminHandlers(t)
		body, _ := json.Marshal(map[string]any{
			"cluster_name": "dev-cluster",
			"description":  "ci token",
		})
		w := doRequest(t, "POST", "/api/v1/admin/connector-tokens", ah.HandleCreateConnectorToken,
			"POST", "/api/v1/admin/connector-tokens", body)

		if w.Code != http.StatusCreated {
			t.Fatalf("want 201, got %d: %s", w.Code, w.Body.String())
		}

		var resp createConnectorTokenResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if resp.Token == "" {
			t.Error("expected non-empty plaintext token")
		}
		if resp.TokenPrefix == "" {
			t.Error("expected non-empty token prefix")
		}
		if resp.ClusterName != "dev-cluster" {
			t.Errorf("want cluster dev-cluster, got %q", resp.ClusterName)
		}

		// Cluster row must have been created.
		cl, err := store.GetClusterByName(context.Background(), "dev-cluster")
		if err != nil || cl == nil {
			t.Fatalf("expected cluster to be created, err=%v cl=%v", err, cl)
		}

		// Token must be retrievable by its hash, bound to the cluster.
		stored, err := store.GetConnectorTokenByHash(context.Background(), hashConnectorToken(testPepper, resp.Token))
		if err != nil || stored == nil {
			t.Fatalf("expected token persisted by hash, err=%v stored=%v", err, stored)
		}
		if stored.ClusterID != cl.ID {
			t.Errorf("token not bound to cluster: token.ClusterID=%q cluster.ID=%q", stored.ClusterID, cl.ID)
		}
	})

	t.Run("reuses existing cluster", func(t *testing.T) {
		ah, store := newTestAdminHandlers(t)
		existing := &Cluster{Name: "prod", Status: "connected"}
		if err := store.CreateCluster(context.Background(), existing); err != nil {
			t.Fatalf("seed cluster: %v", err)
		}
		body, _ := json.Marshal(map[string]any{"cluster_name": "prod"})
		w := doRequest(t, "POST", "/api/v1/admin/connector-tokens", ah.HandleCreateConnectorToken,
			"POST", "/api/v1/admin/connector-tokens", body)
		if w.Code != http.StatusCreated {
			t.Fatalf("want 201, got %d", w.Code)
		}
		toks, _ := store.ListConnectorTokensByCluster(context.Background(), existing.ID)
		if len(toks) != 1 {
			t.Fatalf("want 1 token on existing cluster, got %d", len(toks))
		}
	})

	t.Run("missing cluster_name is rejected", func(t *testing.T) {
		ah, _ := newTestAdminHandlers(t)
		body, _ := json.Marshal(map[string]any{"description": "no cluster"})
		w := doRequest(t, "POST", "/api/v1/admin/connector-tokens", ah.HandleCreateConnectorToken,
			"POST", "/api/v1/admin/connector-tokens", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("want 400, got %d", w.Code)
		}
	})

	t.Run("expires_in_days sets expiry", func(t *testing.T) {
		ah, store := newTestAdminHandlers(t)
		body, _ := json.Marshal(map[string]any{"cluster_name": "c1", "expires_in_days": 7})
		w := doRequest(t, "POST", "/api/v1/admin/connector-tokens", ah.HandleCreateConnectorToken,
			"POST", "/api/v1/admin/connector-tokens", body)
		if w.Code != http.StatusCreated {
			t.Fatalf("want 201, got %d", w.Code)
		}
		var resp createConnectorTokenResponse
		json.Unmarshal(w.Body.Bytes(), &resp)
		if resp.ExpiresAt == nil {
			t.Fatal("expected expires_at to be set")
		}
		cl, _ := store.GetClusterByName(context.Background(), "c1")
		stored, _ := store.GetConnectorTokenByHash(context.Background(), hashConnectorToken(testPepper, resp.Token))
		if stored.ExpiresAt == nil || stored.ClusterID != cl.ID {
			t.Error("stored token missing expiry or cluster binding")
		}
	})
}

func TestAdminHandler_ListConnectorTokens(t *testing.T) {
	mkToken := func(t *testing.T, ah *AdminHandlers, cluster string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"cluster_name": cluster})
		w := doRequest(t, "POST", "/api/v1/admin/connector-tokens", ah.HandleCreateConnectorToken,
			"POST", "/api/v1/admin/connector-tokens", body)
		if w.Code != http.StatusCreated {
			t.Fatalf("seed token: want 201, got %d", w.Code)
		}
	}

	t.Run("filter by cluster", func(t *testing.T) {
		ah, _ := newTestAdminHandlers(t)
		mkToken(t, ah, "alpha")
		mkToken(t, ah, "alpha")
		mkToken(t, ah, "beta")

		w := doRequest(t, "GET", "/api/v1/admin/connector-tokens", ah.HandleListConnectorTokens,
			"GET", "/api/v1/admin/connector-tokens?cluster=alpha", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("want 200, got %d", w.Code)
		}
		var resp struct {
			Tokens []connectorTokenResponse `json:"tokens"`
		}
		json.Unmarshal(w.Body.Bytes(), &resp)
		if len(resp.Tokens) != 2 {
			t.Fatalf("want 2 tokens for alpha, got %d", len(resp.Tokens))
		}
		for _, tok := range resp.Tokens {
			if tok.ClusterName != "alpha" {
				t.Errorf("want cluster alpha, got %q", tok.ClusterName)
			}
		}
	})

	t.Run("list all clusters", func(t *testing.T) {
		ah, _ := newTestAdminHandlers(t)
		mkToken(t, ah, "alpha")
		mkToken(t, ah, "beta")
		mkToken(t, ah, "beta")

		w := doRequest(t, "GET", "/api/v1/admin/connector-tokens", ah.HandleListConnectorTokens,
			"GET", "/api/v1/admin/connector-tokens", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("want 200, got %d", w.Code)
		}
		var resp struct {
			Tokens []connectorTokenResponse `json:"tokens"`
		}
		json.Unmarshal(w.Body.Bytes(), &resp)
		if len(resp.Tokens) != 3 {
			t.Fatalf("want 3 tokens total, got %d", len(resp.Tokens))
		}
	})
}

func TestAdminHandler_CreateUser(t *testing.T) {
	t.Run("valid request creates active user with hashed password", func(t *testing.T) {
		ah, store := newTestAdminHandlers(t)
		body, _ := json.Marshal(map[string]any{
			"email": "new@example.com", "name": "New User", "password": "s3cret-pass-long",
		})
		w := doRequest(t, "POST", "/api/v1/admin/users", ah.HandleCreateUser,
			"POST", "/api/v1/admin/users", body)
		if w.Code != http.StatusCreated {
			t.Fatalf("want 201, got %d: %s", w.Code, w.Body.String())
		}

		var resp User
		json.Unmarshal(w.Body.Bytes(), &resp)
		if resp.ID == "" || !resp.IsActive {
			t.Errorf("expected active user with id, got %+v", resp)
		}
		if resp.PasswordHash != "" {
			t.Error("response must not leak password hash")
		}

		stored, _ := store.GetUserByEmail(context.Background(), "new@example.com")
		if stored == nil || !auth.CheckPassword("s3cret-pass-long", stored.PasswordHash) {
			t.Error("user not persisted with a valid bcrypt hash")
		}
	})

	t.Run("duplicate email is rejected", func(t *testing.T) {
		ah, _ := newTestAdminHandlers(t)
		body, _ := json.Marshal(map[string]any{"email": "dup@example.com", "name": "A", "password": "pw1234567890"})
		if w := doRequest(t, "POST", "/api/v1/admin/users", ah.HandleCreateUser, "POST", "/api/v1/admin/users", body); w.Code != http.StatusCreated {
			t.Fatalf("seed: want 201, got %d", w.Code)
		}
		w := doRequest(t, "POST", "/api/v1/admin/users", ah.HandleCreateUser, "POST", "/api/v1/admin/users", body)
		if w.Code != http.StatusConflict {
			t.Fatalf("want 409 for duplicate, got %d", w.Code)
		}
	})

	t.Run("missing fields rejected", func(t *testing.T) {
		ah, _ := newTestAdminHandlers(t)
		body, _ := json.Marshal(map[string]any{"email": "x@example.com"})
		w := doRequest(t, "POST", "/api/v1/admin/users", ah.HandleCreateUser, "POST", "/api/v1/admin/users", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("want 400, got %d", w.Code)
		}
	})
}

func TestAdminHandler_ListUsers(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	for _, e := range []string{"a@x.com", "b@x.com"} {
		store.CreateUser(context.Background(), &User{Email: e, Name: e, PasswordHash: "h", IsActive: true})
	}
	w := doRequest(t, "GET", "/api/v1/admin/users", ah.HandleListUsers, "GET", "/api/v1/admin/users", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	var resp struct {
		Users []User `json:"users"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Users) != 2 {
		t.Fatalf("want 2 users, got %d", len(resp.Users))
	}
	for _, u := range resp.Users {
		if u.PasswordHash != "" {
			t.Error("list must not leak password hashes")
		}
	}
}

func TestAdminHandler_UpdateUser(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	u := &User{Email: "u@x.com", Name: "Old", PasswordHash: "h", IsActive: true}
	store.CreateUser(context.Background(), u)

	t.Run("updates name, active, password", func(t *testing.T) {
		disabled := false
		body, _ := json.Marshal(updateUserRequest{
			Name: ptr("New Name"), IsActive: &disabled, Password: ptr("brand-new-pass"),
		})
		w := doRequest(t, "PUT", "/api/v1/admin/users/:id", ah.HandleUpdateUser, "PUT", "/api/v1/admin/users/"+u.ID, body)
		if w.Code != http.StatusOK {
			t.Fatalf("want 200, got %d: %s", w.Code, w.Body.String())
		}
		got, _ := store.GetUserByID(context.Background(), u.ID)
		if got.Name != "New Name" || got.IsActive {
			t.Errorf("name/active not updated: %+v", got)
		}
		if !auth.CheckPassword("brand-new-pass", got.PasswordHash) {
			t.Error("password not updated")
		}
	})

	for _, pw := range []string{"", "12345678901"} {
		t.Run("password "+strconv.Quote(pw)+" refused", func(t *testing.T) {
			body, _ := json.Marshal(updateUserRequest{Password: ptr(pw)})
			w := doRequest(t, "PUT", "/api/v1/admin/users/:id", ah.HandleUpdateUser, "PUT", "/api/v1/admin/users/"+u.ID, body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("want 400, got %d: %s", w.Code, w.Body.String())
			}
			if got, _ := store.GetUserByID(context.Background(), u.ID); auth.CheckPassword(pw, got.PasswordHash) {
				t.Error("short password stored")
			}
		})
	}

	t.Run("not found", func(t *testing.T) {
		body, _ := json.Marshal(updateUserRequest{Name: ptr("x")})
		w := doRequest(t, "PUT", "/api/v1/admin/users/:id", ah.HandleUpdateUser, "PUT", "/api/v1/admin/users/nope", body)
		if w.Code != http.StatusNotFound {
			t.Fatalf("want 404, got %d", w.Code)
		}
	})
}

func TestAdminHandler_DeleteUser(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	u := &User{Email: "d@x.com", Name: "D", PasswordHash: "h", IsActive: true}
	store.CreateUser(context.Background(), u)

	w := doRequest(t, "DELETE", "/api/v1/admin/users/:id", ah.HandleDeleteUser, "DELETE", "/api/v1/admin/users/"+u.ID, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if got, _ := store.GetUserByID(context.Background(), u.ID); got != nil {
		t.Error("user should be deleted")
	}
}

func ptr[T any](v T) *T { return &v }

func TestAdminRoutes_RequireAdminRole(t *testing.T) {
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	srv := NewHTTPServer(NewConnectorStore(), NewCommandQueue(),
		NewAuthHandlers(store, jm, time.Hour), NewAdminHandlers(store, testPepper, nil), nil, nil, nil, jm)

	tokenFor := func(isAdmin bool) string {
		tok, err := mintSession(t, store, jm, &auth.UserClaims{
			UserID: map[bool]string{true: "a1", false: "u1"}[isAdmin], Email: map[bool]string{true: "a@example.com", false: "u@example.com"}[isAdmin], IsAdmin: isAdmin,
		})
		if err != nil {
			t.Fatalf("generate token: %v", err)
		}
		return tok
	}

	tests := []struct {
		name     string
		auth     string
		wantCode int
	}{
		{"no token", "", http.StatusUnauthorized},
		{"non-admin", "Bearer " + tokenFor(false), http.StatusForbidden},
		{"admin", "Bearer " + tokenFor(true), http.StatusCreated},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"cluster_name": "c1"})
			req, _ := http.NewRequest("POST", "/api/v1/admin/connector-tokens", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
		})
	}
}

func TestAdminHandler_RevokeConnectorToken(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	body, _ := json.Marshal(map[string]any{"cluster_name": "c1"})
	w := doRequest(t, "POST", "/api/v1/admin/connector-tokens", ah.HandleCreateConnectorToken,
		"POST", "/api/v1/admin/connector-tokens", body)
	var created createConnectorTokenResponse
	json.Unmarshal(w.Body.Bytes(), &created)

	rw := doRequest(t, "DELETE", "/api/v1/admin/connector-tokens/:id", ah.HandleRevokeConnectorToken,
		"DELETE", "/api/v1/admin/connector-tokens/"+created.ID, nil)
	if rw.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rw.Code, rw.Body.String())
	}

	stored, _ := store.GetConnectorTokenByHash(context.Background(), hashConnectorToken(testPepper, created.Token))
	if stored == nil || !stored.IsRevoked {
		t.Fatalf("expected token to be revoked, got %+v", stored)
	}
}

// A mistyped id must not be reported as revoked while the real token stays live.
func TestAdminHandler_RevokeUnknownConnectorToken(t *testing.T) {
	ah, _ := newTestAdminHandlers(t)
	rw := doRequest(t, "DELETE", "/api/v1/admin/connector-tokens/:id", ah.HandleRevokeConnectorToken,
		"DELETE", "/api/v1/admin/connector-tokens/not-a-uuid", nil)
	if rw.Code != http.StatusNotFound || !bytes.Contains(rw.Body.Bytes(), []byte(`"token not found"`)) {
		t.Fatalf("want 404 token not found, got %d: %s", rw.Code, rw.Body.String())
	}
}

func TestReportBindingSync_StoredAndListed(t *testing.T) {
	eng := engineFor(t, accessPolicy)
	grpcSrv, db, ids := newSyncServer(t, eng, "dev-1", "prod-1")
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	tokens := map[bool]string{}
	for admin, id := range map[bool]string{true: "a1", false: "u1"} {
		tokens[admin], _ = mintSession(t, db, jm, &auth.UserClaims{UserID: id, Email: id + "@example.com", IsAdmin: admin})
	}
	desired := BindingsVersion(eng.DesiredBindings("dev-1", []string{"a1@example.com", "alice", "bob", "u1@example.com"}, nil))
	_, err := grpcSrv.ReportBindingSync(context.Background(), &connectorpb.ReportBindingSyncRequest{
		ConnectorId: ids["dev-1"], Version: desired, InSync: false, Errors: []string{"forbidden: ns dev"},
	})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	srv := NewHTTPServer(grpcSrv.connectors, NewCommandQueue(), NewAuthHandlers(db, jm, time.Hour),
		NewAdminHandlers(db, testPepper, nil), eng, nil, nil, jm)
	tests := []struct {
		name     string
		isAdmin  bool
		wantCode int
	}{
		{"non-admin refused", false, http.StatusForbidden},
		{"admin lists status", true, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tok := tokens[tt.isAdmin]
			req, _ := http.NewRequest("GET", "/api/v1/admin/rbac/status", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			if w.Code != tt.wantCode {
				t.Fatalf("code = %d, want %d: %s", w.Code, tt.wantCode, w.Body.String())
			}
			if tt.isAdmin {
				assertRBACStatus(t, w.Body.Bytes(), desired)
			}
		})
	}
}

func assertRBACStatus(t *testing.T, body []byte, desired string) {
	t.Helper()
	var out struct {
		Clusters []rbacClusterStatus `json:"clusters"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Clusters) != 2 || out.Clusters[0].Cluster != "dev-1" || out.Clusters[1].Cluster != "prod-1" {
		t.Fatalf("unexpected clusters: %+v", out.Clusters)
	}
	dev, prod := out.Clusters[0], out.Clusters[1]
	if dev.State != SyncStateDrift || dev.Version != desired || dev.DesiredVersion != desired ||
		len(dev.Errors) != 1 || dev.ReportedAt == nil {
		t.Errorf("dev-1 status = %+v", dev)
	}
	if prod.State != SyncStateUnreported || prod.Version != "" || prod.ReportedAt != nil {
		t.Errorf("prod-1 status = %+v", prod)
	}
}

// Revoking a token must cut off the connector using it at once, not when it next
// re-registers.
func TestAdminHandler_RevokeConnectorTokenDropsConnector(t *testing.T) {
	db := newTestStore(t)
	connectors, queue := NewConnectorStore(), NewCommandQueue()
	connectors.OnDisconnect = failQueuedOnDisconnect(queue)
	ah := NewAdminHandlers(db, testPepper, connectors)
	grpcSrv := NewGRPCServer(connectors, queue, NewConnectorAuthenticator(db, testPepper), NewSessionManager(10))
	httpSrv := NewHTTPServer(connectors, queue, nil, nil, nil, nil, nil, nil)

	body, _ := json.Marshal(map[string]any{"cluster_name": "c1"})
	w := doRequest(t, "POST", "/api/v1/admin/connector-tokens", ah.HandleCreateConnectorToken,
		"POST", "/api/v1/admin/connector-tokens", body)
	var created createConnectorTokenResponse
	json.Unmarshal(w.Body.Bytes(), &created)
	reg := &connectorpb.RegisterRequest{ConnectorToken: created.Token, ClusterName: "c1"}
	resp, err := grpcSrv.Register(context.Background(), reg)
	if err != nil || !resp.Success {
		t.Fatalf("register: %v %s", err, resp.GetErrorMessage())
	}
	cmdID, _ := queue.Enqueue(resp.ConnectorId, "c1", "", []string{"get", "pods"}, "default", 30, nil)

	rw := doRequest(t, "DELETE", "/api/v1/admin/connector-tokens/:id", ah.HandleRevokeConnectorToken,
		"DELETE", "/api/v1/admin/connector-tokens/"+created.ID, nil)
	if rw.Code != http.StatusOK {
		t.Fatalf("revoke: want 200, got %d: %s", rw.Code, rw.Body.String())
	}

	assertRevokedConnectorCutOff(t, grpcSrv, resp.ConnectorId, reg)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := queue.WaitForResult(ctx, cmdID)
	if err != nil || res.ErrorMessage != `cluster "c1": connector is disconnected` {
		t.Fatalf("queued command: res=%+v err=%v, want failed as disconnected", res, err)
	}
	assertClusterListed(t, httpSrv, "c1", ConnectorStatusDisconnected)
}

func assertRevokedConnectorCutOff(t *testing.T, srv *GRPCServer, connectorID string, reg *connectorpb.RegisterRequest) {
	t.Helper()
	if _, ok := srv.connectors.Get(connectorID); ok {
		t.Fatal("connector still registered after its token was revoked")
	}
	_, err := srv.Heartbeat(context.Background(), &connectorpb.HeartbeatRequest{ConnectorId: connectorID})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("heartbeat err = %v, want NotFound", err)
	}
	resp, _ := srv.Register(context.Background(), reg)
	if resp.Success || resp.ErrorMessage != "connector token revoked" {
		t.Fatalf("re-register = %+v, want refused as revoked", resp)
	}
}

// Right after a control plane restart no connector has registered yet; the list
// still shows every known cluster, as disconnected, sorted by name.
func TestHTTPServer_ListClusters_IncludesPersisted(t *testing.T) {
	db := newTestStore(t)
	ctx := context.Background()
	// The persisted status is stale after a restart and must not be trusted.
	for _, name := range []string{"prod", "dev"} {
		if err := db.CreateCluster(ctx, &Cluster{Name: name, Status: ConnectorStatusConnected}); err != nil {
			t.Fatalf("seed cluster: %v", err)
		}
	}
	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "stage"})
	connectors.Register(&ConnectorInfo{ID: "a2", ClusterName: "dev"})
	srv := NewHTTPServer(connectors, NewCommandQueue(), nil, NewAdminHandlers(db, testPepper, connectors), nil, nil, nil, nil)

	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil))
	var out struct {
		Clusters []ClusterResponse `json:"clusters"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	want := []ClusterResponse{
		{Name: "dev", Status: ConnectorStatusConnected},
		{Name: "prod", Status: ConnectorStatusDisconnected},
		{Name: "stage", Status: ConnectorStatusConnected},
	}
	if !slices.Equal(out.Clusters, want) {
		t.Fatalf("clusters = %+v, want %+v", out.Clusters, want)
	}
}

func assertClusterListed(t *testing.T, srv *HTTPServer, name, want string) {
	t.Helper()
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil))
	var out struct {
		Clusters []ClusterResponse `json:"clusters"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Clusters) != 1 || out.Clusters[0].Name != name || out.Clusters[0].Status != want {
		t.Fatalf("clusters = %+v, want %s %s", out.Clusters, name, want)
	}
}

func TestAdminHandler_ListAuditLogs_NamespaceCommandParams(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	for _, l := range []AuditLog{
		{Command: "get pods -n team-a", Namespace: "team-a"},
		{Command: "get secrets -n kube-system", Namespace: "kube-system"},
	} {
		l.UserEmail, l.ClusterName, l.Status = "u@test.com", "prod", "success"
		if err := store.CreateAuditLog(context.Background(), &l); err != nil {
			t.Fatalf("create audit log: %v", err)
		}
	}
	w := doRequest(t, "GET", "/audit", ah.HandleListAuditLogs,
		"GET", "/audit?namespace=team-a&command=pods", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct{ Total int }
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Total != 1 {
		t.Errorf("want total 1, got %d", resp.Total)
	}
}

func TestAdminClusters_ReportsHeartbeatAndFirstConnection(t *testing.T) {
	db := newTestStore(t)
	ctx := context.Background()
	seen := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	for _, cl := range []*Cluster{{Name: "fresh"}, {Name: "live", LastSeenAt: &seen}} {
		if err := db.CreateCluster(ctx, cl); err != nil {
			t.Fatalf("seed cluster: %v", err)
		}
	}
	connectors := NewConnectorStore()
	live := &ConnectorInfo{ID: "a1", ClusterName: "live"}
	connectors.Register(live)
	live.LastSeen = seen // Register stamps now; pin it to assert the exact value
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	srv := NewHTTPServer(connectors, NewCommandQueue(), nil, NewAdminHandlers(db, testPepper, connectors), nil, nil, nil, jm)
	get := func(isAdmin bool) *httptest.ResponseRecorder {
		tok, _ := mintSession(t, db, jm, &auth.UserClaims{UserID: map[bool]string{true: "a1", false: "u1"}[isAdmin], Email: map[bool]string{true: "a@example.com", false: "u@example.com"}[isAdmin], IsAdmin: isAdmin})
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/clusters", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	if w := get(false); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin: want 403, got %d", w.Code)
	}
	w := get(true)
	var out struct {
		Clusters []AdminCluster `json:"clusters"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Clusters) != 2 {
		t.Fatalf("admin: %d %s (%v)", w.Code, w.Body.String(), err)
	}
	fresh, got := out.Clusters[0], out.Clusters[1]
	if fresh.Name != "fresh" || fresh.Status != ConnectorStatusDisconnected || fresh.EverConnected || fresh.LastHeartbeat != nil {
		t.Errorf("fresh = %+v", fresh)
	}
	if got.Name != "live" || got.Status != ConnectorStatusConnected || !got.EverConnected ||
		got.LastHeartbeat == nil || !got.LastHeartbeat.Equal(seen) {
		t.Errorf("live = %+v", got)
	}
}

// usersPolicy binds alice to admin; everyone else falls to the default viewer.
const usersPolicy = `
default: viewer
roles:
  - name: admin
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["*"]
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get", "list"]
bindings:
  - subject: alice@corp.com
    roles: ["admin"]
`

func TestAdminHandler_ListUsers_RolesAndActivity(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	ctx := context.Background()
	store.CreateUser(ctx, &User{Email: "alice@corp.com", Name: "A", PasswordHash: "h", IsActive: true})
	store.CreateUser(ctx, &User{Email: "stranger@x.com", Name: "S", PasswordHash: "h", IsActive: true})
	store.CreateCluster(ctx, &Cluster{Name: "staging", Status: "offline"})
	store.CreateAuditLog(ctx, &AuditLog{UserEmail: "alice@corp.com", ClusterName: "staging", Command: "get pods", Status: "success"})
	store.CreateAuditLog(ctx, &AuditLog{UserEmail: "alice@corp.com", ClusterName: "staging", Command: "delete pod", Status: "denied"})
	ah.SetPolicy(engineFor(t, usersPolicy))

	w := doRequest(t, "GET", "/api/v1/admin/users", ah.HandleListUsers, "GET", "/api/v1/admin/users", nil)
	var resp struct {
		Users []map[string]any `json:"users"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	by := map[string]map[string]any{}
	for _, u := range resp.Users {
		by[u["email"].(string)] = u
	}
	a, s := by["alice@corp.com"], by["stranger@x.com"]
	if a["roles"].([]any)[0] != "admin" || a["default_role"] != false || a["denied_7d"] != float64(1) || a["last_cluster"] != "staging" {
		t.Errorf("alice = %v", a)
	}
	if a["last_command_at"] == nil || a["access"] == nil {
		t.Errorf("alice missing fields: %v", a)
	}
	if s["default_role"] != true || s["denied_7d"] != float64(0) {
		t.Errorf("stranger = %v", s)
	}
	if _, ok := s["last_command"]; ok {
		t.Error("user without activity must omit last_command")
	}
}

func TestAdminHandler_ListUsers_NoPolicy(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	store.CreateUser(context.Background(), &User{Email: "a@x.com", Name: "A", PasswordHash: "h", IsActive: true})
	w := doRequest(t, "GET", "/api/v1/admin/users", ah.HandleListUsers, "GET", "/api/v1/admin/users", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	var resp struct {
		Users []map[string]any `json:"users"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	for _, k := range []string{"roles", "access"} {
		if _, ok := resp.Users[0][k]; ok {
			t.Errorf("%s must be omitted without a policy", k)
		}
	}
}

// postJSON runs one request with a JSON body against handler on route.
func postJSON(t *testing.T, ah gin.HandlerFunc, method, route, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, _ := json.Marshal(body)
	return doRequest(t, method, route, ah, method, path, data)
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return m
}

func TestCreateTokenUser(t *testing.T) {
	tests := []struct {
		name     string
		body     map[string]any
		wantCode int
	}{
		{"token user, default expiry", map[string]any{"email": "bot@x.io", "name": "bot", "token": true}, http.StatusCreated},
		{"token user, 7 days", map[string]any{"email": "bot@x.io", "name": "bot", "token": true, "expires_in_days": 7}, http.StatusCreated},
		{"token user with a password", map[string]any{"email": "bot@x.io", "name": "bot", "token": true, "password": "long-enough-pass"}, http.StatusBadRequest},
		{"token user, 366 days", map[string]any{"email": "bot@x.io", "name": "bot", "token": true, "expires_in_days": 366}, http.StatusBadRequest},
		{"token user, negative days", map[string]any{"email": "bot@x.io", "name": "bot", "token": true, "expires_in_days": -1}, http.StatusBadRequest},
		{"expiry for a password user", map[string]any{"email": "bot@x.io", "name": "bot", "password": "long-enough-pass", "expires_in_days": 7}, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ah, store := newTestAdminHandlers(t)
			w := postJSON(t, ah.HandleCreateUser, "POST", "/u", "/u", tt.body)
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
			u, _ := store.GetUserByEmail(context.Background(), "bot@x.io")
			if tt.wantCode != http.StatusCreated {
				if u != nil {
					t.Fatal("a refused create must not leave a user behind")
				}
				return
			}
			assertTokenUserCreated(t, ah, u, decode(t, w), tt.body["expires_in_days"])
		})
	}
}

func assertTokenUserCreated(t *testing.T, ah *AdminHandlers, u *User, resp map[string]any, days any) {
	t.Helper()
	if u.SignIn != SignInToken || auth.CheckPassword("", u.PasswordHash) || u.PasswordHash == "" {
		t.Fatalf("stored user %+v: want token sign-in and an unusable password hash", u)
	}
	tok, _ := resp["token"].(string)
	got, err := ah.tokens.Authenticate(context.Background(), tok)
	if err != nil || got.ID != u.ID {
		t.Fatalf("token %q does not sign in the user: %v", tok, err)
	}
	want := DefaultUserTokenDays
	if d, ok := days.(int); ok {
		want = d
	}
	exp, _ := time.Parse(time.RFC3339, resp["token_expires_at"].(string))
	if diff := time.Until(exp) - time.Duration(want)*24*time.Hour; diff > time.Minute || diff < -time.Minute {
		t.Errorf("token_expires_at %v, want about %d days", exp, want)
	}
}

func TestFirstPasswordMinimum(t *testing.T) {
	tests := []struct {
		password string
		wantCode int
	}{
		{"", http.StatusBadRequest},
		{"12345678901", http.StatusBadRequest},
		{"123456789012", http.StatusCreated},
	}
	for _, tt := range tests {
		t.Run(tt.password, func(t *testing.T) {
			ah, _ := newTestAdminHandlers(t)
			w := postJSON(t, ah.HandleCreateUser, "POST", "/u", "/u",
				map[string]any{"email": "p@x.io", "name": "p", "password": tt.password})
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
		})
	}
}

func createTokenUser(t *testing.T, ah *AdminHandlers) (id, token string) {
	t.Helper()
	w := postJSON(t, ah.HandleCreateUser, "POST", "/u", "/u", map[string]any{"email": "bot@x.io", "name": "bot", "token": true})
	if w.Code != http.StatusCreated {
		t.Fatalf("create token user: %d %s", w.Code, w.Body.String())
	}
	m := decode(t, w)
	return m["id"].(string), m["token"].(string)
}

func TestRotateAndRevokeUserToken(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	id, first := createTokenUser(t, ah)
	signsIn := func(tok string) bool { _, err := ah.tokens.Authenticate(context.Background(), tok); return err == nil }

	w := postJSON(t, ah.HandleRotateUserToken, "POST", "/u/:id/token", "/u/"+id+"/token", map[string]any{"grace_hours": 2})
	if w.Code != http.StatusOK {
		t.Fatalf("rotate: %d %s", w.Code, w.Body.String())
	}
	m := decode(t, w)
	second, _ := m["token"].(string)
	if m["token_prefix"] != second[:8] || m["retiring_token_prefix"] != first[:8] || m["expires_at"] == nil {
		t.Errorf("rotate response %v", m)
	}
	ends, _ := time.Parse(time.RFC3339, m["retiring_token_ends_at"].(string))
	if d := time.Until(ends) - 2*time.Hour; d > time.Minute || d < -time.Minute {
		t.Errorf("retiring_token_ends_at %v, want about 2h", ends)
	}
	if !signsIn(first) || !signsIn(second) {
		t.Fatal("both tokens must sign in during the grace")
	}

	w = doRequest(t, "DELETE", "/u/:id/token", ah.HandleRevokeUserToken, "DELETE", "/u/"+id+"/token", nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	if signsIn(first) || signsIn(second) {
		t.Fatal("no token may sign in after revoke")
	}

	pw := &User{Email: "p@x.io", Name: "p", PasswordHash: "h", IsActive: true, SignIn: SignInPassword}
	store.CreateUser(context.Background(), pw)
	refusals := []struct {
		name, method, id string
		body             map[string]any
		wantCode         int
	}{
		{"rotate, grace 169h", "POST", id, map[string]any{"grace_hours": 169}, http.StatusBadRequest},
		{"rotate, negative grace", "POST", id, map[string]any{"grace_hours": -1}, http.StatusBadRequest},
		{"rotate, huge grace", "POST", id, map[string]any{"grace_hours": 1 << 62}, http.StatusBadRequest},
		{"rotate, 366 days", "POST", id, map[string]any{"expires_in_days": 366}, http.StatusBadRequest},
		{"rotate, password user", "POST", pw.ID, map[string]any{}, http.StatusBadRequest},
		{"rotate, unknown user", "POST", "nope", map[string]any{}, http.StatusNotFound},
		{"revoke, unknown user", "DELETE", "nope", nil, http.StatusNotFound},
		{"revoke, password user", "DELETE", pw.ID, nil, http.StatusBadRequest},
		{"rotate, grace 0", "POST", id, map[string]any{"grace_hours": 0}, http.StatusOK},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			h := ah.HandleRotateUserToken
			if tt.method == "DELETE" {
				h = ah.HandleRevokeUserToken
			}
			w := postJSON(t, h, tt.method, "/u/:id/token", "/u/"+tt.id+"/token", tt.body)
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
		})
	}
}

func TestListUsersSignIn(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	id, first := createTokenUser(t, ah)
	store.CreateUser(context.Background(), &User{Email: "p@x.io", Name: "p", PasswordHash: "h", IsActive: true, SignIn: SignInPassword})
	ah.tokens.Authenticate(context.Background(), first)
	rot := decode(t, postJSON(t, ah.HandleRotateUserToken, "POST", "/u/:id/token", "/u/"+id+"/token", map[string]any{}))

	w := doRequest(t, "GET", "/u", ah.HandleListUsers, "GET", "/u", nil)
	if strings.Contains(w.Body.String(), first) || strings.Contains(w.Body.String(), rot["token"].(string)) {
		t.Fatal("the list must never carry a token")
	}
	by := map[string]map[string]any{}
	for _, u := range decode(t, w)["users"].([]any) {
		by[u.(map[string]any)["email"].(string)] = u.(map[string]any)
	}
	bot, pw := by["bot@x.io"], by["p@x.io"]
	if bot["sign_in"] != "token" || bot["token_prefix"] != rot["token_prefix"] || bot["token_revoked"] != false ||
		bot["token_expires_at"] == nil || bot["retiring_token_prefix"] != first[:8] || bot["retiring_token_ends_at"] == nil {
		t.Errorf("token user row %v", bot)
	}
	if bot["token_last_used_at"] != nil {
		t.Errorf("the new token was never used: %v", bot["token_last_used_at"])
	}
	if pw["sign_in"] != "password" || pw["token_prefix"] != nil || pw["token_revoked"] != nil {
		t.Errorf("password user row %v", pw)
	}

	doRequest(t, "DELETE", "/u/:id/token", ah.HandleRevokeUserToken, "DELETE", "/u/"+id+"/token", nil)
	w = doRequest(t, "GET", "/u", ah.HandleListUsers, "GET", "/u", nil)
	for _, u := range decode(t, w)["users"].([]any) {
		if row := u.(map[string]any); row["email"] == "bot@x.io" && (row["token_revoked"] != true || row["retiring_token_prefix"] != nil) {
			t.Errorf("revoked row %v", row)
		}
	}
}

func TestNegativeConnectorTokenExpiry(t *testing.T) {
	tests := []struct {
		days     int
		wantCode int
	}{
		{-1, http.StatusBadRequest},
		{0, http.StatusCreated},
		{30, http.StatusCreated},
		{3650, http.StatusCreated},
		{3651, http.StatusBadRequest},
		{300000, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.days), func(t *testing.T) {
			ah, _ := newTestAdminHandlers(t)
			w := postJSON(t, ah.HandleCreateConnectorToken, "POST", "/t", "/t", map[string]any{"cluster_name": "c1", "expires_in_days": tt.days})
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
		})
	}
}

// asAdmin runs h with the signed-in admin's claims set, as AdminRequired does.
func asAdmin(h gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set("user", &auth.UserClaims{UserID: "a1", Email: "root@x.io", IsAdmin: true})
		h(c)
	}
}

func TestAdminActionsAreLogged(t *testing.T) {
	ah, _ := newTestAdminHandlers(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	var secrets []string
	call := func(h gin.HandlerFunc, method, route, path string, body any) map[string]any {
		w := postJSON(t, asAdmin(h), method, route, path, body)
		if w.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		m := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		if tok, ok := m["token"].(string); ok {
			secrets = append(secrets, tok)
		}
		return m
	}
	bot := call(ah.HandleCreateUser, "POST", "/u", "/u", map[string]any{"email": "bot@x.io", "name": "bot", "token": true})
	pw := call(ah.HandleCreateUser, "POST", "/u", "/u", map[string]any{"email": "p@x.io", "name": "p", "password": "long-enough-pass"})
	rot := call(ah.HandleRotateUserToken, "POST", "/u/:id/token", "/u/"+bot["id"].(string)+"/token", map[string]any{"grace_hours": 2})
	call(ah.HandleRevokeUserToken, "DELETE", "/u/:id/token", "/u/"+bot["id"].(string)+"/token", nil)
	call(ah.HandleDeleteUser, "DELETE", "/u/:id", "/u/"+pw["id"].(string), nil)
	ct := call(ah.HandleCreateConnectorToken, "POST", "/t", "/t", map[string]any{"cluster_name": "prod"})
	call(ah.HandleRevokeConnectorToken, "DELETE", "/t/:id", "/t/"+ct["id"].(string), nil)
	call(ah.HandleDeleteUser, "DELETE", "/u/:id", "/u/nobody%0Auser%20token%20revoked:%20user=x%20by=y", nil)

	got := buf.String()
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "user token revoked: user=x") {
			t.Errorf("admin-supplied text forged a log line: %q", line)
		}
	}
	for _, want := range []string{
		`user created: user="bot@x.io" sign_in=token by="root@x.io"`,
		`user token created: user="bot@x.io" prefix=` + bot["token_prefix"].(string),
		`user created: user="p@x.io" sign_in=password by="root@x.io"`,
		`user token rotated: user="bot@x.io" prefix=` + rot["token_prefix"].(string) + " retiring=" + rot["retiring_token_prefix"].(string) + " retiring_ends=",
		`user token revoked: user="bot@x.io" by="root@x.io"`,
		`user deleted: user="p@x.io" by="root@x.io"`,
		`connector token created: cluster="prod" prefix=` + ct["token_prefix"].(string) + ` by="root@x.io"`,
		`connector token revoked: cluster="prod" prefix=` + ct["token_prefix"].(string) + ` by="root@x.io"`,
		`user deleted: user="nobody\nuser token revoked: user=x by=y" by="root@x.io"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
	for _, s := range secrets {
		if strings.Contains(got, s) {
			t.Errorf("log contains a token value %q", s)
		}
	}
}

// An admin must not be able to lock every admin out: the seeded admin is
// never deleted or disabled, and neither is the last active admin.
func TestAdminLockout(t *testing.T) {
	tests := []struct {
		name     string
		seeded   string // the configured admin email, "" when none is seeded
		others   []*User
		target   string
		method   string
		body     any
		wantCode int
		wantText string
	}{
		{"seeded admin deleted", "root@x.io", nil, "root@x.io", "DELETE", nil, http.StatusConflict, "seeded admin account"},
		{"seeded admin disabled", "root@x.io", nil, "root@x.io", "PUT", map[string]any{"is_active": false}, http.StatusConflict, "seeded admin account"},
		{"seeded admin deleted beside another admin", "Root@X.io", []*User{{Email: "two@x.io", IsAdmin: true, IsActive: true}}, "root@x.io", "DELETE", nil, http.StatusConflict, "seeded admin account"},
		{"seeded admin renamed", "root@x.io", nil, "root@x.io", "PUT", map[string]any{"name": "Root"}, http.StatusOK, ""},
		{"last active admin deleted", "", nil, "root@x.io", "DELETE", nil, http.StatusConflict, "last active admin"},
		{"last active admin disabled", "", []*User{{Email: "off@x.io", IsAdmin: true}}, "root@x.io", "PUT", map[string]any{"is_active": false}, http.StatusConflict, "last active admin"},
		{"second admin deleted", "root@x.io", []*User{{Email: "two@x.io", IsAdmin: true, IsActive: true}}, "two@x.io", "DELETE", nil, http.StatusOK, ""},
		{"second admin disabled", "root@x.io", []*User{{Email: "two@x.io", IsAdmin: true, IsActive: true}}, "two@x.io", "PUT", map[string]any{"is_active": false}, http.StatusOK, ""},
		{"non-admin deleted", "root@x.io", []*User{{Email: "dev@x.io", IsActive: true}}, "dev@x.io", "DELETE", nil, http.StatusOK, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ah, store := newTestAdminHandlers(t)
			ah.SetSeededAdmin(tt.seeded)
			ids := map[string]string{}
			for _, u := range append([]*User{{Email: "root@x.io", IsAdmin: true, IsActive: true}}, tt.others...) {
				u.Name, u.PasswordHash = u.Email, "h"
				if err := store.CreateUser(context.Background(), u); err != nil {
					t.Fatalf("seed %s: %v", u.Email, err)
				}
				ids[u.Email] = u.ID
			}
			handler := ah.HandleDeleteUser
			if tt.method == "PUT" {
				handler = ah.HandleUpdateUser
			}
			w := postJSON(t, asAdmin(handler), tt.method, "/u/:id", "/u/"+ids[tt.target], tt.body)
			if w.Code != tt.wantCode || !strings.Contains(w.Body.String(), tt.wantText) {
				t.Fatalf("want %d with %q, got %d: %s", tt.wantCode, tt.wantText, w.Code, w.Body.String())
			}
			got, _ := store.GetUserByID(context.Background(), ids[tt.target])
			if tt.wantCode == http.StatusConflict && (got == nil || !got.IsActive) {
				t.Fatalf("a refused change still removed the admin: %+v", got)
			}
		})
	}
}

// Emails are one identity whatever their case, and a bad one is named.
func TestCreateUserEmail(t *testing.T) {
	tests := []struct {
		name     string
		existing string
		email    string
		wantCode int
		wantText string
		stored   string
	}{
		{"stored lower-cased", "", " New@Example.COM ", http.StatusCreated, "", "new@example.com"},
		{"duplicate differing by case", "", "DEV@Example.com", http.StatusConflict, "email already in use", ""},
		{"duplicate of a legacy mixed-case row", "Old@Example.com", "old@example.com", http.StatusConflict, "email already in use", ""},
		{"no domain dot", "", "a@b", http.StatusBadRequest, "email must look like name@example.com", ""},
		{"not an address", "", "not-an-email", http.StatusBadRequest, "email must look like name@example.com", ""},
		{"display name form", "", "Dev <dev2@example.com>", http.StatusBadRequest, "email must look like name@example.com", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ah, store := newTestAdminHandlers(t)
			store.CreateUser(context.Background(), &User{Email: "dev@example.com", Name: "d", PasswordHash: "h", IsActive: true})
			if tt.existing != "" {
				store.CreateUser(context.Background(), &User{Email: tt.existing, Name: "o", PasswordHash: "h", IsActive: true})
			}
			w := postJSON(t, ah.HandleCreateUser, "POST", "/u", "/u",
				map[string]any{"email": tt.email, "name": "n", "password": "long-enough-pass"})
			if w.Code != tt.wantCode || !strings.Contains(w.Body.String(), tt.wantText) {
				t.Fatalf("want %d with %q, got %d: %s", tt.wantCode, tt.wantText, w.Code, w.Body.String())
			}
			if tt.stored != "" && decode(t, w)["email"] != tt.stored {
				t.Errorf("stored email = %v, want %s", decode(t, w)["email"], tt.stored)
			}
		})
	}
}

func TestBlankPasswordRefused(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	u := &User{Email: "u@x.com", Name: "U", PasswordHash: "h", IsActive: true}
	store.CreateUser(context.Background(), u)
	blank := strings.Repeat(" ", 12)
	tests := []struct {
		name    string
		handler gin.HandlerFunc
		method  string
		route   string
		path    string
		body    any
	}{
		{"create", ah.HandleCreateUser, "POST", "/u", "/u", map[string]any{"email": "sp@x.com", "name": "s", "password": blank}},
		{"create, tabs", ah.HandleCreateUser, "POST", "/u", "/u", map[string]any{"email": "sp@x.com", "name": "s", "password": strings.Repeat("\t", 12)}},
		{"update", ah.HandleUpdateUser, "PUT", "/u/:id", "/u/" + u.ID, map[string]any{"password": blank}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := postJSON(t, tt.handler, tt.method, tt.route, tt.path, tt.body)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "password cannot be only spaces") {
				t.Fatalf("want 400 naming the blank password, got %d: %s", w.Code, w.Body.String())
			}
		})
	}
}

// A cluster name is first accepted when its connector token is created, so
// that is where it must be a DNS label; a name that already exists keeps working.
func TestConnectorTokenClusterName(t *testing.T) {
	tests := []struct {
		name     string
		cluster  string
		wantCode int
	}{
		{"dns label", "prod-us-east", http.StatusCreated},
		{"digits", "1", http.StatusCreated},
		{"63 characters", strings.Repeat("a", 63), http.StatusCreated},
		{"existing legacy name", "Legacy_Name", http.StatusCreated},
		{"space and bang", "Bad Name!", http.StatusBadRequest},
		{"html", "<b>x</b>", http.StatusBadRequest},
		{"upper case", "Prod", http.StatusBadRequest},
		{"64 characters", strings.Repeat("a", 64), http.StatusBadRequest},
		{"300 characters", strings.Repeat("a", 300), http.StatusBadRequest},
		{"leading dash", "-prod", http.StatusBadRequest},
		{"trailing dash", "prod-", http.StatusBadRequest},
		{"dot", "prod.us", http.StatusBadRequest},
		{"newline", "prod\nx", http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ah, store := newTestAdminHandlers(t)
			store.CreateCluster(context.Background(), &Cluster{Name: "Legacy_Name", Status: ClusterStatusPending})
			w := postJSON(t, ah.HandleCreateConnectorToken, "POST", "/t", "/t", map[string]any{"cluster_name": tt.cluster})
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
			if tt.wantCode == http.StatusBadRequest {
				if !strings.Contains(w.Body.String(), "lowercase letters, digits and '-'") {
					t.Errorf("refusal does not state the rule: %s", w.Body.String())
				}
				if cl, _ := store.GetClusterByName(context.Background(), tt.cluster); cl != nil {
					t.Error("a refused name registered a cluster")
				}
			}
		})
	}
}
