// Package control plane provides the control plane implementation for kbridge.
// It includes HTTP REST API for CLI communication and gRPC server for connector communication.
package controlplane

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const devDefaultJWTSecret = "dev-secret-change-in-production!!"

// publicJWTSecrets are signing keys published in this repository: the dev
// default and the placeholder older Helm charts shipped in values.yaml.
var publicJWTSecrets = map[string]bool{
	devDefaultJWTSecret:                         true,
	"change-me-in-production-at-least-32-chars": true,
}

// Config holds the complete configuration for the control plane.
type Config struct {
	Server    ServerConfig    `yaml:"server"`
	Database  DatabaseConfig  `yaml:"database"`
	Auth      AuthConfig      `yaml:"auth"`
	Audit     AuditConfig     `yaml:"audit"`
	Bootstrap BootstrapConfig `yaml:"bootstrap"`
	RBAC      RBACConfig      `yaml:"rbac"`
	Grants    GrantsConfig    `yaml:"grants"`
	TLS       TLSConfig       `yaml:"tls"`
	Streams   StreamsConfig   `yaml:"streams"`
	UI        UIConfig        `yaml:"ui"`
}

// UIConfig toggles the embedded admin console served at the root of the HTTP port.
type UIConfig struct {
	Enabled bool `yaml:"enabled"`

	envErr error // KBRIDGE_UI_ENABLED was set but unparsable; reported by Validate
}

// TLSConfig configures TLS for the control plane HTTP and gRPC servers. When enabled,
// both servers present the same certificate.
type TLSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

// StreamsConfig limits concurrent streaming sessions.
type StreamsConfig struct {
	MaxConcurrent int `yaml:"max_concurrent"`
}

// GrantsConfig bounds just-in-time access grants. MaxDuration is the ceiling on
// how long any single grant can run, so a request for a thousand hours is
// refused rather than quietly becoming standing access.
type GrantsConfig struct {
	MaxDurationStr     string        `yaml:"max_duration"`
	MaxDuration        time.Duration `yaml:"-"`
	DefaultDurationStr string        `yaml:"default_duration"`
	DefaultDuration    time.Duration `yaml:"-"`
	// AllowSelfApproval lets a requester approve their own grant. Off by
	// default: a second pair of eyes is the whole point.
	AllowSelfApproval bool `yaml:"allow_self_approval"`
	// Notify lists webhooks that receive grant lifecycle events. Empty means
	// nobody is told, and a request waits for an admin to go looking.
	Notify []NotifyConfig `yaml:"notify"`
}

// NotifyConfig is one webhook receiving grant events. The URL is itself a
// secret for chat services (anyone holding a Slack webhook URL can post to the
// channel), so both it and the signing secret follow the same file/env/inline
// resolution as every other secret in this config.
type NotifyConfig struct {
	URL     string `yaml:"url"`
	URLFile string `yaml:"url_file"`
	Format  string `yaml:"format"` // slack, google-chat, or json
	// Secret, for json hooks, signs each body with HMAC-SHA256 so the receiver
	// can verify the sender. Ignored for chat formats, which cannot check it.
	Secret     string `yaml:"secret"`
	SecretFile string `yaml:"secret_file"`
	// Events narrows the hook to some lifecycle events. Empty means all.
	Events []string `yaml:"events"`
}

// resolveSecrets fills URL and Secret from their file or env sources. The env
// names are indexed by the hook's position, KBRIDGE_GRANTS_NOTIFY_0_URL and so
// on, because hooks are a list.
func (n *NotifyConfig) resolveSecrets(index int) error {
	prefix := fmt.Sprintf("KBRIDGE_GRANTS_NOTIFY_%d", index)
	var err error
	if n.URL, err = resolveSecret(n.URL, n.URLFile, prefix+"_URL"); err != nil {
		return fmt.Errorf("grants.notify[%d]: %w", index, err)
	}
	if n.Secret, err = resolveSecret(n.Secret, n.SecretFile, prefix+"_SECRET"); err != nil {
		return fmt.Errorf("grants.notify[%d]: %w", index, err)
	}
	return nil
}

// wants reports whether the hook subscribes to an event.
func (n NotifyConfig) wants(event string) bool {
	if len(n.Events) == 0 {
		return true
	}
	for _, e := range n.Events {
		if e == event {
			return true
		}
	}
	return false
}

// RBACConfig configures policy-file-based access control. When PolicyFile is
// empty, RBAC enforcement is disabled (all authenticated users are allowed).
type RBACConfig struct {
	PolicyFile string `yaml:"policy_file"`
}

// BootstrapConfig optionally seeds a connector token on startup for development
// and bootstrapping. When ConnectorToken is empty no token is seeded; in production
// tokens should be created via the admin API.
type BootstrapConfig struct {
	ConnectorToken   string `yaml:"connector_token"`
	ConnectorCluster string `yaml:"connector_cluster"`
}

// ServerConfig holds the server-related configuration.
type ServerConfig struct {
	HTTPPort int `yaml:"http_port"`
	GRPCPort int `yaml:"grpc_port"`
}

// DatabaseConfig holds the database connection configuration.
type DatabaseConfig struct {
	Driver string `yaml:"driver"` // "sqlite", the only one
	Path   string `yaml:"path"`   // SQLite file path
}

// AuthConfig holds the authentication configuration.
type AuthConfig struct {
	JWTSecret             string        `yaml:"jwt_secret"`
	JWTSecretFile         string        `yaml:"jwt_secret_file"`
	TokenPepper           string        `yaml:"token_pepper"`
	TokenPepperFile       string        `yaml:"token_pepper_file"`
	AccessTokenExpiryStr  string        `yaml:"access_token_expiry"`
	AccessTokenExpiry     time.Duration `yaml:"-"`
	RefreshTokenExpiryStr string        `yaml:"refresh_token_expiry"`
	RefreshTokenExpiry    time.Duration `yaml:"-"`
	AdminEmail            string        `yaml:"admin_email"`
	AdminPassword         string        `yaml:"admin_password"`
	AdminPasswordFile     string        `yaml:"admin_password_file"`
	AdminName             string        `yaml:"admin_name"`
}

// AuditConfig holds the audit log configuration.
type AuditConfig struct {
	RetentionDays      int           `yaml:"retention_days"`
	CleanupIntervalStr string        `yaml:"cleanup_interval"`
	CleanupInterval    time.Duration `yaml:"-"`
}

// DefaultConfig returns a Config with sensible default values.
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			HTTPPort: 8080,
			GRPCPort: 9090,
		},
		Database: DatabaseConfig{
			Driver: "sqlite",
			Path:   "kbridge.db",
		},
		Auth: AuthConfig{
			AccessTokenExpiryStr:  "1h",
			AccessTokenExpiry:     time.Hour,
			RefreshTokenExpiryStr: "168h",
			RefreshTokenExpiry:    168 * time.Hour,
		},
		Audit: AuditConfig{
			RetentionDays:      90,
			CleanupIntervalStr: "24h",
			CleanupInterval:    24 * time.Hour,
		},
		Streams: StreamsConfig{MaxConcurrent: 50},
		Grants: GrantsConfig{
			MaxDurationStr:     "8h",
			MaxDuration:        8 * time.Hour,
			DefaultDurationStr: "1h",
			DefaultDuration:    time.Hour,
		},
		UI: UIConfig{Enabled: true},
	}
}

// DefaultConfigWithEnv returns a Config with defaults and env-variable secret
// overrides applied. It mirrors connector.DefaultConfigWithEnv so control plane can be
// started with no config file when secrets are injected via KBRIDGE_JWT_SECRET
// (or _FILE) and friends.
func DefaultConfigWithEnv() *Config {
	cfg := DefaultConfig()
	// Ignore error: no YAML file paths set, only env/inline sources in scope.
	_ = cfg.resolveSecrets()
	cfg.applyUIEnv()
	return cfg
}

// LoadConfig reads configuration from a YAML file at the given path.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config file: %w", err)
	}

	cfg := DefaultConfig()
	// Strict: a misspelt key would otherwise leave its default applied unseen.
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parsing config file %s: %w (correct or remove the key; docs/configuration.md lists every key)", path, err)
	}

	if err := cfg.parseDurations(); err != nil {
		return nil, fmt.Errorf("parsing duration fields: %w", err)
	}

	if err := cfg.resolveSecrets(); err != nil {
		return nil, fmt.Errorf("resolving secrets: %w", err)
	}
	cfg.applyUIEnv()

	return cfg, nil
}

// parseDurations parses all string-based duration fields into time.Duration.
func (c *Config) parseDurations() error {
	var err error
	if c.Auth.AccessTokenExpiryStr != "" {
		c.Auth.AccessTokenExpiry, err = time.ParseDuration(c.Auth.AccessTokenExpiryStr)
		if err != nil {
			return fmt.Errorf("invalid access_token_expiry %q: %w", c.Auth.AccessTokenExpiryStr, err)
		}
	}
	if c.Auth.RefreshTokenExpiryStr != "" {
		c.Auth.RefreshTokenExpiry, err = time.ParseDuration(c.Auth.RefreshTokenExpiryStr)
		if err != nil {
			return fmt.Errorf("invalid refresh_token_expiry %q: %w", c.Auth.RefreshTokenExpiryStr, err)
		}
	}
	if c.Audit.CleanupIntervalStr != "" {
		c.Audit.CleanupInterval, err = time.ParseDuration(c.Audit.CleanupIntervalStr)
		if err != nil {
			return fmt.Errorf("invalid cleanup_interval %q: %w", c.Audit.CleanupIntervalStr, err)
		}
	}
	if c.Grants.MaxDurationStr != "" {
		c.Grants.MaxDuration, err = time.ParseDuration(c.Grants.MaxDurationStr)
		if err != nil {
			return fmt.Errorf("invalid grants.max_duration %q: %w", c.Grants.MaxDurationStr, err)
		}
	}
	if c.Grants.DefaultDurationStr != "" {
		c.Grants.DefaultDuration, err = time.ParseDuration(c.Grants.DefaultDurationStr)
		if err != nil {
			return fmt.Errorf("invalid grants.default_duration %q: %w", c.Grants.DefaultDurationStr, err)
		}
	}
	return nil
}

// Validate checks if the configuration is valid.
func (c *Config) Validate() error {
	if err := c.validateServer(); err != nil {
		return err
	}
	if err := c.validateDatabase(); err != nil {
		return err
	}
	if err := c.validateAuth(); err != nil {
		return err
	}
	if err := c.validateGrants(); err != nil {
		return err
	}
	if c.UI.envErr != nil {
		return c.UI.envErr
	}
	if err := c.validateLimits(); err != nil {
		return err
	}
	return c.validateTLS()
}

// Built-in grant bounds, used when a config leaves them unset.
const (
	defaultGrantMaxDuration     = 8 * time.Hour
	defaultGrantDefaultDuration = time.Hour
)

// EffectiveMaxDuration is the ceiling on a grant's window. Zero means unset, so
// a config that predates just-in-time access (or a hand-built one) still gets
// a sane bound rather than being rejected.
func (g GrantsConfig) EffectiveMaxDuration() time.Duration {
	if g.MaxDuration <= 0 {
		return defaultGrantMaxDuration
	}
	return g.MaxDuration
}

// EffectiveDefaultDuration is the window used when a request names none.
func (g GrantsConfig) EffectiveDefaultDuration() time.Duration {
	if g.DefaultDuration <= 0 {
		return defaultGrantDefaultDuration
	}
	return g.DefaultDuration
}

// validateGrants rejects bounds that are self-contradictory. Unset (zero) is
// fine and falls back to the built-in defaults; only a negative value or a
// default past the ceiling is an error.
func (c *Config) validateGrants() error {
	if c.Grants.MaxDuration < 0 {
		return fmt.Errorf("grants.max_duration must not be negative, got %s", c.Grants.MaxDuration)
	}
	if c.Grants.DefaultDuration < 0 {
		return fmt.Errorf("grants.default_duration must not be negative, got %s", c.Grants.DefaultDuration)
	}
	if c.Grants.EffectiveDefaultDuration() > c.Grants.EffectiveMaxDuration() {
		return fmt.Errorf("grants.default_duration (%s) exceeds grants.max_duration (%s)",
			c.Grants.EffectiveDefaultDuration(), c.Grants.EffectiveMaxDuration())
	}
	for i, n := range c.Grants.Notify {
		if err := n.validate(); err != nil {
			return fmt.Errorf("grants.notify[%d]: %w", i, err)
		}
	}
	return nil
}

// validateLimits refuses stream and audit values that would be ignored or
// misread rather than applied.
func (c *Config) validateLimits() error {
	switch {
	case c.Streams.MaxConcurrent < 0:
		return fmt.Errorf("streams.max_concurrent must be 0 or more (0 uses the default, 50), got %d", c.Streams.MaxConcurrent)
	case c.Audit.RetentionDays < 0:
		return fmt.Errorf("audit.retention_days must be 0 or more (0 keeps entries forever), got %d", c.Audit.RetentionDays)
	case c.Audit.CleanupInterval <= 0:
		return fmt.Errorf("audit.cleanup_interval must be a positive duration such as 24h, got %s", c.Audit.CleanupInterval)
	}
	return nil
}

// grantEvents are the lifecycle events a hook may subscribe to.
var grantEvents = map[string]bool{
	AuditStatusGrantRequested: true, AuditStatusGrantApproved: true,
	AuditStatusGrantDenied: true, AuditStatusGrantRevoked: true,
}

// validate rejects a hook that could never deliver or that would silently
// drop an unknown event name.
func (n NotifyConfig) validate() error {
	if !strings.HasPrefix(n.URL, "http://") && !strings.HasPrefix(n.URL, "https://") {
		return fmt.Errorf("url must start with http:// or https://, got %q", n.URL)
	}
	switch n.Format {
	case NotifyFormatSlack, NotifyFormatGoogleChat, NotifyFormatJSON:
	default:
		return fmt.Errorf("format must be %s, %s, or %s, got %q",
			NotifyFormatSlack, NotifyFormatGoogleChat, NotifyFormatJSON, n.Format)
	}
	for _, e := range n.Events {
		if !grantEvents[e] {
			return fmt.Errorf("unknown event %q", e)
		}
	}
	return nil

}

// applyUIEnv lets KBRIDGE_UI_ENABLED override the file; a bad value fails Validate.
func (c *Config) applyUIEnv() {
	v := os.Getenv("KBRIDGE_UI_ENABLED")
	if v == "" {
		return
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		c.UI.envErr = fmt.Errorf("ui.enabled: KBRIDGE_UI_ENABLED must be true or false")
		return
	}
	c.UI.Enabled = b
}

func (c *Config) validateTLS() error {
	if !c.TLS.Enabled {
		return nil
	}
	if c.TLS.CertFile == "" || c.TLS.KeyFile == "" {
		return fmt.Errorf("tls.cert_file and tls.key_file are required when tls is enabled")
	}
	return nil
}

func (c *Config) validateServer() error {
	if c.Server.HTTPPort <= 0 || c.Server.HTTPPort > 65535 {
		return fmt.Errorf("invalid HTTP port: %d", c.Server.HTTPPort)
	}
	if c.Server.GRPCPort <= 0 || c.Server.GRPCPort > 65535 {
		return fmt.Errorf("invalid gRPC port: %d", c.Server.GRPCPort)
	}
	if c.Server.HTTPPort == c.Server.GRPCPort {
		return fmt.Errorf("HTTP and gRPC ports must be different")
	}
	return nil
}

func (c *Config) validateDatabase() error {
	if c.Database.Driver != "sqlite" {
		return fmt.Errorf("database.driver must be sqlite, the only database kbridge supports, got %q", c.Database.Driver)
	}
	if c.Database.Path == "" {
		return fmt.Errorf("database.path must be set to the SQLite file, in a directory the control plane can write, such as /data/kbridge.db")
	}
	return nil
}

func (c *Config) validateAuth() error {
	if err := c.validateSecrets(); err != nil {
		return err
	}
	if c.Auth.AccessTokenExpiry <= 0 {
		return fmt.Errorf("access_token_expiry must be greater than zero")
	}
	if c.Auth.RefreshTokenExpiry <= 0 {
		return fmt.Errorf("refresh_token_expiry must be greater than zero")
	}
	if c.Auth.RefreshTokenExpiry < c.Auth.AccessTokenExpiry {
		return fmt.Errorf("auth.refresh_token_expiry (%s) must be at least auth.access_token_expiry (%s): a session cannot be refreshed after its access token", c.Auth.RefreshTokenExpiry, c.Auth.AccessTokenExpiry)
	}
	return nil
}

func (c *Config) validateSecrets() error {
	switch {
	case c.Auth.JWTSecret == "":
		return fmt.Errorf("jwt_secret must be set")
	case len(c.Auth.JWTSecret) < 32:
		return fmt.Errorf("jwt_secret must be at least 32 characters")
	case publicJWTSecrets[c.Auth.JWTSecret]:
		return fmt.Errorf("jwt_secret is a published placeholder; set a random value of 32+ characters (openssl rand -hex 32)")
	}
	if c.Auth.AdminPassword == "admin123" || (c.Auth.AdminPassword != "" && len(c.Auth.AdminPassword) < 8) {
		slog.Warn("admin_password is weak or a known default; change it after first login")
	}
	return nil
}

// resolveSecret returns a secret from (highest precedence first): the file named
// by the <envName>_FILE env var, the <envName> env var, the fileVal YAML path,
// then the inline literal. File contents are trimmed. A non-empty file path that
// cannot be read is a fatal error (fail-closed).
func resolveSecret(inlineVal, fileVal, envName string) (string, error) {
	if p := os.Getenv(envName + "_FILE"); p != "" {
		return readSecretFile(p)
	}
	if v := os.Getenv(envName); v != "" {
		return v, nil
	}
	if fileVal != "" {
		return readSecretFile(fileVal)
	}
	return inlineVal, nil
}

func readSecretFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading secret file %q: %w", path, err)
	}
	s := strings.TrimSpace(string(data))
	if s == "" {
		return "", fmt.Errorf("secret file %q is empty", path)
	}
	return s, nil
}

// resolveSecrets resolves every sensitive field from file/env/inline sources.
func (c *Config) resolveSecrets() error {
	var err error
	if c.Auth.JWTSecret, err = resolveSecret(c.Auth.JWTSecret, c.Auth.JWTSecretFile, "KBRIDGE_JWT_SECRET"); err != nil {
		return err
	}
	if c.Auth.TokenPepper, err = resolveSecret(c.Auth.TokenPepper, c.Auth.TokenPepperFile, "KBRIDGE_TOKEN_PEPPER"); err != nil {
		return err
	}
	if c.Auth.AdminPassword, err = resolveSecret(c.Auth.AdminPassword, c.Auth.AdminPasswordFile, "KBRIDGE_ADMIN_PASSWORD"); err != nil {
		return err
	}
	for i := range c.Grants.Notify {
		if err := c.Grants.Notify[i].resolveSecrets(i); err != nil {
			return err
		}
	}
	return nil
}

// ConnectorTokenPepper returns the secret used to HMAC connector tokens at rest. A
// dedicated token_pepper is preferred for key separation; when unset it falls
// back to jwt_secret, which Validate already requires to be non-empty.
func (c *Config) ConnectorTokenPepper() string {
	if c.Auth.TokenPepper != "" {
		return c.Auth.TokenPepper
	}
	return c.Auth.JWTSecret
}
