// Package connector provides the kbridge connector implementation that connects to the control plane.
package connector

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config holds the complete configuration for the connector.
type Config struct {
	ControlPlane ControlPlaneConfig `yaml:"control_plane"`
	Cluster      ClusterConfig      `yaml:"cluster"`
	HealthFile   string             `yaml:"health_file"`

	Kubernetes          KubernetesConfig `yaml:"kubernetes"`
	ProtectedNamespaces []string         `yaml:"protected_namespaces"`
	Sync                SyncConfig       `yaml:"sync"`
}

// SyncConfig controls how the connector keeps cluster role bindings in step with policy.
type SyncConfig struct {
	Interval time.Duration `yaml:"interval"` // full re-check period; default 60s
}

// KubernetesConfig describes how the window reaches the API server.
type KubernetesConfig struct {
	Server     string `yaml:"server"`     // default: https://$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT
	CAFile     string `yaml:"ca_file"`    // default: /var/run/kbridge/sa/ca.crt
	TokenFile  string `yaml:"token_file"` // default: /var/run/kbridge/sa/token
	Kubeconfig string `yaml:"kubeconfig"` // when set, overrides the three above (dev and e2e)
}

func defaultKubernetesConfig() KubernetesConfig {
	k := KubernetesConfig{
		CAFile:    "/var/run/kbridge/sa/ca.crt",
		TokenFile: "/var/run/kbridge/sa/token",
	}
	if host := os.Getenv("KUBERNETES_SERVICE_HOST"); host != "" {
		port := os.Getenv("KUBERNETES_SERVICE_PORT")
		if port == "" {
			port = "443"
		}
		k.Server = "https://" + net.JoinHostPort(host, port)
	}
	return k
}

// ControlPlaneConfig holds the control plane connection configuration.
type ControlPlaneConfig struct {
	URL       string             `yaml:"url"`
	Token     string             `yaml:"token"`
	TokenFile string             `yaml:"token_file"`
	TLS       ConnectorTLSConfig `yaml:"tls"`
}

// ConnectorTLSConfig configures the connector's gRPC client transport security.
//   - Enabled=false: plaintext.
//   - Enabled, Insecure=true: TLS without verifying the server certificate.
//   - Enabled, CAFile set: TLS verifying the server against the given CA.
//   - Enabled, CAFile empty: TLS verifying against system root CAs.
type ConnectorTLSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CAFile   string `yaml:"ca_file"`
	Insecure bool   `yaml:"insecure"`
}

// ClusterConfig holds the cluster identification configuration.
type ClusterConfig struct {
	Name string `yaml:"name"`
}

// DefaultConfig returns a Config with sensible default values.
func DefaultConfig() *Config {
	return &Config{
		ControlPlane: ControlPlaneConfig{
			URL:   "localhost:9090",
			Token: "",
		},
		Cluster: ClusterConfig{
			Name: "default",
		},
		HealthFile: "/tmp/kbridge-connector-healthy",
		Kubernetes: defaultKubernetesConfig(),
		Sync:       SyncConfig{Interval: DefaultSyncInterval},
	}
}

// DefaultConfigWithEnv returns a Config with defaults and environment variable overrides applied.
func DefaultConfigWithEnv() *Config {
	cfg := DefaultConfig()
	// Ignore error: no YAML file-based secrets to fail on; env FILE vars are allowed.
	_ = cfg.resolveSecrets()
	applyEnvOverrides(cfg)
	return cfg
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

// resolveSecrets resolves the connector token from file/env/inline sources.
// Precedence: KBRIDGE_CONNECTOR_TOKEN_FILE > KBRIDGE_CONNECTOR_TOKEN > token_file > inline > CONNECTOR_TOKEN.
// The legacy CONNECTOR_TOKEN is read last, only when none of the others gives a token.
func (c *Config) resolveSecrets() error {
	if p := os.Getenv("KBRIDGE_CONNECTOR_TOKEN_FILE"); p != "" {
		v, err := readSecretFile(p)
		if err != nil {
			return err
		}
		c.ControlPlane.Token = v
		return nil
	}
	token, err := resolveSecret(c.ControlPlane.Token, c.ControlPlane.TokenFile, "KBRIDGE_CONNECTOR_TOKEN")
	if err != nil {
		return err
	}
	if token != "" {
		c.ControlPlane.Token = token
		return nil
	}
	// Backwards-compatible CONNECTOR_TOKEN fallback.
	if v := os.Getenv("CONNECTOR_TOKEN"); v != "" {
		c.ControlPlane.Token = v
	}
	return nil
}

// LoadConfig reads configuration from a YAML file at the given path.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config file: %w", err)
	}

	cfg := DefaultConfig()
	// Strict, as the control plane's: a misspelt key would otherwise leave its default applied unseen.
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parsing config file %s: %w (correct or remove the key; docs/configuration.md lists every key)", path, err)
	}

	if err := cfg.resolveSecrets(); err != nil {
		return nil, fmt.Errorf("resolving secrets: %w", err)
	}

	// Apply environment variable overrides (non-secret fields).
	applyEnvOverrides(cfg)

	return cfg, nil
}

// applyEnvOverrides applies non-secret environment variable overrides to the config.
func applyEnvOverrides(cfg *Config) {
	if url := os.Getenv("KBRIDGE_CONTROL_PLANE_URL"); url != "" {
		cfg.ControlPlane.URL = url
	}
	if name := os.Getenv("KBRIDGE_CLUSTER_NAME"); name != "" {
		cfg.Cluster.Name = name
	}
	applyKubernetesEnv(cfg)
	applySyncEnv(cfg)
}

// applySyncEnv reads KBRIDGE_SYNC_INTERVAL; an unparsable value zeroes the
// interval so Validate refuses it rather than silently keeping the default.
func applySyncEnv(cfg *Config) {
	v := os.Getenv("KBRIDGE_SYNC_INTERVAL")
	if v == "" {
		return
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		d = 0
	}
	cfg.Sync.Interval = d
}

func applyKubernetesEnv(cfg *Config) {
	for env, dst := range map[string]*string{
		"KBRIDGE_KUBERNETES_SERVER":     &cfg.Kubernetes.Server,
		"KBRIDGE_KUBERNETES_CA_FILE":    &cfg.Kubernetes.CAFile,
		"KBRIDGE_KUBERNETES_TOKEN_FILE": &cfg.Kubernetes.TokenFile,
		"KBRIDGE_KUBECONFIG":            &cfg.Kubernetes.Kubeconfig,
	} {
		if v := os.Getenv(env); v != "" {
			*dst = v
		}
	}
	if v := os.Getenv("KBRIDGE_PROTECTED_NAMESPACES"); v != "" {
		cfg.ProtectedNamespaces = strings.Split(v, ",")
	}
}

// Validate checks if the configuration is valid.
func (c *Config) Validate() error {
	if err := checkControlPlaneAddress(c.ControlPlane.URL); err != nil {
		return err
	}
	if c.ControlPlane.Token == "" {
		return fmt.Errorf("control_plane.token is required: set KBRIDGE_CONNECTOR_TOKEN or KBRIDGE_CONNECTOR_TOKEN_FILE, or control_plane.token in the config file")
	}
	if c.Cluster.Name == "" {
		return fmt.Errorf("cluster.name is required")
	}
	if err := c.Kubernetes.validate(); err != nil {
		return err
	}
	if c.Sync.Interval <= 0 {
		return fmt.Errorf("sync.interval must be a positive duration such as 60s")
	}
	return nil
}

// checkControlPlaneAddress requires the gRPC target as host:port; a gRPC
// scheme prefix such as dns:/// is allowed.
func checkControlPlaneAddress(url string) error {
	addr := url
	if i := strings.Index(addr, ":///"); i > 0 {
		addr = addr[i+4:]
	}
	host, port, err := net.SplitHostPort(addr)
	n, perr := strconv.Atoi(port)
	if url == "" || err != nil || host == "" || perr != nil || n < 1 || n > 65535 {
		return fmt.Errorf("control_plane.url must be host:port, such as control-plane.example.com:9090 (the gRPC port, no https://), got %q", url)
	}
	return nil
}

func (k KubernetesConfig) validate() error {
	if k.Kubeconfig != "" {
		return nil
	}
	if k.Server == "" {
		return fmt.Errorf("kubernetes.server is required when no kubeconfig is set")
	}
	if k.TokenFile == "" {
		return fmt.Errorf("kubernetes.token_file is required")
	}
	return nil
}
