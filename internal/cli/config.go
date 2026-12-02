package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/viper"
)

// Config keys
const (
	ConfigKeyControlPlaneURL = "control_plane_url"
	ConfigKeyCurrentCluster  = "current_cluster"
	ConfigKeyToken           = "token"
	ConfigKeyRefreshToken    = "refresh_token"
	// ConfigKeyInsecure skips TLS certificate verification (development only).
	ConfigKeyInsecure = "insecure_skip_verify"
)

// configDir returns the kbridge config directory path
func configDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error: unable to find home directory:", err)
		os.Exit(1)
	}
	return filepath.Join(home, ".kbridge")
}

// configFile returns the full path to the config file; KBRIDGE_CLI_CONFIG
// overrides it. Not KBRIDGE_CONFIG: that names the control plane's or the
// connector's own YAML, which kb login must never write a session into.
func configFile() string {
	if path := os.Getenv("KBRIDGE_CLI_CONFIG"); path != "" {
		return path
	}
	return filepath.Join(configDir(), "config.yaml")
}

// initConfig reads in config file and ENV variables if set
func initConfig() {
	// Set defaults
	viper.SetDefault(ConfigKeyControlPlaneURL, "")
	viper.SetDefault(ConfigKeyCurrentCluster, "")
	viper.SetDefault(ConfigKeyToken, "")
	viper.SetDefault(ConfigKeyRefreshToken, "")
	viper.SetDefault(ConfigKeyInsecure, false)

	// A token from the environment is the whole session: touch no file, and
	// look for no home directory, which a minimal container may not have.
	if active.FromEnvToken {
		return
	}
	viper.SetConfigFile(configFile())
	viper.SetConfigType("yaml")

	// Read config file if it exists
	if err := viper.ReadInConfig(); err != nil {
		// It's okay if the config file doesn't exist yet
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			// Only report error if it's not a "file not found" error
			if !os.IsNotExist(err) {
				fmt.Fprintln(os.Stderr, "Warning: error reading config file:", err)
			}
		}
	}
}

// errNoControlPlaneURL explains how to point the CLI at a control plane. There
// is no CLI command for it, so it names the config file and key to set.
func errNoControlPlaneURL() error {
	if active.FromEnvToken {
		return errors.New("control plane URL not set: a token comes from the environment, so set KBRIDGE_URL too")
	}
	return fmt.Errorf("control plane URL not configured: add '%s: <url>' to %s, then run 'kb login'", ConfigKeyControlPlaneURL, configFile())
}

// saveConfig writes the current configuration to the config file
func saveConfig() error {
	if active.FromEnvToken {
		return errors.New("kb writes no config while the token comes from the environment: pass --cluster <name> or set KBRIDGE_CLUSTER instead")
	}
	// Created only here: a kb that saves nothing, as a failed login, leaves no trace.
	if err := os.MkdirAll(filepath.Dir(configFile()), 0700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	if err := viper.WriteConfigAs(configFile()); err != nil {
		return err
	}
	// viper writes 0644 and the file holds tokens; fixes an existing file too.
	return os.Chmod(configFile(), 0600)
}
