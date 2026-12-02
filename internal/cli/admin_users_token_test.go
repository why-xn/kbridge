package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const usersBody = `{"users":[{"id":"u1","email":"bot@corp.com","name":"Bot","is_active":true,"sign_in":"token","token_expires_at":"2026-12-31T10:00:00Z","retiring_token_prefix":"kbu_Old1","retiring_token_ends_at":"2026-12-02T09:30:00Z"},{"id":"u2","email":"a@corp.com","name":"A","is_active":true,"sign_in":"password"}]}`

// kbRun runs kb against a fake control plane that answers "METHOD /path" from
// routes (status, body) and records each request body.
func kbRun(t *testing.T, routes map[string][2]string, args ...string) (code int, stdout, stderr string, bodies []string) {
	t.Helper()
	resetFlags(rootCmd)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		route, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			route = [2]string{"404", `{}`}
		}
		w.WriteHeader(map[string]int{"200": 200, "201": 201, "204": 204, "400": 400, "401": 401, "404": 404}[route[0]])
		_, _ = io.WriteString(w, route[1])
	}))
	defer srv.Close()
	var errBuf bytes.Buffer
	stdout = captureStdout(t, func() { code = run(args, tokenEnv(t, srv.URL, nil), &errBuf) })
	return code, stdout, errBuf.String(), bodies
}

// resetFlags puts every flag back to its default: cobra keeps values between runs.
func resetFlags(c *cobra.Command) {
	c.Flags().VisitAll(func(f *pflag.Flag) { _ = f.Value.Set(f.DefValue); f.Changed = false })
	for _, sub := range c.Commands() {
		resetFlags(sub)
	}
}

func TestUsersCreateToken(t *testing.T) {
	routes := map[string][2]string{"POST /api/v1/admin/users": {"201", `{"id":"u9","email":"bot@corp.com","name":"Bot","sign_in":"token","token":"kbu_secret","token_prefix":"kbu_secr","token_expires_at":"2026-12-31T10:00:00Z"}`}}
	create := []string{"admin", "users", "create", "--email", "bot@corp.com", "--name", "Bot"}
	t.Run("prints the token once", func(t *testing.T) {
		code, out, _, bodies := kbRun(t, routes, append(create, "--token", "--expires-in-days", "7")...)
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
		for _, w := range []string{"kbu_secret", "Store it now", "KBRIDGE_URL=http", "KBRIDGE_TOKEN=kbu_secret", "expires at 2026-12-31 10:00 UTC", "Cluster access starts within a minute of creating the user."} {
			if !strings.Contains(out, w) {
				t.Errorf("output missing %q:\n%s", w, out)
			}
		}
		if strings.Count(out, "kbu_secret") != 2 || !strings.Contains(bodies[0], `"token":true`) || !strings.Contains(bodies[0], `"expires_in_days":7`) {
			t.Errorf("token shown %d times, body %s", strings.Count(out, "kbu_secret"), bodies[0])
		}
	})
	t.Run("negative expiry is sent for the server to refuse", func(t *testing.T) {
		_, _, _, bodies := kbRun(t, routes, append(create, "--token", "--expires-in-days", "-5")...)
		if len(bodies) != 1 || !strings.Contains(bodies[0], `"expires_in_days":-5`) {
			t.Errorf("bodies %q: want expires_in_days -5 sent", bodies)
		}
	})
	t.Run("token with password is a usage error", func(t *testing.T) {
		code, out, _, bodies := kbRun(t, routes, append(create, "--token", "--password", "x")...)
		if code != 10 || out != "" || len(bodies) != 0 {
			t.Errorf("exit %d stdout %q requests %d", code, out, len(bodies))
		}
	})
}

func TestTokenRotateRevoke(t *testing.T) {
	routes := map[string][2]string{
		"GET /api/v1/admin/users":             {"200", usersBody},
		"POST /api/v1/admin/users/u1/token":   {"200", `{"token":"kbu_new","token_prefix":"kbu_new0","expires_at":"2027-01-01T00:00:00Z","retiring_token_prefix":"kbu_Old1","retiring_token_ends_at":"2026-12-02T09:30:00Z"}`},
		"DELETE /api/v1/admin/users/u1/token": {"204", ``},
	}
	rotate := []string{"admin", "users", "token", "rotate"}
	tests := []struct {
		name     string
		args     []string
		wantCode int
		want     []string
		wantBody string
	}{
		{"rotate with grace", append(rotate, "bot@corp.com", "--grace", "48h", "--expires-in-days", "10"), 0, []string{"kbu_new", "old token (kbu_Old1) stops working at 2026-12-02 09:30 UTC"}, `{"expires_in_days":10,"grace_hours":48}`},
		{"default grace is 24h", append(rotate, "bot@corp.com"), 0, []string{"kbu_new"}, `{"grace_hours":24}`},
		{"grace 0 allowed", append(rotate, "bot@corp.com", "--grace", "0"), 0, []string{"kbu_new"}, `{"grace_hours":0}`},
		{"partial hour", append(rotate, "bot@corp.com", "--grace", "90m"), 10, nil, ""},
		{"unknown email", append(rotate, "nobody@corp.com"), 10, nil, ""},
		{"revoke", []string{"admin", "users", "token", "revoke", "BOT@corp.com"}, 0, []string{"revoked"}, ""},
		{"json", append(rotate, "bot@corp.com", "-o", "json"), 0, []string{`"token": "kbu_new"`}, ""},
		{"negative expiry is sent for the server to refuse", append(rotate, "bot@corp.com", "--expires-in-days", "-5"), 0, nil, `"expires_in_days":-5`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, _, bodies := kbRun(t, routes, tt.args...)
			if code != tt.wantCode {
				t.Fatalf("exit %d, want %d", code, tt.wantCode)
			}
			for _, w := range tt.want {
				if !strings.Contains(out, w) {
					t.Errorf("output missing %q:\n%s", w, out)
				}
			}
			if tt.wantBody != "" && !strings.Contains(strings.Join(bodies, "|"), tt.wantBody) {
				t.Errorf("request bodies %q missing %s", bodies, tt.wantBody)
			}
		})
	}
	t.Run("grace 0 says the old token stopped", func(t *testing.T) {
		r := map[string][2]string{"GET /api/v1/admin/users": routes["GET /api/v1/admin/users"],
			"POST /api/v1/admin/users/u1/token": {"200", `{"token":"kbu_new","expires_at":"2027-01-01T00:00:00Z"}`}}
		_, out, _, _ := kbRun(t, r, append(rotate, "bot@corp.com", "--grace", "0h")...)
		if !strings.Contains(out, "old token stopped working now") {
			t.Errorf("output:\n%s", out)
		}
	})
}

func TestUsersListSignIn(t *testing.T) {
	_, out, _, _ := kbRun(t, map[string][2]string{"GET /api/v1/admin/users": {"200", usersBody}}, "admin", "users", "list")
	for _, w := range []string{"SIGN-IN", "token (expires 2026-12-31), old token ends 2026-12-02 09:30 UTC", "password"} {
		if !strings.Contains(out, w) {
			t.Errorf("output missing %q:\n%s", w, out)
		}
	}
}

func TestOutputJSON(t *testing.T) {
	tests := []struct {
		name  string
		route string
		body  string
		args  []string
	}{
		{"clusters list", "GET /api/v1/clusters", `{"clusters":[{"name":"p","status":"connected"}]}`, []string{"clusters", "list"}},
		{"users list", "GET /api/v1/admin/users", usersBody, []string{"admin", "users", "list"}},
		{"connector-tokens list", "GET /api/v1/admin/connector-tokens", `{"tokens":[]}`, []string{"admin", "connector-tokens", "list"}},
		{"audit", "GET /api/v1/admin/audit", `{"logs":[],"total":0}`, []string{"admin", "audit"}},
		{"rbac status", "GET /api/v1/admin/rbac/status", `{"clusters":[]}`, []string{"admin", "rbac", "status"}},
		{"whoami", "GET /api/v1/me", `{"email":"a@corp.com","name":"A","sign_in":"password"}`, []string{"whoami"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, _, _ := kbRun(t, map[string][2]string{tt.route: {"200", tt.body}}, append(tt.args, "-o", "json")...)
			var got, want any
			if code != 0 || json.Unmarshal([]byte(out), &got) != nil || json.Unmarshal([]byte(tt.body), &want) != nil {
				t.Fatalf("exit %d, stdout not json:\n%s", code, out)
			}
			if a, b := mustMarshal(got), mustMarshal(want); a != b {
				t.Errorf("stdout %s, want API body %s", a, b)
			}
			if code, out, _, _ = kbRun(t, nil, append(tt.args, "-o", "yaml")...); code != 10 || out != "" {
				t.Errorf("-o yaml: exit %d stdout %q, want usage failure", code, out)
			}
		})
	}
	t.Run("status", func(t *testing.T) {
		code, out, _, _ := kbRun(t, map[string][2]string{"GET /health": {"200", `{}`}}, "status", "-o", "json")
		var got map[string]any
		if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got["connected"] != true {
			t.Errorf("exit %d stdout %s", code, out)
		}
	})
}

func mustMarshal(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestConnectorTokenCreateNegativeExpiry(t *testing.T) {
	routes := map[string][2]string{"POST /api/v1/admin/connector-tokens": {"400", `{"error":"expires_in_days must be between 1 and 3650 days, or 0 or left out for a token that never expires"}`}}
	code, _, stderr, bodies := kbRun(t, routes, "admin", "connector-tokens", "create", "--cluster", "prod", "--expires-in-days", "-1")
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"expires_in_days":-1`) {
		t.Fatalf("bodies %q: want expires_in_days -1 sent, never dropped to mean never", bodies)
	}
	if code == 0 || !strings.Contains(stderr, "between 1 and 3650") {
		t.Errorf("exit %d stderr %q: want the server's refusal", code, stderr)
	}
}

// TestUsersCreateNoPasswordNoTerminal: with no --password and nothing on
// stdin, kb says which flag to pass, and the prompt never reaches stdout.
func TestUsersCreateNoPasswordNoTerminal(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	old := os.Stdin
	os.Stdin = devNull
	defer func() { os.Stdin = old }()
	code, stdout, stderr, _ := kbRun(t, nil, "admin", "users", "create", "--email", "p@corp.com", "--name", "P", "-o", "json")
	if code != 10 || stdout != "" {
		t.Errorf("exit %d, stdout %q: want 10 and nothing on stdout", code, stdout)
	}
	if !strings.Contains(stderr, "--password") || !strings.Contains(stderr, "--token") {
		t.Errorf("stderr %q, want it to name --password and --token", stderr)
	}
}

// --expires-in-days 0, or with a password user, is refused before anything is
// sent: it used to mean 30 days, or nothing, without a word.
func TestExpiresInDaysRefusals(t *testing.T) {
	t.Cleanup(func() { resetFlags(rootCmd) })
	routes := map[string][2]string{}
	for _, args := range [][]string{
		{"admin", "users", "create", "--email", "b@x.com", "--name", "B", "--token", "--expires-in-days", "0"},
		{"admin", "users", "create", "--email", "b@x.com", "--name", "B", "--password", "a-long-password", "--expires-in-days", "5"},
		{"admin", "users", "token", "rotate", "b@x.com", "--expires-in-days", "0"},
	} {
		code, _, stderr, bodies := kbRun(t, routes, args...)
		if code != 10 || len(bodies) != 0 || !strings.Contains(stderr, "--expires-in-days") {
			t.Errorf("%q: exit %d stderr %q requests %d, want 10 naming the flag and nothing sent", args, code, stderr, len(bodies))
		}
	}
}

func TestAuditLimitRefused(t *testing.T) {
	t.Cleanup(func() { resetFlags(rootCmd) })
	for _, limit := range []string{"0", "-5"} {
		code, _, stderr, bodies := kbRun(t, map[string][2]string{}, "admin", "audit", "--limit", limit)
		if code != 10 || len(bodies) != 0 || !strings.Contains(stderr, "--limit") {
			t.Errorf("--limit %s: exit %d %q requests %d, want 10 and nothing sent", limit, code, stderr, len(bodies))
		}
	}
}
