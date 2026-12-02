package cli

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestIsEditCommand(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		expected bool
	}{
		{
			name:     "simple edit",
			args:     []string{"edit", "deployment/nginx"},
			expected: true,
		},
		{
			name:     "edit with namespace",
			args:     []string{"edit", "-n", "kube-system", "pod/coredns"},
			expected: true,
		},
		{
			name:     "edit with namespace flag first",
			args:     []string{"-n", "default", "edit", "configmap/my-config"},
			expected: true,
		},
		{
			name:     "get pods",
			args:     []string{"get", "pods"},
			expected: false,
		},
		{
			name:     "apply with file",
			args:     []string{"apply", "-f", "manifest.yaml"},
			expected: false,
		},
		{
			name:     "empty args",
			args:     []string{},
			expected: false,
		},
		{
			name:     "describe with edit in name",
			args:     []string{"describe", "pod/editor"},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isEditCommand(tt.args)
			if result != tt.expected {
				t.Errorf("isEditCommand(%v) = %v, want %v", tt.args, result, tt.expected)
			}
		})
	}
}

func TestEditHandler_parseArgs(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		wantType     string
		wantName     string
		wantNS       string
		wantErr      bool
		errSubstring string
	}{
		{
			name:     "type/name format",
			args:     []string{"edit", "deployment/nginx"},
			wantType: "deployment",
			wantName: "nginx",
			wantNS:   "",
			wantErr:  false,
		},
		{
			name:     "type name format",
			args:     []string{"edit", "pod", "my-pod"},
			wantType: "pod",
			wantName: "my-pod",
			wantNS:   "",
			wantErr:  false,
		},
		{
			name:     "with namespace flag short",
			args:     []string{"edit", "-n", "production", "configmap/app-config"},
			wantType: "configmap",
			wantName: "app-config",
			wantNS:   "production",
			wantErr:  false,
		},
		{
			name:     "with namespace flag long",
			args:     []string{"edit", "--namespace", "staging", "secret/my-secret"},
			wantType: "secret",
			wantName: "my-secret",
			wantNS:   "staging",
			wantErr:  false,
		},
		{
			name:     "namespace with equals",
			args:     []string{"edit", "-n=kube-system", "deployment/coredns"},
			wantType: "deployment",
			wantName: "coredns",
			wantNS:   "kube-system",
			wantErr:  false,
		},
		{
			name:     "long namespace with equals",
			args:     []string{"edit", "--namespace=test", "service/api"},
			wantType: "service",
			wantName: "api",
			wantNS:   "test",
			wantErr:  false,
		},
		{
			name:         "missing resource name",
			args:         []string{"edit", "deployment"},
			wantErr:      true,
			errSubstring: "requires a resource name",
		},
		{
			name:         "empty args after edit",
			args:         []string{"edit"},
			wantErr:      true,
			errSubstring: "requires a resource type",
		},
		{
			name:         "namespace flag without value",
			args:         []string{"edit", "-n"},
			wantErr:      true,
			errSubstring: "requires a value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &EditHandler{}
			err := h.parseArgs(tt.args)

			if tt.wantErr {
				if err == nil {
					t.Errorf("parseArgs(%v) expected error, got nil", tt.args)
					return
				}
				if tt.errSubstring != "" && !contains(err.Error(), tt.errSubstring) {
					t.Errorf("parseArgs(%v) error = %v, want error containing %q", tt.args, err, tt.errSubstring)
				}
				return
			}

			if err != nil {
				t.Errorf("parseArgs(%v) unexpected error: %v", tt.args, err)
				return
			}

			if h.resourceType != tt.wantType {
				t.Errorf("parseArgs(%v) resourceType = %q, want %q", tt.args, h.resourceType, tt.wantType)
			}
			if h.resourceName != tt.wantName {
				t.Errorf("parseArgs(%v) resourceName = %q, want %q", tt.args, h.resourceName, tt.wantName)
			}
			if h.namespace != tt.wantNS {
				t.Errorf("parseArgs(%v) namespace = %q, want %q", tt.args, h.namespace, tt.wantNS)
			}
		})
	}
}

func TestGetEditor(t *testing.T) {
	// Save original env vars
	origKubeEditor := os.Getenv("KUBE_EDITOR")
	origEditor := os.Getenv("EDITOR")
	origVisual := os.Getenv("VISUAL")

	// Clean up after test
	defer func() {
		os.Setenv("KUBE_EDITOR", origKubeEditor)
		os.Setenv("EDITOR", origEditor)
		os.Setenv("VISUAL", origVisual)
	}()

	tests := []struct {
		name       string
		kubeEditor string
		editor     string
		visual     string
		want       string
	}{
		{
			name:       "KUBE_EDITOR takes precedence",
			kubeEditor: "nano",
			editor:     "vim",
			visual:     "code",
			want:       "nano",
		},
		{
			name:       "EDITOR when KUBE_EDITOR not set",
			kubeEditor: "",
			editor:     "vim",
			visual:     "code",
			want:       "vim",
		},
		{
			name:       "VISUAL when others not set",
			kubeEditor: "",
			editor:     "",
			visual:     "code",
			want:       "code",
		},
		{
			name:       "default to vi",
			kubeEditor: "",
			editor:     "",
			visual:     "",
			want:       "vi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Setenv("KUBE_EDITOR", tt.kubeEditor)
			os.Setenv("EDITOR", tt.editor)
			os.Setenv("VISUAL", tt.visual)

			got := getEditor()
			if got != tt.want {
				t.Errorf("getEditor() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEditHandler_createTempFile(t *testing.T) {
	h := &EditHandler{
		resourceType: "deployment",
		resourceName: "nginx",
	}

	content := "apiVersion: apps/v1\nkind: Deployment\n"
	tmpPath, err := h.createTempFile(content)
	if err != nil {
		t.Fatalf("createTempFile() error = %v", err)
	}
	defer os.Remove(tmpPath)

	// Verify file exists and has correct content
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		t.Fatalf("failed to read temp file: %v", err)
	}

	if string(data) != content {
		t.Errorf("temp file content = %q, want %q", string(data), content)
	}

	// Verify filename contains resource info
	if !contains(tmpPath, "kbridge-edit") {
		t.Errorf("temp file path %q should contain 'kbridge-edit'", tmpPath)
	}
}

func TestEditHandler_resourceIdentifier(t *testing.T) {
	tests := []struct {
		name      string
		handler   *EditHandler
		wantIdent string
	}{
		{
			name: "without namespace",
			handler: &EditHandler{
				resourceType: "deployment",
				resourceName: "nginx",
			},
			wantIdent: "deployment/nginx",
		},
		{
			name: "with namespace",
			handler: &EditHandler{
				resourceType: "configmap",
				resourceName: "app-config",
				namespace:    "production",
			},
			wantIdent: "configmap/app-config (namespace: production)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.handler.resourceIdentifier()
			if got != tt.wantIdent {
				t.Errorf("resourceIdentifier() = %q, want %q", got, tt.wantIdent)
			}
		})
	}
}

// contains checks if substr is in s.
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 ||
		(len(s) > 0 && len(substr) > 0 && containsHelper(s, substr)))
}

func containsHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// The editor value is read the way kubectl reads it: split on spaces, or run
// by the shell when it has quotes or backslashes so they keep their meaning.
func TestOpenEditorArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the editor")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "ed.sh")
	out := filepath.Join(dir, "out")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + out + "\n"
	if err := os.WriteFile(script, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		editor string
		want   []string
	}{
		{"plain path", script, []string{"/the/file"}},
		{"path plus args", script + " --flag -x", []string{"--flag", "-x", "/the/file"}},
		{"escaped space stays one argument", script + ` -i s/a\ b/c/`, []string{"-i", "s/a b/c/", "/the/file"}},
		{"quoted argument", script + ` "a b" 'c d'`, []string{"a b", "c d", "/the/file"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KUBE_EDITOR", tt.editor)
			if err := (&EditHandler{}).openEditor("/the/file"); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(out)
			if args := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n"); !slices.Equal(args, tt.want) {
				t.Errorf("editor argv = %q, want %q", args, tt.want)
			}
		})
	}
}

func TestEditNoTerminal(t *testing.T) {
	old := stdinIsTerminal
	defer func() { stdinIsTerminal = old }()
	stdinIsTerminal = func() bool { return false }
	_, err := NewEditHandler([]string{"edit", "deploy/x"})
	var f *failure
	if !errors.As(err, &f) || f.Kind != kindUsage || !strings.Contains(f.Message, "kb apply -f -") {
		t.Fatalf("got %v", err)
	}
}

// kubectl's warnings are shown on stderr and never put in the editor's buffer.
func TestEditFetch_KeepsWarningsOutOfTheBuffer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"output":"kind: ConfigMap\n","stderr":"Warning: deprecated\n","exit_code":0}`)
	}))
	defer srv.Close()
	h := &EditHandler{client: NewControlPlaneClient(srv.URL), clusterName: "c", resourceType: "cm", resourceName: "x", timeout: time.Second}
	var got string
	var err error
	stderr := captureStderr(t, func() { got, err = h.fetchResource() })
	if err != nil || got != "kind: ConfigMap\n" || stderr != "Warning: deprecated\n" {
		t.Errorf("buffer %q err %v stderr %q", got, err, stderr)
	}
}
