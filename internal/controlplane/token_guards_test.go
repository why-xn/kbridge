package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/auth"
)

func tokenOnlyClaims(id string) *auth.UserClaims {
	return &auth.UserClaims{UserID: id, TokenOnly: true}
}

func TestTokenOnlyUser_AuthHandlers(t *testing.T) {
	ah, store := newTestAuthHandlers(t)
	hash, _ := auth.HashPassword("password123")
	bot := &User{Email: "bot@x.io", Name: "bot", PasswordHash: hash, IsActive: true, SignIn: SignInToken}
	if err := store.CreateUser(context.Background(), bot); err != nil {
		t.Fatal(err)
	}
	seedTestUser(t, store)
	// A token user never gets a refresh token; one in the store anyway must not work.
	rt := &RefreshToken{UserID: bot.ID, TokenHash: hashToken("bot-refresh"), ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.CreateRefreshToken(context.Background(), rt); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		path     string
		h        gin.HandlerFunc
		body     map[string]string
		claims   *auth.UserClaims
		wantCode int
	}{
		{"login by token-only user, valid password", "/login", ah.HandleLogin,
			map[string]string{"email": "bot@x.io", "password": "password123"}, nil, http.StatusUnauthorized},
		{"login, wrong password for a password user", "/login", ah.HandleLogin,
			map[string]string{"email": "test@example.com", "password": "nope"}, nil, http.StatusUnauthorized},
		{"refresh with a token-only user's stored refresh token", "/refresh", ah.HandleRefresh,
			map[string]string{"refresh_token": "bot-refresh"}, nil, http.StatusUnauthorized},
		{"change password with token-only claims", "/change", ah.HandleChangePassword,
			map[string]string{"current_password": "password123", "new_password": "newpass456"}, tokenOnlyClaims(bot.ID), http.StatusForbidden},
		{"logout with token-only claims", "/logout", ah.HandleLogout,
			map[string]string{"refresh_token": "x"}, tokenOnlyClaims(bot.ID), http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := json.Marshal(tt.body)
			w := postWithClaims(tt.path, tt.h, body, tt.claims)
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
		})
	}

	t.Run("token-only login body equals wrong-password body", func(t *testing.T) {
		a := postWithClaims("/login", ah.HandleLogin, []byte(`{"email":"bot@x.io","password":"password123"}`), nil)
		b := postWithClaims("/login", ah.HandleLogin, []byte(`{"email":"test@example.com","password":"nope"}`), nil)
		if a.Body.String() != b.Body.String() {
			t.Errorf("bodies differ: %s vs %s", a.Body.String(), b.Body.String())
		}
	})
}

func postWithClaims(path string, h gin.HandlerFunc, body []byte, claims *auth.UserClaims) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	_, r := gin.CreateTestContext(w)
	r.Use(func(c *gin.Context) {
		if claims != nil {
			c.Set("user", claims)
		}
		c.Next()
	})
	r.POST(path, h)
	req, _ := http.NewRequest("POST", path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

func TestAdminHandler_UpdateUser_PasswordRules(t *testing.T) {
	ah, store := newTestAdminHandlers(t)
	tests := []struct {
		name     string
		signIn   string
		wantCode int
	}{
		{"password for a password user", SignInPassword, http.StatusOK},
		{"password for a token-only user", SignInToken, http.StatusBadRequest},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := &User{Email: string(rune('a'+i)) + "@x.io", Name: "n", PasswordHash: "h", IsActive: true, SignIn: tt.signIn}
			store.CreateUser(context.Background(), u)
			body, _ := json.Marshal(updateUserRequest{Password: ptr("brand-new-pass")})
			w := doRequest(t, "PUT", "/u/:id", ah.HandleUpdateUser, "PUT", "/u/"+u.ID, body)
			if w.Code != tt.wantCode {
				t.Fatalf("want %d, got %d: %s", tt.wantCode, w.Code, w.Body.String())
			}
			got, _ := store.GetUserByID(context.Background(), u.ID)
			if changed := got.PasswordHash != "h"; changed != (tt.wantCode == http.StatusOK) {
				t.Errorf("password changed = %v", changed)
			}
		})
	}
}

func TestGRPCServer_Register_UserToken(t *testing.T) {
	srv, _, _ := newTestGRPCServer(t)
	f := &tokenFixture{store: srv.authn.store.(*SQLiteStore)}
	f.ut = NewUserTokens(f.store, testPepper)
	f.user = f.addUser(t, "bot@x.io", SignInToken, false)
	plain := f.issue(t)

	resp, err := srv.Register(context.Background(), &connectorpb.RegisterRequest{ConnectorToken: plain, ClusterName: testClusterName})
	if err != nil {
		t.Fatal(err)
	}
	const want = "this is a user token: it signs in a user and cannot connect a cluster"
	if resp.Success || resp.ErrorMessage != want {
		t.Errorf("got success=%v message=%q", resp.Success, resp.ErrorMessage)
	}
}
