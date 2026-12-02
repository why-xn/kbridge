package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func envOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadSettings(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("kbu_fromfile \n"), 0600); err != nil {
		t.Fatal(err)
	}
	bigFile := filepath.Join(dir, "big")
	if err := os.WriteFile(bigFile, bytes.Repeat([]byte("a"), 4097), 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		args     []string
		env      map[string]string
		want     settings
		wantArgs []string
		wantErr  string
	}{
		{name: "flag beats env", args: []string{"get", "pods", "--cluster", "a"}, env: map[string]string{"KBRIDGE_CLUSTER": "b"},
			want: settings{Cluster: "a"}, wantArgs: []string{"get", "pods"}},
		{name: "env cluster", args: []string{"get", "pods"}, env: map[string]string{"KBRIDGE_CLUSTER": "b"},
			want: settings{Cluster: "b"}, wantArgs: []string{"get", "pods"}},
		{name: "equals form", args: []string{"--cluster=a", "get", "pods"}, want: settings{Cluster: "a"}, wantArgs: []string{"get", "pods"}},
		{name: "last flag wins", args: []string{"get", "--cluster", "a", "--cluster", "b"}, want: settings{Cluster: "b"}, wantArgs: []string{"get"}},
		{name: "empty equals", args: []string{"get", "--cluster="}, wantErr: "--cluster needs a cluster name"},
		{name: "missing value", args: []string{"get", "--cluster"}, wantErr: "--cluster needs a cluster name"},
		{name: "flag as value", args: []string{"get", "--cluster", "-n"}, wantErr: "--cluster needs a cluster name"},
		{name: "after double dash stays", args: []string{"exec", "p", "--", "tool", "--cluster", "y"},
			wantArgs: []string{"exec", "p", "--", "tool", "--cluster", "y"}},
		{name: "admin keeps its flag", args: []string{"admin", "audit", "--cluster", "x"}, wantArgs: []string{"admin", "audit", "--cluster", "x"}},
		{name: "url and token", args: []string{"get"}, env: map[string]string{"KBRIDGE_URL": "https://cp", "KBRIDGE_TOKEN": "kbu_abc"},
			want: settings{URL: "https://cp", Token: "kbu_abc", FromEnvToken: true}, wantArgs: []string{"get"}},
		{name: "token env trimmed", env: map[string]string{"KBRIDGE_TOKEN": " kbu_abc\n"},
			want: settings{Token: "kbu_abc", FromEnvToken: true}},
		{name: "token env only whitespace", env: map[string]string{"KBRIDGE_TOKEN": " \n"}, wantErr: "KBRIDGE_TOKEN is set but empty"},
		{name: "token env empty", env: map[string]string{"KBRIDGE_TOKEN": ""}, wantErr: "KBRIDGE_TOKEN is set but empty"},
		{name: "token file variable empty", env: map[string]string{"KBRIDGE_TOKEN_FILE": ""}, wantErr: "KBRIDGE_TOKEN_FILE is set but empty"},
		{name: "token file trimmed", env: map[string]string{"KBRIDGE_TOKEN_FILE": tokenFile},
			want: settings{Token: "kbu_fromfile", FromEnvToken: true}},
		{name: "token file missing", env: map[string]string{"KBRIDGE_TOKEN_FILE": filepath.Join(dir, "nope")}, wantErr: "reading KBRIDGE_TOKEN_FILE"},
		{name: "token file over 4 KiB", env: map[string]string{"KBRIDGE_TOKEN_FILE": bigFile}, wantErr: "longer than 4096 bytes"},
		{name: "token file is a directory", env: map[string]string{"KBRIDGE_TOKEN_FILE": dir}, wantErr: "not a regular file"},
		{name: "both token variables", env: map[string]string{"KBRIDGE_TOKEN": "kbu_a", "KBRIDGE_TOKEN_FILE": tokenFile}, wantErr: "set only one"},
		{name: "kbat_ connector token", env: map[string]string{"KBRIDGE_TOKEN": "kbat_abc"}, wantErr: errConnectorToken.Error()},
		{name: "connector token", env: map[string]string{"KBRIDGE_TOKEN": "kbc_abc"}, wantErr: errConnectorToken.Error()},
		{name: "timeout", env: map[string]string{"KBRIDGE_TIMEOUT": "90s"}, want: settings{Timeout: 90 * time.Second}},
		{name: "bad timeout", env: map[string]string{"KBRIDGE_TIMEOUT": "abc"}, wantErr: "KBRIDGE_TIMEOUT"},
		{name: "timeout over limit", env: map[string]string{"KBRIDGE_TIMEOUT": "6m"}, wantErr: "KBRIDGE_TIMEOUT"},
		{name: "json errors", env: map[string]string{"KBRIDGE_ERROR_FORMAT": "json"}, want: settings{JSONErrors: true}},
		{name: "bad error format", env: map[string]string{"KBRIDGE_ERROR_FORMAT": "xml"}, wantErr: "KBRIDGE_ERROR_FORMAT"},
	}
	if _, err := os.Stat("/dev/zero"); err == nil {
		tests = append(tests, struct {
			name     string
			args     []string
			env      map[string]string
			want     settings
			wantArgs []string
			wantErr  string
		}{name: "token file is a device", env: map[string]string{"KBRIDGE_TOKEN_FILE": "/dev/zero"}, wantErr: "not a regular file"})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, args, err := loadSettings(tt.args, envOf(tt.env))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("settings = %+v, want %+v", got, tt.want)
			}
			if len(args)+len(tt.wantArgs) > 0 && !reflect.DeepEqual(args, tt.wantArgs) {
				t.Errorf("args = %q, want %q", args, tt.wantArgs)
			}
		})
	}
}

func TestConnectorTokenIsErrConnectorToken(t *testing.T) {
	_, _, err := loadSettings(nil, envOf(map[string]string{"KBRIDGE_TOKEN": "kbat_x"}))
	if !errors.Is(err, errConnectorToken) {
		t.Fatalf("err = %v, want errConnectorToken", err)
	}
}

func TestCurrentClusterFallsBackToConfig(t *testing.T) {
	defer withSettings(settings{})()
	viper.Set(ConfigKeyCurrentCluster, "fromfile")
	defer viper.Set(ConfigKeyCurrentCluster, "")
	if got := currentCluster(); got != "fromfile" {
		t.Errorf("currentCluster() = %q, want fromfile", got)
	}
	active.Cluster = "fromenv"
	if got := currentCluster(); got != "fromenv" {
		t.Errorf("currentCluster() = %q, want fromenv", got)
	}
}

// withSettings swaps the active settings and returns the restore func.
func withSettings(s settings) func() {
	old := active
	active = s
	return func() { active = old }
}

// tokenEnv runs kb as an unattended caller would: a token and URL from the
// environment, an empty HOME.
func tokenEnv(t *testing.T, url string, extra map[string]string) func(string) (string, bool) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Cleanup(withSettings(settings{}))
	env := map[string]string{"KBRIDGE_TOKEN": "kbu_test", "KBRIDGE_URL": url}
	for k, v := range extra {
		env[k] = v
	}
	return envOf(env)
}

func TestNoConfigDirWithToken(t *testing.T) {
	var gotAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"c","status":"connected","clusters":[]}`))
	}))
	defer srv.Close()
	getenv := tokenEnv(t, srv.URL, nil)

	for _, args := range [][]string{{"status", "--cluster", "c"}, {"clusters", "list"}} {
		if code := run(args, getenv, &bytes.Buffer{}); code != 0 {
			t.Fatalf("%q exit = %d", args, code)
		}
	}
	if code := run([]string{"clusters", "use", "c"}, getenv, &bytes.Buffer{}); code == 0 {
		t.Error("clusters use saved a config while the token came from the environment")
	}
	entries, err := os.ReadDir(os.Getenv("HOME"))
	if err != nil || len(entries) != 0 {
		t.Errorf("HOME has %v (err %v), want nothing written", entries, err)
	}
	if len(gotAuth) == 0 {
		t.Error("no api request reached the server")
	}
	for _, a := range gotAuth {
		if a != "Bearer kbu_test" {
			t.Errorf("Authorization = %q, want Bearer kbu_test", a)
		}
	}
}

func TestTimeoutReachesExecRequest(t *testing.T) {
	var got ExecRequest
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"output":"","exit_code":0}`))
	}))
	defer srv.Close()
	getenv := tokenEnv(t, srv.URL, map[string]string{"KBRIDGE_TIMEOUT": "90s", "KBRIDGE_CLUSTER": "other"})

	if code := run([]string{"get", "pods", "--cluster", "c"}, getenv, &bytes.Buffer{}); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if path != "/api/v1/clusters/c/exec" || got.Timeout != 90 || !reflect.DeepEqual(got.Command, []string{"get", "pods"}) {
		t.Errorf("path %q, request %+v; want cluster c, timeout 90, command [get pods]", path, got)
	}
}

func TestLoginWithTokenSet(t *testing.T) {
	getenv := tokenEnv(t, "http://127.0.0.1:1", nil)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.Close() // any read of stdin would hit EOF and fail the login
	oldStdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = oldStdin; r.Close() }()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	defer rootCmd.SetOut(nil)

	if code := run([]string{"login"}, getenv, &bytes.Buffer{}); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "token from the environment") {
		t.Errorf("output = %q, want it to say the token is the sign-in", out.String())
	}
}

func TestMissingURLWithToken(t *testing.T) {
	getenv := tokenEnv(t, "", nil)
	var stderr bytes.Buffer
	if code := run([]string{"get", "pods", "--cluster", "c"}, getenv, &stderr); code == 0 {
		t.Fatal("exit = 0, want failure")
	}
	if !strings.Contains(stderr.String(), "set KBRIDGE_URL") {
		t.Errorf("stderr = %q, want it to name KBRIDGE_URL", stderr.String())
	}
}

func TestWarnsBeforeSendingCredentialOverPlainHTTP(t *testing.T) {
	tests := []struct {
		url, token string
		warn       bool
	}{
		{"http://cp.example.com", "kbu_test", true},
		{"http://10.0.0.5:8080", "kbu_test", true},
		{"https://cp.example.com", "kbu_test", false},
		{"http://localhost:8080", "kbu_test", false},
		{"http://127.0.0.2:8080", "kbu_test", false},
		{"http://[::1]:8080", "kbu_test", false},
		{"http://cp.example.com", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.url+" "+tt.token, func(t *testing.T) {
			var stderr bytes.Buffer
			captureStdout(t, func() {
				run([]string{"logout"}, tokenEnv(t, tt.url, map[string]string{"KBRIDGE_TOKEN": tt.token}), &stderr)
			})
			got := strings.Count(stderr.String(), "warning: ")
			if (got == 1) != tt.warn || got > 1 {
				t.Errorf("stderr %q: want warning %v, exactly one line", stderr.String(), tt.warn)
			}
		})
	}
}

// TestTokenNeedsNoHome runs kb as env -i would: a token, a URL, and no HOME.
func TestTokenNeedsNoHome(t *testing.T) {
	tests := []struct {
		name, status, body, kind string
		code                     int
	}{
		{"reaches the server", "200", `{"email":"bot@x.io","name":"bot","sign_in":"token"}`, "", 0},
		{"failure is classified", "401", `{"error":"invalid or expired token","kind":"unauthenticated"}`, "unauthenticated", 11},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				code, _ := strconv.Atoi(tt.status)
				w.WriteHeader(code)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			getenv := tokenEnv(t, srv.URL, map[string]string{"KBRIDGE_ERROR_FORMAT": "json"})
			os.Unsetenv("HOME")
			os.Unsetenv("USERPROFILE")
			var stderr bytes.Buffer
			if code := run([]string{"whoami"}, getenv, &stderr); code != tt.code {
				t.Fatalf("exit = %d, want %d; stderr %q", code, tt.code, stderr.String())
			}
			if tt.kind != "" && jsonKind(t, stderr.String()) != tt.kind {
				t.Errorf("stderr %q, want kind %s", stderr.String(), tt.kind)
			}
		})
	}
}

func TestErrNoClusterNamesOnlyWhatWorks(t *testing.T) {
	tests := []struct {
		name    string
		fromEnv bool
		wantUse bool
	}{{"stored session", false, true}, {"token from the environment", true, false}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer withSettings(settings{FromEnvToken: tt.fromEnv})()
			msg := errNoCluster().Error()
			if !strings.Contains(msg, "--cluster <name>") || strings.Contains(msg, "kb clusters use") != tt.wantUse {
				t.Errorf("message %q, want 'kb clusters use' named: %v", msg, tt.wantUse)
			}
		})
	}
}
