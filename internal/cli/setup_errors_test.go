package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

type jsonFailure struct {
	Kind, Message string
	Retryable     bool
}

func parseFailure(t *testing.T, stderr string) jsonFailure {
	t.Helper()
	var e struct{ Error jsonFailure }
	if json.Unmarshal([]byte(strings.TrimSpace(stderr)), &e) != nil {
		t.Fatalf("stderr = %q, want one JSON error object", stderr)
	}
	return e.Error
}

// A mistake in the setup (the URL, the cluster name, the CA) is not an outage:
// it is not retryable, and the message says what to fix.
func TestSetupErrorsAreNotRetryable(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch {
		case strings.HasPrefix(r.URL.Path, "/wrong/"):
			http.NotFound(w, r) // what gin answers for a path no route has
		case strings.HasPrefix(r.URL.Path, "/proxy/"):
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html><body>502 Bad Gateway</body></html>")
		case strings.HasPrefix(r.URL.Path, "/html/"):
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><title>Some site</title>")
		case strings.HasPrefix(r.URL.Path, "/api/v1/clusters/nope/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"cluster not found","kind":"cluster_unavailable"}`)
		case r.URL.Path == "/api/v1/clusters":
			_, _ = io.WriteString(w, `{"clusters":[{"name":"c","status":"connected"}]}`)
		default:
			_, _ = io.WriteString(w, `{"output":"ok\n","exit_code":0}`)
		}
	}))
	defer srv.Close()
	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsSrv.Close()
	tests := []struct {
		name, url string
		args      []string
		code      int
		want      jsonFailure
		contains  string
	}{
		{"unknown cluster", srv.URL, []string{"get", "pods", "--cluster", "nope"}, 14,
			jsonFailure{Kind: "cluster_unavailable"}, `cluster "nope" not found`},
		{"clusters use unknown", srv.URL, []string{"clusters", "use", "nope"}, 14,
			jsonFailure{Kind: "cluster_unavailable"}, `cluster "nope" not found`},
		{"wrong base path", srv.URL + "/wrong", []string{"get", "pods", "--cluster", "c"}, 10,
			jsonFailure{Kind: "usage"}, "probably wrong"},
		{"a web page, not the API", srv.URL + "/html", []string{"get", "pods", "--cluster", "c"}, 10,
			jsonFailure{Kind: "usage"}, "probably wrong"},
		{"a proxy's error page is an outage, not a wrong URL", srv.URL + "/proxy", []string{"get", "pods", "--cluster", "c"}, 16,
			jsonFailure{Kind: "unavailable", Retryable: true}, "502"},
		{"https to a plain http server", "https://" + strings.TrimPrefix(srv.URL, "http://"), []string{"get", "pods", "--cluster", "c"}, 10,
			jsonFailure{Kind: "usage"}, "use http://"},
		{"manifest URL that cannot be fetched", srv.URL, []string{"apply", "-f", "http://127.0.0.1:1/x.yaml", "--cluster", "c"}, 10,
			jsonFailure{Kind: "usage"}, "reading manifest http://127.0.0.1:1/x.yaml"},
		{"no scheme", strings.TrimPrefix(srv.URL, "http://"), []string{"get", "pods", "--cluster", "c"}, 10,
			jsonFailure{Kind: "usage"}, "KBRIDGE_URL"},
		{"untrusted certificate", tlsSrv.URL, []string{"get", "pods", "--cluster", "c"}, 16,
			jsonFailure{Kind: "unavailable"}, "SSL_CERT_FILE"},
		{"refused connection is retryable", "http://127.0.0.1:1", []string{"get", "pods", "--cluster", "c"}, 16,
			jsonFailure{Kind: "unavailable", Retryable: true}, "cannot reach the control plane"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			var code int
			captureStdout(t, func() {
				code = run(tt.args, tokenEnv(t, tt.url, map[string]string{"KBRIDGE_ERROR_FORMAT": "json"}), &stderr)
			})
			got := parseFailure(t, stderr.String())
			if code != tt.code || got.Kind != tt.want.Kind || got.Retryable != tt.want.Retryable || !strings.Contains(got.Message, tt.contains) {
				t.Errorf("exit %d %+v, want %d %+v with %q", code, got, tt.code, tt.want, tt.contains)
			}
		})
	}
}

// Trailing slashes are trimmed, so no request goes to "//api/...".
func TestURLTrailingSlashTrimmed(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = io.WriteString(w, `{"output":"ok\n","exit_code":0}`)
	}))
	defer srv.Close()
	var stderr bytes.Buffer
	var code int
	captureStdout(t, func() { code = run([]string{"get", "pods", "--cluster", "c"}, tokenEnv(t, srv.URL+"//", nil), &stderr) })
	if code != 0 || len(paths) != 1 || paths[0] != "/api/v1/clusters/c/exec" {
		t.Errorf("exit %d paths %q stderr %q, want 0 and /api/v1/clusters/c/exec", code, paths, stderr.String())
	}
}

func TestParseControlPlaneURL(t *testing.T) {
	tests := []struct{ in, want, err string }{
		{"https://cp.example.com", "https://cp.example.com", ""},
		{"http://localhost:8080/", "http://localhost:8080", ""},
		{"https://cp/kbridge//", "https://cp/kbridge", ""},
		{"localhost:8080", "", `KBRIDGE_URL "localhost:8080" is not a control plane URL`},
		{"ftp://cp", "", "is not a control plane URL"},
		{"http://", "", "is not a control plane URL"},
		{"http://cp:8080/%zz", "", "is not a control plane URL"},
	}
	for _, tt := range tests {
		got, err := parseControlPlaneURL(tt.in, "KBRIDGE_URL")
		if got != tt.want || (err == nil) != (tt.err == "") || (err != nil && !strings.Contains(err.Error(), tt.err)) {
			t.Errorf("parseControlPlaneURL(%q) = %q, %v; want %q, %q", tt.in, got, err, tt.want, tt.err)
		}
	}
}

func TestPromptControlPlaneURLChecksIt(t *testing.T) {
	_, err := promptControlPlaneURL(bufio.NewReader(strings.NewReader("cp:8080\n")), io.Discard)
	if err == nil || kindOf(err) != kindUsage || !strings.Contains(err.Error(), "https://") {
		t.Errorf("err = %v, want a usage error showing the form", err)
	}
}

// Reaching the control plane takes no longer than KBRIDGE_TIMEOUT.
func TestConnectTimeoutFollowsKBRIDGE_TIMEOUT(t *testing.T) {
	defer withSettings(settings{Timeout: 2 * time.Second})()
	if got := connectTimeout(); got != 2*time.Second {
		t.Errorf("connectTimeout = %s, want 2s", got)
	}
	defer withSettings(settings{})()
	if got := connectTimeout(); got != 10*time.Second {
		t.Errorf("connectTimeout = %s, want 10s by default", got)
	}
}

// A token variable whose secret did not resolve fails as unauthenticated,
// says so, and does not fall back to a person's sign-in or touch HOME.
func TestEmptyTokenVariable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	defer withSettings(settings{})()
	var stderr bytes.Buffer
	code := run([]string{"whoami"}, envOf(map[string]string{"KBRIDGE_TOKEN": " ", "KBRIDGE_URL": "http://127.0.0.1:1", "KBRIDGE_ERROR_FORMAT": "json"}), &stderr)
	got := parseFailure(t, stderr.String())
	if code != 11 || got.Kind != "unauthenticated" || !strings.Contains(got.Message, "KBRIDGE_TOKEN is set but empty") || strings.Contains(got.Message, "kb login'") {
		t.Errorf("exit %d %+v, want 11 unauthenticated naming KBRIDGE_TOKEN", code, got)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("HOME holds %d entries, want none", len(entries))
	}
}
