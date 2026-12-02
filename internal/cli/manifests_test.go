package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLocalManifests(t *testing.T) {
	dir := t.TempDir()
	cm := filepath.Join(dir, "cm.yaml")
	writeFile(t, cm, "kind: ConfigMap")
	writeFile(t, filepath.Join(dir, "app", "a.yaml"), "kind: A")
	writeFile(t, filepath.Join(dir, "app", "b.json"), `{"kind":"B"}`)
	writeFile(t, filepath.Join(dir, "app", "notes.txt"), "ignored")
	writeFile(t, filepath.Join(dir, "app", "sub", "c.yml"), "kind: C")
	app := filepath.Join(dir, "app")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m.yaml":
			io.WriteString(w, "kind: Remote")
		case "/big.yaml":
			w.Write(make([]byte, 10<<20+1))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	url := srv.URL + "/m.yaml"

	tests := []struct {
		name     string
		args     []string
		stdin    string
		wantArgs []string
		wantBody []string // documents expected in the stdin body, in order
		wantOK   bool
		wantErr  string
	}{
		{name: "no -f is untouched", args: []string{"get", "pods"}, wantArgs: []string{"get", "pods"}},
		{name: "logs -f means follow", args: []string{"logs", "-f", "web"}, wantArgs: []string{"logs", "-f", "web"}},
		{name: "url is fetched by the cli", args: []string{"apply", "-f", url},
			wantArgs: []string{"apply", "-f", "-"}, wantBody: []string{"kind: Remote"}, wantOK: true},
		{name: "url 404", args: []string{"apply", "-f", srv.URL + "/nope"}, wantErr: "/nope: status 404"},
		{name: "url over 10 MiB", args: []string{"apply", "-f", srv.URL + "/big.yaml"}, wantErr: "larger than 10 MiB"},
		{name: "local file", args: []string{"apply", "-f", cm, "-n", "demo"},
			wantArgs: []string{"apply", "-f", "-", "-n", "demo"}, wantBody: []string{"kind: ConfigMap"}, wantOK: true},
		{name: "--filename= form", args: []string{"delete", "--filename=" + cm},
			wantArgs: []string{"delete", "-f", "-"}, wantBody: []string{"kind: ConfigMap"}, wantOK: true},
		{name: "stdin", args: []string{"apply", "-f", "-"}, stdin: "kind: FromStdin",
			wantArgs: []string{"apply", "-f", "-"}, wantBody: []string{"kind: FromStdin"}, wantOK: true},
		{name: "directory skips subdirs and non-manifests", args: []string{"apply", "-f", app},
			wantArgs: []string{"apply", "-f", "-"}, wantBody: []string{"kind: A", `{"kind":"B"}`}, wantOK: true},
		{name: "directory with -R recurses", args: []string{"apply", "-R", "-f", app},
			wantArgs: []string{"apply", "-R", "-f", "-"}, wantBody: []string{"kind: A", `{"kind":"B"}`, "kind: C"}, wantOK: true},
		{name: "local and url mixed", args: []string{"apply", "-f", cm, "-f", url},
			wantArgs: []string{"apply", "-f", "-"}, wantBody: []string{"kind: ConfigMap", "kind: Remote"}, wantOK: true},
		// the words after "--" are a container's command, and -f is not --filename for every verb
		{name: "exec command's -f", args: []string{"exec", "web", "--", "tail", "-f", cm},
			wantArgs: []string{"exec", "web", "--", "tail", "-f", cm}},
		{name: "exec command's -k and -h", args: []string{"exec", "web", "--", "grep", "-k", "-h", app},
			wantArgs: []string{"exec", "web", "--", "grep", "-k", "-h", app}},
		{name: "logs after a value flag", args: []string{"-v", "6", "logs", "-f", cm}, wantArgs: []string{"-v", "6", "logs", "-f", cm}},
		{name: "-f before -- is uploaded in place", args: []string{"exec", "-f", cm, "--", "ls"},
			wantArgs: []string{"exec", "-f", "-", "--", "ls"}, wantBody: []string{"kind: ConfigMap"}, wantOK: true},
		{name: "-fFILE", args: []string{"apply", "-f" + cm}, wantArgs: []string{"apply", "-f", "-"}, wantBody: []string{"kind: ConfigMap"}, wantOK: true},
		{name: "-f=FILE", args: []string{"apply", "-f=" + cm}, wantArgs: []string{"apply", "-f", "-"}, wantBody: []string{"kind: ConfigMap"}, wantOK: true},
		{name: "-Rf dir", args: []string{"apply", "-Rf", app},
			wantArgs: []string{"apply", "-R", "-f", "-"}, wantBody: []string{"kind: A", `{"kind":"B"}`, "kind: C"}, wantOK: true},
		{name: "--recursive=false", args: []string{"apply", "--recursive=false", "-f", app},
			wantArgs: []string{"apply", "--recursive=false", "-f", "-"}, wantBody: []string{"kind: A", `{"kind":"B"}`}, wantOK: true},
		{name: "empty --filename=", args: []string{"apply", "--filename="}, wantErr: "-f needs a file, a directory, a URL or -"},
		{name: "missing file", args: []string{"apply", "-f", filepath.Join(dir, "nope.yaml")}, wantErr: "reading manifest"},
		{name: "local kustomize dir", args: []string{"apply", "-k", app},
			wantErr: "-k is not supported: run 'kubectl kustomize " + app + " | kb apply -f -'"},
		{name: "remote kustomize", args: []string{"delete", "--kustomize=" + url},
			wantErr: "-k is not supported: run 'kubectl kustomize " + url + " | kb delete -f -'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, body, ok, err := localManifests(tt.args, strings.NewReader(tt.stdin))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ok != tt.wantOK || !slices.Equal(args, tt.wantArgs) {
				t.Fatalf("got (%v, ok=%v), want (%v, ok=%v)", args, ok, tt.wantArgs, tt.wantOK)
			}
			var docs []string
			for _, d := range strings.Split(string(body), "---\n") {
				if d = strings.TrimSpace(d); d != "" {
					docs = append(docs, d)
				}
			}
			if !slices.Equal(docs, tt.wantBody) {
				t.Fatalf("body docs = %q, want %q", docs, tt.wantBody)
			}
		})
	}
}

func TestStreamCommand_ReturnsRemoteExitCode(t *testing.T) {
	tests := []struct {
		name    string
		trailer string
		errMsg  string // the control plane's reason the stream ended
		want    int
		wantErr string
	}{
		{"success", "0", "", 0, ""},
		{"failure", "1", "", 1, ""},
		{"older server without trailer", "", "", 0, ""},
		// The connector went away mid-stream: say why instead of exiting silently.
		{"connector went away", "-1", "connector disconnected", -1, "connector disconnected"},
		{"never finished, no reason given", "-1", "", -1, "stream ended before the command finished; run it again"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Trailer", exitCodeTrailer+", "+errorTrailer)
				_, _ = io.WriteString(w, "output\n")
				if tt.trailer != "" {
					w.Header().Set(exitCodeTrailer, tt.trailer)
				}
				if tt.errMsg != "" {
					w.Header().Set(errorTrailer, tt.errMsg)
				}
			}))
			defer ts.Close()
			var out strings.Builder
			code, err := NewControlPlaneClient(ts.URL).StreamCommand(context.Background(), "prod", []string{"logs", "-f", "x"}, "", &out)
			if got := fmt.Sprint(err); (tt.wantErr == "" && err != nil) || (tt.wantErr != "" && got != tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if code != tt.want || out.String() != "output\n" {
				t.Fatalf("got code=%d out=%q, want code=%d", code, out.String(), tt.want)
			}
		})
	}
}

func TestErrNoControlPlaneURL_NamesConfigFile(t *testing.T) {
	msg := errNoControlPlaneURL().Error()
	for _, want := range []string{ConfigKeyControlPlaneURL, configFile()} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not mention %q", msg, want)
		}
	}
	if strings.Contains(msg, "kb config set") {
		t.Errorf("message %q points to a command that does not exist", msg)
	}
}
