package controlplane

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/why-xn/kbridge/internal/auth"
)

// Every route that reads a JSON body caps it at 1 MiB.
func TestBodyLimit_AuthRoutes(t *testing.T) {
	srv, jm := newRBACTestServer(t, "default: r\nroles:\n  - name: r\n    rules: []\n")
	token, err := mintSession(t, srv.adminHandlers.store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 2<<20)
	for path, body := range map[string]any{
		"/api/v1/auth/logout":          map[string]string{"refresh_token": big},
		"/api/v1/auth/change-password": map[string]string{"current_password": big, "new_password": "a-new-password-1"},
	} {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s with a 2 MiB body: want 400, got %d: %s", path, w.Code, w.Body.String())
		}
	}
}
