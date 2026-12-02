package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func init() {
	gin.SetMode(gin.TestMode)
}

func TestAuthMiddleware(t *testing.T) {
	jm := NewJWTManager("test-secret-at-least-32-chars!!", 24*time.Hour)

	tests := []struct {
		name       string
		authHeader string
		wantCode   int
	}{
		{"no header", "", http.StatusUnauthorized},
		{"invalid format", "Basic abc123", http.StatusUnauthorized},
		{"invalid token", "Bearer invalid.jwt.token", http.StatusUnauthorized},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, r := gin.CreateTestContext(w)

			r.Use(AuthMiddleware(jm, nil))
			r.GET("/test", func(c *gin.Context) {
				c.Status(http.StatusOK)
			})

			c.Request, _ = http.NewRequest("GET", "/test", nil)
			if tt.authHeader != "" {
				c.Request.Header.Set("Authorization", tt.authHeader)
			}
			r.ServeHTTP(w, c.Request)

			if w.Code != tt.wantCode {
				t.Errorf("expected %d, got %d", tt.wantCode, w.Code)
			}
		})
	}
}

func TestAuthMiddleware_ValidToken(t *testing.T) {
	jm := NewJWTManager("test-secret-at-least-32-chars!!", 24*time.Hour)
	claims := &UserClaims{
		UserID:  "user-123",
		Email:   "test@example.com",
		Name:    "Test User",
		IsAdmin: true,
	}
	token, _ := jm.GenerateAccessToken(claims)

	w := httptest.NewRecorder()
	_, r := gin.CreateTestContext(w)

	var gotClaims *UserClaims
	r.Use(AuthMiddleware(jm, nil))
	r.GET("/test", func(c *gin.Context) {
		gotClaims = GetUserFromContext(c)
		c.Status(http.StatusOK)
	})

	req, _ := http.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if gotClaims == nil {
		t.Fatal("expected claims in context")
	}
	if gotClaims.UserID != "user-123" {
		t.Errorf("expected user-123, got %q", gotClaims.UserID)
	}
}

// fakeTokens is a TokenAuthenticator that records what it was offered.
type fakeTokens struct {
	claims  *UserClaims
	err     error
	offered string
	// session is what CheckSession answers for a JWT; nil keeps its claims.
	session    *UserClaims
	sessionErr error
}

func (f *fakeTokens) CheckSession(_ context.Context, c *UserClaims) (*UserClaims, error) {
	if f.sessionErr != nil {
		return nil, f.sessionErr
	}
	if f.session != nil {
		return f.session, nil
	}
	return c, nil
}

func (f *fakeTokens) AuthenticateToken(_ context.Context, token string) (*UserClaims, error) {
	f.offered = token
	return f.claims, f.err
}

func TestAuthMiddleware_UserToken(t *testing.T) {
	jm := NewJWTManager("test-secret-at-least-32-chars!!", 24*time.Hour)
	jwtToken, _ := jm.GenerateAccessToken(&UserClaims{UserID: "jwt-user"})
	expired, _ := NewJWTManager("test-secret-at-least-32-chars!!", -time.Hour).GenerateAccessToken(&UserClaims{UserID: "old"})
	tokenUser := &UserClaims{UserID: "bot", TokenOnly: true}
	connector := &WrongTokenKindError{Err: errors.New("this is a connector token: it connects a cluster and cannot be used to sign in")}
	const invalid = `{"error":"invalid or expired token","kind":"unauthenticated"}`

	tests := []struct {
		name        string
		token       string
		ta          *fakeTokens
		wantCode    int
		wantBody    string
		wantUser    string
		wantOffered bool
	}{
		{"valid jwt", jwtToken, &fakeTokens{}, http.StatusOK, "", "jwt-user", false},
		{"user token", "kbu_abc", &fakeTokens{claims: tokenUser}, http.StatusOK, "", "bot", true},
		{"connector token reaches lookup", "kbat_abc", &fakeTokens{err: connector}, http.StatusUnauthorized,
			`{"error":"this is a connector token: it connects a cluster and cannot be used to sign in","kind":"unauthenticated"}`, "", true},
		{"rejected user token", "kbu_abc", &fakeTokens{err: errors.New("invalid user token")}, http.StatusUnauthorized, invalid, "", true},
		{"expired jwt not offered", expired, &fakeTokens{claims: tokenUser}, http.StatusUnauthorized, invalid, "", false},
		{"bad jwt", "invalid.jwt.token", &fakeTokens{err: errors.New("invalid user token")}, http.StatusUnauthorized, invalid, "", true},
		{"no authenticator", "kbu_abc", nil, http.StatusUnauthorized, invalid, "", false},
		{"jwt of a deleted or disabled account", jwtToken, &fakeTokens{sessionErr: errors.New("user deleted")}, http.StatusUnauthorized, invalid, "", false},
		{"jwt claims come from the account now", jwtToken, &fakeTokens{session: &UserClaims{UserID: "now"}}, http.StatusOK, "", "now", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ta TokenAuthenticator
			if tt.ta != nil {
				ta = tt.ta
			}
			code, body, got := serveAuth(jm, ta, tt.token)
			if code != tt.wantCode || (tt.wantBody != "" && body != tt.wantBody) {
				t.Fatalf("got %d %s, want %d %s", code, body, tt.wantCode, tt.wantBody)
			}
			if tt.wantUser != "" && (got == nil || got.UserID != tt.wantUser || got.TokenOnly != (tt.wantUser == "bot")) {
				t.Errorf("claims = %+v, want user %s", got, tt.wantUser)
			}
			if tt.ta != nil && (tt.ta.offered != "") != tt.wantOffered {
				t.Errorf("offered = %q, want offered %v", tt.ta.offered, tt.wantOffered)
			}
		})
	}
}

// serveAuth runs one request with the bearer token through AuthMiddleware.
func serveAuth(jm *JWTManager, ta TokenAuthenticator, token string) (int, string, *UserClaims) {
	w := httptest.NewRecorder()
	_, r := gin.CreateTestContext(w)
	var got *UserClaims
	r.Use(AuthMiddleware(jm, ta))
	r.GET("/test", func(c *gin.Context) {
		got = GetUserFromContext(c)
		c.Status(http.StatusOK)
	})
	req, _ := http.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String(), got
}

func TestAdminRequired(t *testing.T) {
	tests := []struct {
		name      string
		isAdmin   bool
		tokenOnly bool
		wantCode  int
	}{
		{"admin flag true", true, false, http.StatusOK},
		{"token-only even with admin flag", true, true, http.StatusForbidden},
		{"admin flag false", false, false, http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			_, r := gin.CreateTestContext(w)

			r.Use(func(c *gin.Context) {
				c.Set(userContextKey, &UserClaims{
					UserID:  "user-123",
					IsAdmin: tt.isAdmin, TokenOnly: tt.tokenOnly,
				})
				c.Next()
			})
			r.Use(AdminRequired())
			r.GET("/test", func(c *gin.Context) {
				c.Status(http.StatusOK)
			})

			req, _ := http.NewRequest("GET", "/test", nil)
			r.ServeHTTP(w, req)

			if w.Code != tt.wantCode {
				t.Errorf("expected %d, got %d", tt.wantCode, w.Code)
			}
		})
	}
}

func TestAdminRequired_NoUser(t *testing.T) {
	w := httptest.NewRecorder()
	_, r := gin.CreateTestContext(w)

	r.Use(AdminRequired())
	r.GET("/test", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	req, _ := http.NewRequest("GET", "/test", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", w.Code)
	}
}

func TestGetUserFromContext_NoUser(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if got := GetUserFromContext(c); got != nil {
		t.Error("expected nil when no user in context")
	}
}
