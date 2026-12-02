package controlplane

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/why-xn/kbridge/internal/auth"
)

// Every error the API answers carries a kind, whatever the route and whoever
// asks: no session, the admin, a token user; a malformed or oversized body.
func TestEveryAPIErrorHasAKind(t *testing.T) {
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	store := newTestStore(t)
	srv := NewHTTPServer(NewConnectorStore(), NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), nil, nil, NewSessionManager(10), jm)
	admin, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "a1", Email: "admin@x", IsAdmin: true})
	bot, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "b1", Email: "bot@x", TokenOnly: true})
	bodies := []string{"{", `{"password":"short","current_password":"x","email":"","name":""}`, `{"a":"` + strings.Repeat("x", 1<<20) + `"}`}
	for _, r := range srv.router.Routes() {
		if !strings.HasPrefix(r.Path, "/auth") && !strings.HasPrefix(r.Path, "/api") {
			continue
		}
		path := strings.NewReplacer(":name", "nope", ":id", "nope").Replace(r.Path) + "?from=bad&limit=-1"
		for _, token := range []string{"", admin, bot} {
			for _, body := range bodies {
				req := httptest.NewRequest(r.Method, path, bytes.NewBufferString(body))
				req.Header.Set("Content-Type", "application/json")
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				srv.Handler().ServeHTTP(w, req)
				var got struct{ Error, Kind string }
				if w.Code >= 400 && (json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Kind == "") {
					t.Errorf("%s %s: %d %s, want a kind", r.Method, r.Path, w.Code, strings.TrimSpace(w.Body.String()))
				}
			}
		}
	}
}

// A malformed body is refused naming what is wrong: the field, not a bare
// "invalid request". A rotate with no body takes the documented defaults.
func TestRequestErrorsNameTheField(t *testing.T) {
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	store := newTestStore(t)
	srv := NewHTTPServer(NewConnectorStore(), NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), nil, nil, NewSessionManager(10), jm)
	admin, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "a1", Email: "admin@x", IsAdmin: true})
	tests := []struct{ method, path, body, want string }{
		{"POST", "/api/v1/admin/connector-tokens", `{"cluster_name":""}`, "invalid request: cluster_name is required"},
		{"POST", "/api/v1/admin/connector-tokens", `{}`, "invalid request: cluster_name is required"},
		{"POST", "/api/v1/admin/users", `{"email":"a@x.com","name":""}`, "invalid request: name is required"},
		{"POST", "/api/v1/admin/users", `{"email":1}`, "invalid request: email must be a string"},
		{"POST", "/api/v1/admin/users", `{`, "invalid request: the body is not a JSON object"},
		{"POST", "/auth/login", ``, "invalid request: the body is empty; send a JSON object"},
		{"POST", "/api/v1/clusters/c/exec", `{"command":"get"}`, "invalid request: command must be a []string"},
		{"POST", "/api/v1/auth/change-password", `{"a":"` + strings.Repeat("x", 1<<20) + `"}`, "invalid request: http: request body too large"},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(tt.method, tt.path, bytes.NewBufferString(tt.body))
		req.Header.Set("Authorization", "Bearer "+admin)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		var got struct{ Error, Kind string }
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != 400 || got.Error != tt.want || got.Kind != "usage" {
			t.Errorf("%s %s %.40q: %d %+v, want 400 usage %q", tt.method, tt.path, tt.body, w.Code, got, tt.want)
		}
	}
	create := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewBufferString(`{"email":"bot@x.com","name":"bot","token":true}`))
	create.Header.Set("Authorization", "Bearer "+admin)
	cw := httptest.NewRecorder()
	srv.Handler().ServeHTTP(cw, create)
	var bot struct{ ID string }
	if json.Unmarshal(cw.Body.Bytes(), &bot) != nil || bot.ID == "" {
		t.Fatalf("creating a token user: %d %s", cw.Code, cw.Body.String())
	}
	req := httptest.NewRequest("POST", "/api/v1/admin/users/"+bot.ID+"/token", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != 200 && w.Code != 201 {
		t.Errorf("rotate with no body: %d %s, want the defaults", w.Code, w.Body.String())
	}
}

// An audit status filter nothing can match is refused, naming the statuses.
func TestAuditStatusFilterRefusesUnknown(t *testing.T) {
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	store := newTestStore(t)
	srv := NewHTTPServer(NewConnectorStore(), NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), nil, nil, NewSessionManager(10), jm)
	admin, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "a1", Email: "admin@x", IsAdmin: true})
	for status, want := range map[string]int{"bogus": 400, "denied": 200, "": 200} {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit?status="+status, nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != want || (want == 400 && !strings.Contains(w.Body.String(), "success, failed, denied, refused, blocked, timeout, canceled, grant-requested")) {
			t.Errorf("status=%q: %d %s, want %d", status, w.Code, w.Body.String(), want)
		}
	}
}

func TestCheckEmail(t *testing.T) {
	long := strings.Repeat("a", 243) + "@example.com" // 255 characters
	for email, want := range map[string]string{
		"dev@example.com": "", "dev@localhost": "email must look like name@example.com",
		long[1:]: "", long: "email must be at most 254 characters",
	} {
		err := checkEmail(email)
		if (err == nil) != (want == "") || (err != nil && err.Error() != want) {
			t.Errorf("checkEmail(%.20q…) = %v, want %q", email, err, want)
		}
	}
}
