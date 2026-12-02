package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/why-xn/kbridge/internal/auth"
)

// newMeServer is a full HTTP server with a policy, a password user alice and
// a token user bot; it returns a bearer for each.
func newMeServer(t *testing.T, policy *PolicyEngine) (srv *HTTPServer, alice, bot string) {
	t.Helper()
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	ah := NewAdminHandlers(store, testPepper, nil)
	ah.SetPolicy(policy)
	srv = NewHTTPServer(NewConnectorStore(), NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour), ah, policy, nil, nil, jm)
	a := &User{Email: "alice@corp.com", Name: "Alice", PasswordHash: "h", IsActive: true, SignIn: SignInPassword}
	b := &User{Email: "bot@dev.corp.com", Name: "Bot", PasswordHash: "h", IsActive: true, SignIn: SignInToken}
	for _, u := range []*User{a, b} {
		if err := store.CreateUser(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	alice, _ = jm.GenerateAccessToken(&auth.UserClaims{UserID: a.ID, Email: a.Email, Name: a.Name})
	bot, _, err := ah.tokens.Issue(context.Background(), b.ID, 7)
	if err != nil {
		t.Fatal(err)
	}
	return srv, alice, bot
}

func getAs(srv *HTTPServer, path, bearer string) *httptest.ResponseRecorder {
	req, _ := http.NewRequest("GET", path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func TestMe(t *testing.T) {
	srv, alice, bot := newMeServer(t, engineFor(t, samplePolicy))
	tests := []struct {
		name, path, bearer string
		wantCode           int
		want               map[string]any
	}{
		{"password user", "/api/v1/me", alice, http.StatusOK,
			map[string]any{"email": "alice@corp.com", "name": "Alice", "sign_in": "password", "default_role": false}},
		{"query cannot pick another user", "/api/v1/me?email=bot@dev.corp.com&id=x", alice, http.StatusOK,
			map[string]any{"email": "alice@corp.com"}},
		{"token user", "/api/v1/me", bot, http.StatusOK,
			map[string]any{"email": "bot@dev.corp.com", "name": "Bot", "sign_in": "token", "default_role": false}},
		{"no credentials", "/api/v1/me", "", http.StatusUnauthorized, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := getAs(srv, tt.path, tt.bearer)
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
			var got map[string]any
			json.Unmarshal(w.Body.Bytes(), &got)
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v (body %s)", k, got[k], v, w.Body.String())
				}
			}
		})
	}
	assertMeDetail(t, srv, alice, bot)
}

func assertMeDetail(t *testing.T, srv *HTTPServer, alice, bot string) {
	t.Helper()
	var a, b struct {
		Roles          []string        `json:"roles"`
		Access         []AccessSummary `json:"access"`
		TokenExpiresAt *time.Time      `json:"token_expires_at"`
	}
	json.Unmarshal(getAs(srv, "/api/v1/me", alice).Body.Bytes(), &a)
	json.Unmarshal(getAs(srv, "/api/v1/me", bot).Body.Bytes(), &b)
	if len(a.Roles) != 1 || a.Roles[0] != "admin" || len(a.Access) == 0 || a.TokenExpiresAt != nil {
		t.Errorf("alice = %+v", a)
	}
	if len(b.Roles) != 1 || b.Roles[0] != "developer" || b.TokenExpiresAt == nil {
		t.Fatalf("bot = %+v", b)
	}
	if d := time.Until(*b.TokenExpiresAt) - 7*24*time.Hour; d > time.Minute || d < -time.Minute {
		t.Errorf("bot token_expires_at %v, want about 7 days", b.TokenExpiresAt)
	}
}

func TestMe_NoPolicy(t *testing.T) {
	srv, alice, _ := newMeServer(t, nil)
	var got map[string]any
	json.Unmarshal(getAs(srv, "/api/v1/me", alice).Body.Bytes(), &got)
	for _, k := range []string{"roles", "access"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s must be omitted without a policy: %v", k, got)
		}
	}
}

func TestPolicyView_Route(t *testing.T) {
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	withPolicy, alice, bot := newMeServer(t, engineFor(t, samplePolicy))
	noPolicy, _, _ := newMeServer(t, nil)
	admin, _ := mintSession(t, withPolicy.adminHandlers.store, jm, &auth.UserClaims{UserID: "a", Email: "admin@x.io", IsAdmin: true})
	mintSession(t, noPolicy.adminHandlers.store, jm, &auth.UserClaims{UserID: "a", Email: "admin@x.io", IsAdmin: true})
	tests := []struct {
		name      string
		srv       *HTTPServer
		bearer    string
		wantCode  int
		wantRoles int
	}{
		{"admin", withPolicy, admin, http.StatusOK, 3},
		{"password user", withPolicy, alice, http.StatusForbidden, 0},
		{"token user", withPolicy, bot, http.StatusForbidden, 0},
		{"admin, rbac off", noPolicy, admin, http.StatusOK, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := getAs(tt.srv, "/api/v1/admin/policy", tt.bearer)
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
			var v PolicyView
			json.Unmarshal(w.Body.Bytes(), &v)
			if tt.wantCode == http.StatusOK && (len(v.Roles) != tt.wantRoles || v.Roles == nil) {
				t.Errorf("roles %+v, want %d", v.Roles, tt.wantRoles)
			}
		})
	}
}

// TestMeShowsTheCallersOwnTokenExpiry pins the grace period: a caller still on
// the retiring token sees when that token ends, not the new one's expiry.
func TestMeShowsTheCallersOwnTokenExpiry(t *testing.T) {
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	ah := NewAdminHandlers(store, testPepper, nil)
	srv := NewHTTPServer(NewConnectorStore(), NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour), ah, nil, nil, nil, jm)
	b := &User{Email: "bot@dev.corp.com", Name: "Bot", PasswordHash: "h", IsActive: true, SignIn: SignInToken}
	if err := store.CreateUser(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	old, _, _ := ah.tokens.Issue(context.Background(), b.ID, 7)
	fresh, _, err := ah.tokens.Rotate(context.Background(), b.ID, 30, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, bearer string
		want         time.Duration
	}{{"retiring token", old, 2 * time.Hour}, {"new token", fresh, 30 * 24 * time.Hour}} {
		t.Run(tt.name, func(t *testing.T) {
			var got struct {
				TokenExpiresAt *time.Time `json:"token_expires_at"`
			}
			json.Unmarshal(getAs(srv, "/api/v1/me", tt.bearer).Body.Bytes(), &got)
			if got.TokenExpiresAt == nil {
				t.Fatal("no token_expires_at")
			}
			if d := time.Until(*got.TokenExpiresAt) - tt.want; d > time.Minute || d < -time.Minute {
				t.Errorf("token_expires_at %v, want in about %v", got.TokenExpiresAt, tt.want)
			}
		})
	}
}

// samplePolicy has three roles and two bindings, one of them a pattern.

const samplePolicy = `
default: viewer
roles:
  - name: admin
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["*"]
  - name: developer
    rules:
      - clusters: ["dev-*", "staging"]
        namespaces: ["*"]
        resources: ["pods", "deployments"]
        verbs: ["get", "list", "logs", "apply"]
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get", "list"]
bindings:
  - subject: alice@corp.com
    roles: ["admin"]
  - subject: "*@dev.corp.com"
    roles: ["developer"]
`
