package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// validConfig returns a fully valid Config for use in tests.
func validConfig() Config {
	return Config{
		Server:   ServerConfig{HTTPPort: 8080, GRPCPort: 9090},
		Database: DatabaseConfig{Driver: "sqlite", Path: "kbridge.db"},
		Auth: AuthConfig{
			JWTSecret:          "a-valid-test-secret-32-chars-xx!",
			AccessTokenExpiry:  24 * time.Hour,
			RefreshTokenExpiry: 168 * time.Hour,
		},
		Audit: AuditConfig{
			RetentionDays:   90,
			CleanupInterval: 24 * time.Hour,
		},
	}
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	if cfg.Server.HTTPPort != 8080 {
		t.Errorf("expected HTTPPort=8080, got %d", cfg.Server.HTTPPort)
	}
	if cfg.Server.GRPCPort != 9090 {
		t.Errorf("expected GRPCPort=9090, got %d", cfg.Server.GRPCPort)
	}
	if cfg.Database.Driver != "sqlite" {
		t.Errorf("expected Driver=sqlite, got %s", cfg.Database.Driver)
	}
	if cfg.Database.Path != "kbridge.db" {
		t.Errorf("expected Path=kbridge.db, got %s", cfg.Database.Path)
	}
	if cfg.Auth.AccessTokenExpiry != time.Hour {
		t.Errorf("expected AccessTokenExpiry=1h, got %v", cfg.Auth.AccessTokenExpiry)
	}
	if cfg.Auth.RefreshTokenExpiry != 168*time.Hour {
		t.Errorf("expected RefreshTokenExpiry=168h, got %v", cfg.Auth.RefreshTokenExpiry)
	}
	if cfg.Audit.RetentionDays != 90 {
		t.Errorf("expected RetentionDays=90, got %d", cfg.Audit.RetentionDays)
	}
	if cfg.Audit.CleanupInterval != 24*time.Hour {
		t.Errorf("expected CleanupInterval=24h, got %v", cfg.Audit.CleanupInterval)
	}
}

func TestDefaultConfig_Streams(t *testing.T) {
	if DefaultConfig().Streams.MaxConcurrent != 50 {
		t.Errorf("want default 50, got %d", DefaultConfig().Streams.MaxConcurrent)
	}
}

func TestLoadConfig(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		wantHTTP int
		wantGRPC int
		wantErr  bool
	}{
		{
			name: "valid config",
			content: `server:
  http_port: 8081
  grpc_port: 9091`,
			wantHTTP: 8081,
			wantGRPC: 9091,
			wantErr:  false,
		},
		{
			name: "partial config uses defaults",
			content: `server:
  http_port: 8082`,
			wantHTTP: 8082,
			wantGRPC: 9090,
			wantErr:  false,
		},
		{
			name:     "empty config uses defaults",
			content:  "",
			wantHTTP: 8080,
			wantGRPC: 9090,
			wantErr:  false,
		},
		{
			name:     "invalid yaml",
			content:  "server:\n  http_port: [invalid",
			wantHTTP: 0,
			wantGRPC: 0,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			configPath := filepath.Join(tmpDir, "config.yaml")

			if err := os.WriteFile(configPath, []byte(tt.content), 0644); err != nil {
				t.Fatalf("failed to write test config: %v", err)
			}

			cfg, err := LoadConfig(configPath)
			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if cfg.Server.HTTPPort != tt.wantHTTP {
				t.Errorf("expected HTTPPort=%d, got %d", tt.wantHTTP, cfg.Server.HTTPPort)
			}
			if cfg.Server.GRPCPort != tt.wantGRPC {
				t.Errorf("expected GRPCPort=%d, got %d", tt.wantGRPC, cfg.Server.GRPCPort)
			}
		})
	}
}

func TestLoadConfig_FileNotFound(t *testing.T) {
	_, err := LoadConfig("/nonexistent/path/config.yaml")
	if err == nil {
		t.Error("expected error for nonexistent file, got nil")
	}
}

func TestLoadConfig_WithDatabaseAndAuth(t *testing.T) {
	tests := []struct {
		name                   string
		content                string
		wantDriver             string
		wantPath               string
		wantJWTSecret          string
		wantAccessTokenExpiry  time.Duration
		wantRefreshTokenExpiry time.Duration
		wantAdminEmail         string
		wantAdminPassword      string
		wantAdminName          string
		wantRetentionDays      int
		wantCleanupInterval    time.Duration
		wantErr                bool
	}{
		{
			name: "full config with all sections",
			content: `server:
  http_port: 8080
  grpc_port: 9090
database:
  driver: postgres
  path: /var/lib/kbridge/data.db
auth:
  jwt_secret: my-secret-key
  access_token_expiry: "1h"
  refresh_token_expiry: "72h"
  admin_email: admin@example.com
  admin_password: secret123
  admin_name: Admin User
audit:
  retention_days: 30
  cleanup_interval: "12h"`,
			wantDriver:             "postgres",
			wantPath:               "/var/lib/kbridge/data.db",
			wantJWTSecret:          "my-secret-key",
			wantAccessTokenExpiry:  1 * time.Hour,
			wantRefreshTokenExpiry: 72 * time.Hour,
			wantAdminEmail:         "admin@example.com",
			wantAdminPassword:      "secret123",
			wantAdminName:          "Admin User",
			wantRetentionDays:      30,
			wantCleanupInterval:    12 * time.Hour,
			wantErr:                false,
		},
		{
			name:                   "missing sections use defaults",
			content:                ``,
			wantDriver:             "sqlite",
			wantPath:               "kbridge.db",
			wantJWTSecret:          "",
			wantAccessTokenExpiry:  time.Hour,
			wantRefreshTokenExpiry: 168 * time.Hour,
			wantAdminEmail:         "",
			wantAdminPassword:      "",
			wantAdminName:          "",
			wantRetentionDays:      90,
			wantCleanupInterval:    24 * time.Hour,
			wantErr:                false,
		},
		{
			name: "invalid access token expiry",
			content: `auth:
  jwt_secret: secret
  access_token_expiry: "not-a-duration"`,
			wantErr: true,
		},
		{
			name: "invalid refresh token expiry",
			content: `auth:
  jwt_secret: secret
  refresh_token_expiry: "bad"`,
			wantErr: true,
		},
		{
			name: "invalid cleanup interval",
			content: `audit:
  cleanup_interval: "bad"`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			configPath := filepath.Join(tmpDir, "config.yaml")

			if err := os.WriteFile(configPath, []byte(tt.content), 0644); err != nil {
				t.Fatalf("failed to write test config: %v", err)
			}

			cfg, err := LoadConfig(configPath)
			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if cfg.Database.Driver != tt.wantDriver {
				t.Errorf("expected Driver=%s, got %s", tt.wantDriver, cfg.Database.Driver)
			}
			if cfg.Database.Path != tt.wantPath {
				t.Errorf("expected Path=%s, got %s", tt.wantPath, cfg.Database.Path)
			}
			if cfg.Auth.JWTSecret != tt.wantJWTSecret {
				t.Errorf("expected JWTSecret=%s, got %s", tt.wantJWTSecret, cfg.Auth.JWTSecret)
			}
			if cfg.Auth.AccessTokenExpiry != tt.wantAccessTokenExpiry {
				t.Errorf("expected AccessTokenExpiry=%v, got %v", tt.wantAccessTokenExpiry, cfg.Auth.AccessTokenExpiry)
			}
			if cfg.Auth.RefreshTokenExpiry != tt.wantRefreshTokenExpiry {
				t.Errorf("expected RefreshTokenExpiry=%v, got %v", tt.wantRefreshTokenExpiry, cfg.Auth.RefreshTokenExpiry)
			}
			if cfg.Auth.AdminEmail != tt.wantAdminEmail {
				t.Errorf("expected AdminEmail=%s, got %s", tt.wantAdminEmail, cfg.Auth.AdminEmail)
			}
			if cfg.Auth.AdminPassword != tt.wantAdminPassword {
				t.Errorf("expected AdminPassword=%s, got %s", tt.wantAdminPassword, cfg.Auth.AdminPassword)
			}
			if cfg.Auth.AdminName != tt.wantAdminName {
				t.Errorf("expected AdminName=%s, got %s", tt.wantAdminName, cfg.Auth.AdminName)
			}
			if cfg.Audit.RetentionDays != tt.wantRetentionDays {
				t.Errorf("expected RetentionDays=%d, got %d", tt.wantRetentionDays, cfg.Audit.RetentionDays)
			}
			if cfg.Audit.CleanupInterval != tt.wantCleanupInterval {
				t.Errorf("expected CleanupInterval=%v, got %v", tt.wantCleanupInterval, cfg.Audit.CleanupInterval)
			}
		})
	}
}

func TestResolveSecret(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "s")
	if err := os.WriteFile(secretFile, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("file env wins and is trimmed", func(t *testing.T) {
		t.Setenv("X_SECRET_FILE", secretFile)
		t.Setenv("X_SECRET", "from-env")
		got, err := resolveSecret("from-inline", "ignored-file-yaml", "X_SECRET")
		if err != nil || got != "from-file" {
			t.Fatalf("got %q err %v, want from-file", got, err)
		}
	})
	t.Run("literal env beats yaml", func(t *testing.T) {
		t.Setenv("X_SECRET", "from-env")
		got, _ := resolveSecret("from-inline", "", "X_SECRET")
		if got != "from-env" {
			t.Fatalf("got %q want from-env", got)
		}
	})
	t.Run("yaml file beats inline", func(t *testing.T) {
		got, _ := resolveSecret("from-inline", secretFile, "X_SECRET_UNSET")
		if got != "from-file" {
			t.Fatalf("got %q want from-file", got)
		}
	})
	t.Run("inline fallback", func(t *testing.T) {
		got, _ := resolveSecret("from-inline", "", "X_SECRET_UNSET")
		if got != "from-inline" {
			t.Fatalf("got %q want from-inline", got)
		}
	})
	t.Run("missing file path is fatal", func(t *testing.T) {
		_, err := resolveSecret("", filepath.Join(dir, "nope"), "X_SECRET_UNSET")
		if err == nil {
			t.Fatal("expected error for missing secret file")
		}
	})
}

func TestConfig_ConnectorTokenPepper(t *testing.T) {
	t.Run("falls back to jwt_secret when token_pepper is unset", func(t *testing.T) {
		c := &Config{}
		c.Auth.JWTSecret = "the-jwt-secret"
		if got := c.ConnectorTokenPepper(); got != "the-jwt-secret" {
			t.Fatalf("want jwt_secret fallback, got %q", got)
		}
	})

	t.Run("prefers a dedicated token_pepper", func(t *testing.T) {
		c := &Config{}
		c.Auth.JWTSecret = "the-jwt-secret"
		c.Auth.TokenPepper = "the-pepper"
		if got := c.ConnectorTokenPepper(); got != "the-pepper" {
			t.Fatalf("want dedicated pepper, got %q", got)
		}
	})
}

func TestValidateSecrets(t *testing.T) {
	base := func() *Config {
		c := DefaultConfig()
		c.Auth.JWTSecret = "a-perfectly-fine-32char-secret!!"
		c.Auth.AccessTokenExpiry = time.Hour
		c.Auth.RefreshTokenExpiry = time.Hour
		c.Database.Path = "x.db"
		c.Server.HTTPPort = 8080
		c.Server.GRPCPort = 9090
		return c
	}
	tests := []struct {
		name    string
		secret  string
		wantErr string
	}{
		{"random 64 hex accepted", "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", ""},
		{"short refused", "too-short", "at least 32 characters"},
		{"dev default refused", devDefaultJWTSecret, "published placeholder"},
		{"chart placeholder refused", "change-me-in-production-at-least-32-chars", "published placeholder"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base()
			c.Auth.JWTSecret = tt.secret
			err := c.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

// The chart's existingSecret install leaves the YAML jwt_secret empty or a
// placeholder and mounts the real value via KBRIDGE_JWT_SECRET_FILE, which wins.
func TestValidateSecrets_FileOverridesPlaceholder(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "jwt_secret")
	real := "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	if err := os.WriteFile(secretFile, []byte(real+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, yamlSecret := range []string{`""`, `"change-me-in-production-at-least-32-chars"`} {
		cfgPath := filepath.Join(dir, "cp.yaml")
		if err := os.WriteFile(cfgPath, []byte("auth:\n  jwt_secret: "+yamlSecret+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KBRIDGE_JWT_SECRET_FILE", secretFile)
		cfg, err := LoadConfig(cfgPath)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("yaml %s: unexpected: %v", yamlSecret, err)
		}
		if cfg.Auth.JWTSecret != real {
			t.Fatalf("jwt secret not taken from file")
		}
	}
}

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		modify  func(*Config)
		wantErr bool
	}{
		{
			name:    "valid config",
			modify:  func(c *Config) {},
			wantErr: false,
		},
		{
			name:    "invalid HTTP port - zero",
			modify:  func(c *Config) { c.Server.HTTPPort = 0 },
			wantErr: true,
		},
		{
			name:    "invalid HTTP port - negative",
			modify:  func(c *Config) { c.Server.HTTPPort = -1 },
			wantErr: true,
		},
		{
			name:    "invalid HTTP port - too high",
			modify:  func(c *Config) { c.Server.HTTPPort = 65536 },
			wantErr: true,
		},
		{
			name:    "invalid gRPC port - zero",
			modify:  func(c *Config) { c.Server.GRPCPort = 0 },
			wantErr: true,
		},
		{
			name:    "same port for HTTP and gRPC",
			modify:  func(c *Config) { c.Server.GRPCPort = 8080 },
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			tt.modify(&cfg)
			err := cfg.Validate()
			if tt.wantErr && err == nil {
				t.Error("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestConfig_Validate_Database(t *testing.T) {
	tests := []struct {
		name    string
		modify  func(*Config)
		wantErr bool
	}{
		{
			name:    "valid full config",
			modify:  func(c *Config) {},
			wantErr: false,
		},
		{
			name:    "invalid database driver",
			modify:  func(c *Config) { c.Database.Driver = "mysql" },
			wantErr: true,
		},
		{
			name:    "empty database driver",
			modify:  func(c *Config) { c.Database.Driver = "" },
			wantErr: true,
		},
		{
			name:    "postgres driver is refused: sqlite is the only one",
			modify:  func(c *Config) { c.Database.Driver = "postgres" },
			wantErr: true,
		},
		{
			name:    "empty jwt secret",
			modify:  func(c *Config) { c.Auth.JWTSecret = "" },
			wantErr: true,
		},
		{
			name:    "zero access token expiry",
			modify:  func(c *Config) { c.Auth.AccessTokenExpiry = 0 },
			wantErr: true,
		},
		{
			name:    "negative access token expiry",
			modify:  func(c *Config) { c.Auth.AccessTokenExpiry = -1 * time.Hour },
			wantErr: true,
		},
		{
			name:    "zero refresh token expiry",
			modify:  func(c *Config) { c.Auth.RefreshTokenExpiry = 0 },
			wantErr: true,
		},
		{
			name:    "negative refresh token expiry",
			modify:  func(c *Config) { c.Auth.RefreshTokenExpiry = -1 * time.Hour },
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			tt.modify(&cfg)
			err := cfg.Validate()
			if tt.wantErr && err == nil {
				t.Error("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestUIEnabled(t *testing.T) {
	tests := []struct {
		name, yaml, env string
		want, wantErr   bool
	}{
		{"default", "", "", true, false},
		{"yaml false", "ui:\n  enabled: false\n", "", false, false},
		{"env false over yaml true", "ui:\n  enabled: true\n", "false", false, false},
		{"env invalid", "", "yes-please", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KBRIDGE_UI_ENABLED", tt.env)
			t.Setenv("KBRIDGE_JWT_SECRET", "0123456789abcdef0123456789abcdef-x")
			p := filepath.Join(t.TempDir(), "cp.yaml")
			if err := os.WriteFile(p, []byte(tt.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(p)
			if err != nil {
				t.Fatal(err)
			}
			err = cfg.Validate()
			if (err != nil) != tt.wantErr || (err != nil && err.Error() != "ui.enabled: KBRIDGE_UI_ENABLED must be true or false") {
				t.Fatalf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
			if cfg.UI.Enabled != tt.want {
				t.Errorf("Enabled = %v, want %v", cfg.UI.Enabled, tt.want)
			}
		})
	}
}

// A config the operator believes is applied must not start: each refusal
// names the key and what to set.
func TestConfig_Validate_FailsClosed(t *testing.T) {
	tests := []struct {
		name   string
		modify func(*Config)
		want   string // "" for a config that is valid
	}{
		{"defaults", func(c *Config) {}, ""},
		{"keep audit forever", func(c *Config) { c.Audit.RetentionDays = 0 }, ""},
		{"refresh equal to access", func(c *Config) { c.Auth.RefreshTokenExpiry = c.Auth.AccessTokenExpiry }, ""},
		{"postgres", func(c *Config) { c.Database.Driver = "postgres" }, `database.driver must be sqlite`},
		{"no database path", func(c *Config) { c.Database.Path = "" }, "database.path must be set"},
		{"negative max_concurrent", func(c *Config) { c.Streams.MaxConcurrent = -1 }, "streams.max_concurrent must be 0 or more"},
		{"negative retention", func(c *Config) { c.Audit.RetentionDays = -3 }, "audit.retention_days must be 0 or more"},
		{"zero cleanup interval", func(c *Config) { c.Audit.CleanupInterval = 0 }, "audit.cleanup_interval must be a positive duration"},
		{"negative cleanup interval", func(c *Config) { c.Audit.CleanupInterval = -time.Hour }, "audit.cleanup_interval must be a positive duration"},
		{"refresh shorter than access", func(c *Config) { c.Auth.RefreshTokenExpiry = time.Minute }, "auth.refresh_token_expiry (1m0s) must be at least auth.access_token_expiry (24h0m0s)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			tt.modify(&cfg)
			err := cfg.Validate()
			if tt.want == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

// A misspelt key used to be dropped in silence, leaving its default applied.
func TestLoadConfig_RefusesUnknownKeys(t *testing.T) {
	tests := []struct {
		name, yaml, want string
	}{
		{"misspelt nested key", "auth:\n  acess_token_expiry: 5m\n", "acess_token_expiry"},
		{"unknown section", "databse:\n  path: x.db\n", "databse"},
		{"known keys", "auth:\n  access_token_expiry: 5m\n", ""},
		{"empty file", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "cp.yaml")
			os.WriteFile(p, []byte(tt.yaml), 0o600)
			_, err := LoadConfig(p)
			if tt.want == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), p)) {
				t.Fatalf("error = %v, want one naming %q and the file", err, tt.want)
			}
		})
	}
}

// Every key the shipped example config and the chart set must be known.
func TestLoadConfig_ShippedConfigsAreKnown(t *testing.T) {
	if _, err := LoadConfig("../../configs/control-plane.yaml"); err != nil {
		t.Fatalf("configs/control-plane.yaml: %v", err)
	}
}
