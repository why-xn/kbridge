package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/internal/auth"
	"github.com/why-xn/kbridge/internal/version"
)

func newTestHTTPServer() (*HTTPServer, *ConnectorStore, *CommandQueue) {
	store := NewConnectorStore()
	cmdQueue := NewCommandQueue()
	return NewHTTPServer(store, cmdQueue, nil, nil, nil, nil, nil, nil), store, cmdQueue
}

func TestHTTPServer_Health(t *testing.T) {
	srv, _, _ := newTestHTTPServer()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, rec.Code)
	}

	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	tests := []struct{ key, want string }{
		{"status", "healthy"},
		{"version", version.Version},
	}
	for _, tt := range tests {
		if resp[tt.key] == "" || resp[tt.key] != tt.want {
			t.Errorf("%s = %q, want %q", tt.key, resp[tt.key], tt.want)
		}
	}
}

func TestHTTPServer_ListClusters_Empty(t *testing.T) {
	srv, _, _ := newTestHTTPServer()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, rec.Code)
	}

	var resp map[string][]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	clusters, ok := resp["clusters"]
	if !ok {
		t.Error("expected 'clusters' key in response")
	}
	if len(clusters) != 0 {
		t.Errorf("expected empty clusters list, got %d items", len(clusters))
	}
}

func TestHTTPServer_ListClusters_WithConnectors(t *testing.T) {
	srv, store, _ := newTestHTTPServer()

	// Register some connectors
	store.Register(&ConnectorInfo{
		ID:          "connector-1",
		ClusterName: "production",
	})
	store.Register(&ConnectorInfo{
		ID:          "connector-2",
		ClusterName: "staging",
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, rec.Code)
	}

	var resp struct {
		Clusters []ClusterResponse `json:"clusters"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if len(resp.Clusters) != 2 {
		t.Fatalf("expected 2 clusters, got %d", len(resp.Clusters))
	}

	// Check that cluster data is returned
	foundProduction := false
	foundStaging := false
	for _, c := range resp.Clusters {
		if c.Name == "production" {
			foundProduction = true
			if c.Status != ConnectorStatusConnected {
				t.Errorf("expected status %q, got %q", ConnectorStatusConnected, c.Status)
			}
		}
		if c.Name == "staging" {
			foundStaging = true
		}
	}

	if !foundProduction {
		t.Error("expected to find 'production' cluster")
	}
	if !foundStaging {
		t.Error("expected to find 'staging' cluster")
	}
}

// getPodsBody is a valid exec body: the body is parsed before the cluster is
// looked up, so a disconnected cluster's refusal can audit the command.
var getPodsBody = []byte(`{"command":["get","pods"]}`)

func TestHTTPServer_ExecCommand_ClusterNotFound(t *testing.T) {
	srv, _, _ := newTestHTTPServer()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/nonexistent/exec", bytes.NewReader(getPodsBody))
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("expected status %d, got %d", http.StatusNotFound, rec.Code)
	}

	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if resp["error"] != "cluster not found" {
		t.Errorf("expected error='cluster not found', got %q", resp["error"])
	}
}

// A cluster whose connector was dropped by token revocation reads disconnected,
// as `kb clusters list` shows it, not unknown.
func TestHTTPServer_ExecCommand_RevokedCluster(t *testing.T) {
	srv, store, _ := newTestHTTPServer()
	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "test-cluster", TokenID: "tok-1"})
	store.DropByToken("tok-1")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/test-cluster/exec", bytes.NewReader(getPodsBody))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	var resp map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != http.StatusServiceUnavailable || resp["error"] != "cluster connector is disconnected" {
		t.Fatalf("got %d %q, want 503 'cluster connector is disconnected'", rec.Code, resp["error"])
	}
}

func TestHTTPServer_ExecCommand_ConnectorDisconnected(t *testing.T) {
	srv, store, _ := newTestHTTPServer()

	// Register a disconnected connector
	store.Register(&ConnectorInfo{
		ID:          "connector-1",
		ClusterName: "test-cluster",
	})
	// Manually set status to disconnected
	store.mu.Lock()
	store.connectors["connector-1"].Status = ConnectorStatusDisconnected
	store.mu.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/test-cluster/exec", bytes.NewReader(getPodsBody))
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected status %d, got %d", http.StatusServiceUnavailable, rec.Code)
	}

	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if resp["error"] != "cluster connector is disconnected" {
		t.Errorf("expected error='cluster connector is disconnected', got %q", resp["error"])
	}
}

func TestHTTPServer_ExecCommand_InvalidRequest(t *testing.T) {
	srv, store, _ := newTestHTTPServer()

	// Register a connected connector
	store.Register(&ConnectorInfo{
		ID:          "connector-1",
		ClusterName: "test-cluster",
	})

	// Send request without body
	req := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/test-cluster/exec", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	// Should return 400 Bad Request for missing body
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, rec.Code)
	}
}

func TestHTTPServer_NotFound(t *testing.T) {
	srv, _, _ := newTestHTTPServer()
	req := httptest.NewRequest(http.MethodGet, "/nonexistent", nil)
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("expected status %d, got %d", http.StatusNotFound, rec.Code)
	}
}

func TestBodyLimitMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(bodyLimitMiddleware(16))
	r.POST("/x", func(c *gin.Context) {
		_, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.Status(http.StatusRequestEntityTooLarge)
			return
		}
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, "/x", bytes.NewReader(make([]byte, 1024)))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("code=%d want 413", w.Code)
	}
}

// newCapabilityTestServer serves cluster "prod" through connector a1 with the given
// capabilities. No connector stream is open, so a session that slips past the gate
// fails with a different message.
func newCapabilityTestServer(t *testing.T, caps []string) (*HTTPServer, *CommandQueue, *SessionManager, string) {
	t.Helper()
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: caps})
	queue, sm := NewCommandQueue(), NewSessionManager(10)
	srv := NewHTTPServer(connectors, queue, NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), nil, nil, sm, jm)
	token, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "u1", Email: "alice@x"})
	return srv, queue, sm, token
}

func TestExec_RefusesConnectorWithoutImpersonation(t *testing.T) {
	execBody, _ := json.Marshal(ExecRequest{Command: []string{"get", "pods"}, Timeout: 1})
	streamBody, _ := json.Marshal(ExecRequest{Command: []string{"logs", "-f", "web"}})
	tests := []struct {
		name string
		path string
		body []byte
	}{
		{"exec", "/api/v1/clusters/prod/exec", execBody},
		{"stream", "/api/v1/clusters/prod/stream", streamBody},
		{"exec attach", "/api/v1/clusters/prod/exec/attach?pod=web&command=sh", nil},
		{"port-forward", "/api/v1/clusters/prod/port-forward?pod=web&port=5432", nil},
	}
	const want = `{"error":"connector does not support impersonation: upgrade the connector for cluster prod","kind":"cluster_unavailable"}`
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, queue, sm, token := newCapabilityTestServer(t, nil)
			req, _ := http.NewRequest(http.MethodPost, tt.path, bytes.NewReader(tt.body))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			if w.Code != http.StatusServiceUnavailable || w.Body.String() != want {
				t.Fatalf("got %d %s, want 503 %s", w.Code, w.Body.String(), want)
			}
			if len(queue.commands) != 0 || len(sm.sessions) != 0 {
				t.Errorf("nothing may be routed: %d queued, %d sessions", len(queue.commands), len(sm.sessions))
			}
		})
	}
}

func TestHTTPServer_UserTokenSignIn(t *testing.T) {
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	srv := NewHTTPServer(NewConnectorStore(), NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), nil, nil, nil, jm)
	user := &User{Email: "bot@x.io", Name: "bot", PasswordHash: "x", IsActive: true, SignIn: SignInToken}
	if err := store.CreateUser(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	valid, _, err := NewUserTokens(store, testPepper).Issue(context.Background(), user.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	seedClusterToken(t, store, "prod", "kbat_0123456789abcdef", nil)
	const invalid = `{"error":"invalid or expired token","kind":"unauthenticated"}`
	tests := []struct {
		name     string
		token    string
		wantCode int
		wantBody string
	}{
		{"valid user token", valid, http.StatusOK, ""},
		{"unknown user token", "kbu_unknown", http.StatusUnauthorized, invalid},
		{"bad jwt", "invalid.jwt.token", http.StatusUnauthorized, invalid},
		{"connector token", "kbat_0123456789abcdef", http.StatusUnauthorized,
			`{"error":"this is a connector token: it connects a cluster and cannot be used to sign in","kind":"unauthenticated"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil)
			req.Header.Set("Authorization", "Bearer "+tt.token)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			if w.Code != tt.wantCode || (tt.wantBody != "" && w.Body.String() != tt.wantBody) {
				t.Fatalf("got %d %s, want %d %s", w.Code, w.Body.String(), tt.wantCode, tt.wantBody)
			}
		})
	}
}

// Every /auth and /api/v1 response may carry a session, a user token or a
// connector token, so none may be cached, refusals included.
func TestSecretResponsesAreNotCached(t *testing.T) {
	db := newTestStore(t)
	hash, _ := auth.HashPassword("long-enough-pass")
	db.CreateUser(context.Background(), &User{ID: "a1", Email: "root@x.io", Name: "r", PasswordHash: hash, IsActive: true, IsAdmin: true})
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	srv := NewHTTPServer(NewConnectorStore(), NewCommandQueue(), NewAuthHandlers(db, jm, time.Hour),
		NewAdminHandlers(db, testPepper, NewConnectorStore()), nil, nil, nil, jm)
	admin, _ := jm.GenerateAccessToken(&auth.UserClaims{UserID: "a1", Email: "root@x.io", IsAdmin: true})
	tests := []struct {
		name, method, path, bearer, body string
		wantCode                         int
	}{
		{"login", "POST", "/auth/login", "", `{"email":"root@x.io","password":"long-enough-pass"}`, http.StatusOK},
		{"refresh refused", "POST", "/auth/refresh", "", `{"refresh_token":"nope"}`, http.StatusUnauthorized},
		{"admin api without a session", "GET", "/api/v1/admin/users", "", "", http.StatusUnauthorized},
		{"connector token create", "POST", "/api/v1/admin/connector-tokens", admin, `{"cluster_name":"prod"}`, http.StatusCreated},
		{"user token create", "POST", "/api/v1/admin/users", admin, `{"email":"bot@x.io","name":"b","token":true}`, http.StatusCreated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			if tt.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tt.bearer)
			}
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			if w.Code != tt.wantCode || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("got %d with Cache-Control %q, want %d with no-store: %s", w.Code, w.Header().Get("Cache-Control"), tt.wantCode, w.Body.String())
			}
		})
	}
}

// A connector dropped because its token was revoked says so, and keeps the
// heartbeat it last sent, instead of looking like one that never connected.
func TestAdminClusters_RevokedTokenIsNamed(t *testing.T) {
	db := newTestStore(t)
	db.CreateCluster(context.Background(), &Cluster{Name: "c1"})
	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "c1", TokenID: "t1"})
	seen, _ := connectors.Get("a1")
	connectors.DropByToken("t1")
	srv := NewHTTPServer(connectors, NewCommandQueue(), nil, NewAdminHandlers(db, testPepper, connectors), nil, nil, nil, nil)

	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/clusters", nil))
	var out struct {
		Clusters []AdminCluster `json:"clusters"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Clusters) != 1 {
		t.Fatalf("clusters = %s", w.Body.String())
	}
	got := out.Clusters[0]
	if got.Status != ConnectorStatusDisconnected || !got.TokenRevoked || got.LastHeartbeat == nil || !got.LastHeartbeat.Equal(seen.LastSeen) {
		t.Fatalf("cluster = %+v, want disconnected, token revoked, last heartbeat %v", got, seen.LastSeen)
	}
	connectors.Register(&ConnectorInfo{ID: "a2", ClusterName: "c1", TokenID: "t2"})
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/clusters", nil))
	out.Clusters = nil
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Clusters) != 1 || out.Clusters[0].TokenRevoked {
		t.Error("a connector that registered again is still marked revoked")
	}
}

// A session JWT is only as good as its account: deleting, disabling or
// demoting the account takes effect on the next request, not at expiry.
func TestSessionFollowsTheAccount(t *testing.T) {
	tests := []struct {
		name     string
		change   func(db *SQLiteStore, u *User)
		path     string
		wantCode int
	}{
		{"unchanged admin", func(*SQLiteStore, *User) {}, "/api/v1/admin/users", http.StatusOK},
		{"deleted", func(db *SQLiteStore, u *User) { db.DeleteUser(context.Background(), u.ID) }, "/api/v1/clusters", http.StatusUnauthorized},
		{"disabled", func(db *SQLiteStore, u *User) { u.IsActive = false; db.UpdateUser(context.Background(), u) }, "/api/v1/clusters", http.StatusUnauthorized},
		{"no longer admin", func(db *SQLiteStore, u *User) { u.IsAdmin = false; db.UpdateUser(context.Background(), u) }, "/api/v1/admin/users", http.StatusForbidden},
		{"no longer admin, still a user", func(db *SQLiteStore, u *User) { u.IsAdmin = false; db.UpdateUser(context.Background(), u) }, "/api/v1/clusters", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newTestStore(t)
			jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
			srv := NewHTTPServer(NewConnectorStore(), NewCommandQueue(), NewAuthHandlers(db, jm, time.Hour),
				NewAdminHandlers(db, testPepper, NewConnectorStore()), nil, nil, nil, jm)
			u := &User{Email: "root@x.io", Name: "r", PasswordHash: "h", IsActive: true, IsAdmin: true}
			db.CreateUser(context.Background(), u)
			tok, _ := jm.GenerateAccessToken(&auth.UserClaims{UserID: u.ID, Email: u.Email, IsAdmin: true})
			tt.change(db, u)
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			if w.Code != tt.wantCode {
				t.Fatalf("got %d, want %d: %s", w.Code, tt.wantCode, w.Body.String())
			}
		})
	}
}
