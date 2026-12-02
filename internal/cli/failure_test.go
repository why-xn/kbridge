package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestExitCodeFor(t *testing.T) {
	for _, tt := range []struct {
		kind  string
		code  int
		retry bool
	}{
		{"usage", 10, false},
		{"unauthenticated", 11, false},
		{"denied", 12, false},
		{"refused", 13, false},
		{"cluster_unavailable", 14, true},
		{"timeout", 15, true},
		{"unavailable", 16, true},
		{"something_new", 16, false},
	} {
		if got := exitCodeFor(tt.kind); got != tt.code {
			t.Errorf("exitCodeFor(%q) = %d, want %d", tt.kind, got, tt.code)
		}
		if got := retryable(tt.kind); got != tt.retry {
			t.Errorf("retryable(%q) = %v, want %v", tt.kind, got, tt.retry)
		}
	}
}

func TestPrintFailure(t *testing.T) {
	f := &failure{Kind: "denied", Message: `you may not "delete" <pods>`}
	for _, tt := range []struct {
		name string
		json bool
		want string
	}{
		{"text", false, "Error: you may not \"delete\" <pods>\n"},
		{"json", true, `{"error":{"kind":"denied","message":"you may not \"delete\" <pods>","retryable":false}}` + "\n"},
	} {
		var b bytes.Buffer
		printFailure(&b, f, false, tt.json)
		if b.String() != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, b.String(), tt.want)
		}
	}
}

// captureStdout runs fn with os.Stdout redirected and returns what it wrote.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	fn()
	os.Stdout = old
	w.Close()
	return <-done
}

// jsonKind parses stderr as exactly one JSON error line and returns its kind.
func jsonKind(t *testing.T, stderr string) string {
	t.Helper()
	var e struct {
		Error struct {
			Kind, Message string
			Retryable     bool
		}
	}
	if strings.Count(stderr, "\n") != 1 || json.Unmarshal([]byte(stderr), &e) != nil || e.Error.Message == "" {
		t.Fatalf("stderr = %q, want one JSON error object", stderr)
	}
	return e.Error.Kind
}

func TestExecuteClassifies(t *testing.T) {
	tests := []struct {
		name, body, wantKind, wantStdout string
		status, wantCode                 int
		args                             []string
		env                              map[string]string
	}{
		{name: "usage", status: 400, body: `{"error":"command is required","kind":"usage"}`, wantKind: "usage", wantCode: 10},
		{name: "unauthenticated", status: 401, body: `{"error":"invalid or expired token","kind":"unauthenticated"}`, wantKind: "unauthenticated", wantCode: 11},
		{name: "denied", status: 403, body: `{"error":"you may not delete pods","kind":"denied"}`, wantKind: "denied", wantCode: 12},
		{name: "refused", status: 403, body: `{"error":"--kubeconfig is not allowed","kind":"refused"}`, wantKind: "refused", wantCode: 13},
		{name: "cluster unavailable", status: 503, body: `{"error":"connector disconnected","kind":"cluster_unavailable"}`, wantKind: "cluster_unavailable", wantCode: 14},
		{name: "timeout", status: 504, body: `{"error":"command timed out after 30s","kind":"timeout"}`, wantKind: "timeout", wantCode: 15},
		{name: "unavailable", status: 500, body: `{"error":"internal error","kind":"unavailable"}`, wantKind: "unavailable", wantCode: 16},
		{name: "no kind falls back to status", status: 403, body: `{"error":"admin role required"}`, wantKind: "denied", wantCode: 12},
		{name: "ran and exited 3", status: 200, body: `{"output":"Error from server (NotFound): pods \"x\" not found\n","exit_code":3}`, wantStdout: "Error from server (NotFound): pods \"x\" not found\n", wantCode: 3},
		{name: "bad setting", wantKind: "usage", wantCode: 10, env: map[string]string{"KBRIDGE_TIMEOUT": "abc"}},
		{name: "connector token", wantKind: "unauthenticated", wantCode: 11, env: map[string]string{"KBRIDGE_TOKEN": "kbat_x"}},
		{name: "token file not a regular file", wantKind: "usage", wantCode: 10, env: map[string]string{"KBRIDGE_TOKEN": "", "KBRIDGE_TOKEN_FILE": os.TempDir()}},
		{name: "unknown kb flag", wantKind: "usage", wantCode: 10, args: []string{"clusters", "list", "--bogus"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			env := map[string]string{"KBRIDGE_ERROR_FORMAT": "json", "KBRIDGE_CLUSTER": "c"}
			for k, v := range tt.env {
				env[k] = v
			}
			args := tt.args
			if args == nil {
				args = []string{"get", "pods", "x"}
			}
			var stderr bytes.Buffer
			var code int
			stdout := captureStdout(t, func() { code = run(args, tokenEnv(t, srv.URL, env), &stderr) })
			if code != tt.wantCode || stdout != tt.wantStdout {
				t.Fatalf("exit %d stdout %q, want %d %q", code, stdout, tt.wantCode, tt.wantStdout)
			}
			if tt.wantKind == "" {
				if stderr.Len() != 0 {
					t.Fatalf("stderr = %q, want nothing from kb", stderr.String())
				}
				return
			}
			if got := jsonKind(t, stderr.String()); got != tt.wantKind {
				t.Errorf("kind = %q, want %q", got, tt.wantKind)
			}
		})
	}
}

func TestExecuteClassifiesStreamTrailer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Trailer", exitCodeTrailer+", "+errorTrailer+", "+errorKindTrailer)
		_, _ = io.WriteString(w, "line 1\nline 2\n")
		w.(http.Flusher).Flush()
		w.Header().Set(exitCodeTrailer, "-1")
		w.Header().Set(errorTrailer, "connector disconnected")
		w.Header().Set(errorKindTrailer, "cluster_unavailable")
	}))
	defer srv.Close()
	getenv := tokenEnv(t, srv.URL, map[string]string{"KBRIDGE_ERROR_FORMAT": "json"})
	var stderr bytes.Buffer
	var code int
	stdout := captureStdout(t, func() { code = run([]string{"logs", "-f", "x", "--cluster", "c"}, getenv, &stderr) })
	if code != 14 || stdout != "line 1\nline 2\n" {
		t.Fatalf("exit %d stdout %q, want 14 and both lines", code, stdout)
	}
	if got := jsonKind(t, stderr.String()); got != "cluster_unavailable" {
		t.Errorf("kind = %q, want cluster_unavailable", got)
	}
}

func TestExecuteConnectionRefused(t *testing.T) {
	getenv := tokenEnv(t, "http://127.0.0.1:1", map[string]string{"KBRIDGE_ERROR_FORMAT": "json"})
	var stderr bytes.Buffer
	if code := run([]string{"get", "pods", "--cluster", "c"}, getenv, &stderr); code != 16 {
		t.Fatalf("exit = %d, want 16", code)
	}
	if got := jsonKind(t, stderr.String()); got != "unavailable" {
		t.Errorf("kind = %q, want unavailable", got)
	}
}

// sessionEnv runs kb with a stored session in a config file and no env token.
func sessionEnv(t *testing.T, fileURL string, extra map[string]string) func(string) (string, bool) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	data := "control_plane_url: " + fileURL + "\ncurrent_cluster: c\ntoken: stored-access\nrefresh_token: stored-refresh\n"
	if err := os.WriteFile(cfg, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KBRIDGE_CLI_CONFIG", cfg)
	t.Cleanup(withSettings(settings{}))
	env := map[string]string{"KBRIDGE_CLI_CONFIG": cfg}
	for k, v := range extra {
		env[k] = v
	}
	return envOf(env)
}

// unauthorized answers every request 401 and records each one's header and body.
func unauthorized(seen *[]string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*seen = append(*seen, r.Header.Get("Authorization")+" "+string(b))
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"invalid or expired token","kind":"unauthenticated"}`)
	}))
}

func TestExpiredSessionIsUnauthenticated(t *testing.T) {
	var seen []string
	srv := unauthorized(&seen)
	defer srv.Close()
	getenv := sessionEnv(t, srv.URL, map[string]string{"KBRIDGE_ERROR_FORMAT": "json"})
	var stderr bytes.Buffer
	if code := run([]string{"get", "pods"}, getenv, &stderr); code != 11 {
		t.Fatalf("exit = %d, want 11", code)
	}
	if got := jsonKind(t, stderr.String()); got != "unauthenticated" {
		t.Errorf("kind = %q, want unauthenticated", got)
	}
	if len(seen) < 2 || !strings.Contains(strings.Join(seen, "\n"), "stored-refresh") {
		t.Errorf("requests %q, want the request and one refresh attempt", seen)
	}
}

func TestSessionNotSentToOtherURL(t *testing.T) {
	var seen []string
	other := unauthorized(&seen)
	defer other.Close()
	getenv := sessionEnv(t, "http://cp-a.example", map[string]string{"KBRIDGE_URL": other.URL + "/"})
	var stderr bytes.Buffer
	if code := run([]string{"get", "pods"}, getenv, &stderr); code != 11 {
		t.Fatalf("exit = %d, want 11", code)
	}
	for _, s := range seen {
		if strings.Contains(s, "stored-") {
			t.Errorf("request to KBRIDGE_URL carried the stored session: %q", s)
		}
	}
	if !strings.Contains(stderr.String(), "KBRIDGE_TOKEN") || !strings.Contains(stderr.String(), "kb login") {
		t.Errorf("stderr = %q, want it to say run kb login or set KBRIDGE_TOKEN", stderr.String())
	}
}

func TestSessionSentToSameURL(t *testing.T) {
	var seen []string
	srv := unauthorized(&seen)
	defer srv.Close()
	getenv := sessionEnv(t, srv.URL, map[string]string{"KBRIDGE_URL": srv.URL + "/"})
	run([]string{"get", "pods"}, getenv, &bytes.Buffer{})
	if len(seen) == 0 || !strings.Contains(seen[0], "Bearer stored-access") {
		t.Errorf("requests %q, want the stored session sent to its own control plane", seen)
	}
}

func TestEnvTokenRefusedShowsAPIMessage(t *testing.T) {
	bodies := map[string]string{
		"connector token": `{"error":"this is a connector token: it connects a cluster and cannot be used to sign in","kind":"unauthenticated"}`,
		"rejected token":  `{"error":"invalid or expired token","kind":"unauthenticated"}`,
	}
	commands := [][]string{{"get", "pods", "x"}, {"clusters", "list"}, {"whoami"}, {"logs", "-f", "x"}}
	for name, body := range bodies {
		for _, args := range commands {
			t.Run(name+"/"+strings.Join(args, " "), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, body)
				}))
				defer srv.Close()
				var stderr bytes.Buffer
				var code int
				captureStdout(t, func() { code = run(args, tokenEnv(t, srv.URL, map[string]string{"KBRIDGE_CLUSTER": "c"}), &stderr) })
				msg := stderr.String()
				var e struct{ Error string }
				_ = json.Unmarshal([]byte(body), &e)
				if code != 11 || !strings.Contains(msg, e.Error) || !strings.Contains(msg, "set a new user token in KBRIDGE_TOKEN") || strings.Contains(msg, "kb login") {
					t.Errorf("exit %d stderr %q: want 11, the API's message and KBRIDGE_TOKEN advice, never kb login", code, msg)
				}
			})
		}
	}
}

func TestLogoutRevokesAtIssuingServer(t *testing.T) {
	var issuer, other []string
	a := unauthorized(&issuer)
	defer a.Close()
	b := unauthorized(&other)
	defer b.Close()
	getenv := sessionEnv(t, a.URL, map[string]string{"KBRIDGE_URL": b.URL})
	var code int
	captureStdout(t, func() { code = run([]string{"logout"}, getenv, &bytes.Buffer{}) })
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(other) != 0 {
		t.Errorf("KBRIDGE_URL got %q, want nothing", other)
	}
	if len(issuer) != 1 || !strings.Contains(issuer[0], "Bearer stored-access") || !strings.Contains(issuer[0], "stored-refresh") {
		t.Errorf("issuing server got %q, want one logout with the stored session", issuer)
	}
}

// A timeout keeps the control plane's message, which says when the command
// never started because the cluster was busy.
func TestTimeoutKeepsTheMessage(t *testing.T) {
	const busy = "the cluster is busy: it already runs 4 commands and none ended within 5s; try again shortly"
	tests := []struct{ name, body, want string }{
		{"busy", `{"error":"` + busy + `","kind":"timeout"}`, busy},
		{"no body", "", "command execution timed out"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusGatewayTimeout)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			var stderr bytes.Buffer
			var code int
			captureStdout(t, func() {
				code = run([]string{"get", "pods"}, tokenEnv(t, srv.URL, map[string]string{"KBRIDGE_ERROR_FORMAT": "json", "KBRIDGE_CLUSTER": "c"}), &stderr)
			})
			if got := parseFailure(t, stderr.String()); code != 15 || got.Kind != "timeout" || !got.Retryable || got.Message != tt.want {
				t.Errorf("exit %d %+v, want 15 timeout %q", code, got, tt.want)
			}
		})
	}
}
