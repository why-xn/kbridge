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
	"sync"
	"testing"
)

// sentRequest is what kb sent the control plane.
type sentRequest struct {
	Path    string
	Command []string `json:"command"`
	Stdin   string   `json:"stdin"`
}

// kbResult is one run of kb against a control plane that answers every request with reply.
type kbResult struct {
	code           int
	stdout, stderr string
	sent           []sentRequest
}

func runKB(t *testing.T, reply string, args ...string) kbResult {
	t.Helper()
	var mu sync.Mutex
	var sent []sentRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s := sentRequest{Path: r.URL.EscapedPath()}
		_ = json.Unmarshal(b, &s)
		mu.Lock()
		sent = append(sent, s)
		mu.Unlock()
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	var stderr bytes.Buffer
	var run1 kbResult
	osStderr := captureStderr(t, func() {
		run1.stdout = captureStdout(t, func() {
			run1.code = run(args, tokenEnv(t, srv.URL, map[string]string{"KBRIDGE_CLUSTER": "c"}), &stderr)
		})
	})
	run1.stderr, run1.sent = osStderr+stderr.String(), sent
	return run1
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	fn()
	os.Stderr = old
	w.Close()
	return <-done
}

const okReply = `{"output":"ok\n","exit_code":0}`

func TestUnknownCommand(t *testing.T) {
	tests := []struct {
		args string
		want string
	}{
		{"clsuters list", `unknown command "clsuters": did you mean "kb clusters"?`},
		{"logn", `unknown command "logn": did you mean "kb login" or "kb logs"?`},
		{"admn users list", `unknown command "admn": did you mean "kb admin"?`},
		{"gte pods", `unknown command "gte": did you mean "kb get"?`},
		{"complteion", `unknown command "complteion": did you mean "kb completion"? Run`},
		{"frobnicate", `unknown command "frobnicate": it is neither a kb command nor a kubectl command; run 'kb --help'`},
	}
	for _, tt := range tests {
		t.Run(tt.args, func(t *testing.T) {
			r := runKB(t, okReply, strings.Fields(tt.args)...)
			if r.code != 13 || !strings.Contains(r.stderr, tt.want) || len(r.sent) != 0 {
				t.Errorf("exit %d stderr %q sent %v, want 13 %q and nothing sent", r.code, r.stderr, r.sent, tt.want)
			}
		})
	}
}

// kb refuses what the control plane would refuse, before it reads or sends anything.
func TestRefusesUnknownFlagLocally(t *testing.T) {
	r := runKB(t, okReply, "get", "pods", "--frob")
	if r.code != 13 || !strings.Contains(r.stderr, "unknown flag --frob for kubectl get") || len(r.sent) != 0 {
		t.Errorf("exit %d stderr %q sent %v", r.code, r.stderr, r.sent)
	}
}

// A container command's words are its own: kb reads no local file for them and
// sends them untouched.
func TestContainerCommandIsSentUntouched(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeFile(t, filepath.Join(dir, "app.log"), "local-secret-line")
	for _, args := range []string{"exec web -- tail -f app.log", "exec web -- ls -h", "exec web -- grep -k x", "logs -f app.log"} {
		t.Run(args, func(t *testing.T) {
			r := runKB(t, okReply, strings.Fields(args)...)
			if r.code != 0 || len(r.sent) != 1 || strings.Join(r.sent[0].Command, " ") != args || r.sent[0].Stdin != "" {
				t.Errorf("exit %d sent %+v stdout %q, want %q sent untouched with no stdin", r.code, r.sent, r.stdout, args)
			}
		})
	}
}

// kubectl's stderr goes to kb's stderr, so `kb get -o json | jq` parses.
func TestStderrStaysOnStderr(t *testing.T) {
	tests := []struct{ name, reply, stdout, stderr string }{
		{"apart", `{"output":"{}\n","stderr":"Warning: deprecated\n","exit_code":0}`, "{}\n", "Warning: deprecated\n"},
		{"control plane before v0.4.0 merged them", `{"output":"{}\nWarning: deprecated\n","exit_code":0}`, "{}\nWarning: deprecated\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runKB(t, tt.reply, "get", "pods", "-o", "json")
			if r.code != 0 || r.stdout != tt.stdout || r.stderr != tt.stderr {
				t.Errorf("exit %d stdout %q stderr %q, want %q and %q", r.code, r.stdout, r.stderr, tt.stdout, tt.stderr)
			}
		})
	}
}

func TestSafeText(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain\ttext\n", "plain\ttext\n"},
		{"\x1b]52;c;aGk=\a", `\x1b]52;c;aGk=\x07`},
		{"\r\x1b[2K", `\x0d\x1b[2K`},
		{"del\x7f", `del\x7f`},
		{"csi\u009b2J", `csi\x9b2J`},
		{"raw\x9bbyte", `raw\x9bbyte`},
		{"ünïcode", "ünïcode"},
	}
	for _, tt := range tests {
		if got := safeText(tt.in); got != tt.want {
			t.Errorf("safeText(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// Text from other users and from the server reaches the terminal with its control
// characters neutralised: an audit row cannot write to an admin's clipboard or
// redraw their screen, and a cell cannot forge a row.
func TestServerTextIsNeutralised(t *testing.T) {
	audit := `{"logs":[{"user_email":"dev@x\u001b[2K","cluster_name":"c","command":"get \u001b]52;c;aGk=\u0007\nFAKE\trow","status":"denied","created_at":"t"}],"total":1}`
	r := runKB(t, audit, "admin", "audit")
	if strings.ContainsAny(r.stdout, "\x1b\x07") || strings.Contains(r.stdout, "\nFAKE") || !strings.Contains(r.stdout, `get \x1b]52;c;aGk=\x07\nFAKE\trow`) {
		t.Errorf("audit printed %q", r.stdout)
	}
	refusal := `{"error":"refused \u001b[31mred\u001b[0m","kind":"refused"}`
	r = runKB(t, refusal, "get", "pods")
	if strings.Contains(r.stderr, "\x1b") || !strings.Contains(r.stderr, `refused \x1b[31mred`) {
		t.Errorf("refusal printed %q", r.stderr)
	}
}

// The cluster name is one path segment on every route.
func TestClusterNameIsEscaped(t *testing.T) {
	for _, args := range []string{"get pods", "get pods -w", "apply -f -"} {
		r := runKB(t, okReply, append(strings.Fields(args), "--cluster", "a/b?c")...)
		if len(r.sent) != 1 || !strings.HasPrefix(r.sent[0].Path, "/api/v1/clusters/a%2Fb%3Fc/") {
			t.Errorf("%s: sent %+v", args, r.sent)
		}
	}
}
