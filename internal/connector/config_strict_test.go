package connector

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The connector reads its file strictly, like the control plane: a misspelt
// key stops it at start, naming the key and its line. The shipped example loads.
func TestLoadConfig_Strict(t *testing.T) {
	tests := []struct{ name, yaml, err string }{
		{"unknown key", "control_plane:\n  url: cp:9090\nbogus_key: 1\n", `line 3: field bogus_key not found`},
		{"misspelt nested key", "cluster:\n  nmae: prod\n", `line 2: field nmae not found`},
		{"empty file", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "connector.yaml")
			if err := os.WriteFile(path, []byte(tt.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadConfig(path)
			if (err == nil) != (tt.err == "") || (err != nil && !strings.Contains(err.Error(), tt.err)) {
				t.Errorf("LoadConfig = %v, want an error containing %q", err, tt.err)
			}
		})
	}
	if _, err := LoadConfig("../../configs/connector.yaml"); err != nil {
		t.Errorf("configs/connector.yaml: %v", err)
	}
}

// With no token, the error names the variable the docs give.
func TestValidate_NoTokenNamesTheVariable(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ControlPlane.URL, cfg.Cluster.Name, cfg.ControlPlane.Token = "cp:9090", "prod", ""
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "KBRIDGE_CONNECTOR_TOKEN") {
		t.Errorf("Validate = %v, want it to name KBRIDGE_CONNECTOR_TOKEN", err)
	}
}
