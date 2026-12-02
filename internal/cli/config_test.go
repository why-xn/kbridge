package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestSaveConfigPermissions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	initConfig()
	if _, err := os.Stat(configDir()); !os.IsNotExist(err) {
		t.Fatalf("starting kb created %s (%v): only saving a session may", configDir(), err)
	}
	viper.Set(ConfigKeyToken, "secret")
	if err := saveConfig(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(configFile(), 0644); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig(); err != nil { // an existing file is fixed too
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{configDir(): 0700, configFile(): 0600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
}

// TestConfigFileVariable pins the CLI's own variable: KBRIDGE_CONFIG names
// the control plane's or connector's YAML, and kb login must never write a
// session into it.
func TestConfigFileVariable(t *testing.T) {
	home := t.TempDir()
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"default", nil, filepath.Join(home, ".kbridge", "config.yaml")},
		{"KBRIDGE_CLI_CONFIG", map[string]string{"KBRIDGE_CLI_CONFIG": "/tmp/kb.yaml"}, "/tmp/kb.yaml"},
		{"KBRIDGE_CONFIG is the server's", map[string]string{"KBRIDGE_CONFIG": "/etc/kbridge/control-plane.yaml"}, filepath.Join(home, ".kbridge", "config.yaml")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("KBRIDGE_CONFIG", "")
			t.Setenv("KBRIDGE_CLI_CONFIG", "")
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			if got := configFile(); got != tt.want {
				t.Errorf("configFile() = %q, want %q", got, tt.want)
			}
		})
	}
}
