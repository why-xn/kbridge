package cli

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// settings are what one kb invocation runs with. Precedence, highest first:
// the --cluster flag, KBRIDGE_* environment variables, the config file.
type settings struct {
	URL, Token, Cluster      string
	Timeout                  time.Duration
	JSONErrors, FromEnvToken bool
}

// active holds the settings of the running invocation, set once by run.
var active settings

var errConnectorToken = errors.New("this is a connector token: it connects a cluster and cannot be used to sign in")

var errClusterValue = errors.New("--cluster needs a cluster name, as in --cluster prod")

// loadSettings reads the environment and takes --cluster out of args, so
// parallel runs can each name a cluster without 'kb clusters use'.
func loadSettings(args []string, getenv func(string) string) (settings, []string, error) {
	s := settings{URL: getenv("KBRIDGE_URL"), Cluster: getenv("KBRIDGE_CLUSTER")}
	var err error
	// Trimmed as the token file is: a stray newline would fail as a bad header.
	if s.Token, err = envToken(strings.TrimSpace(getenv("KBRIDGE_TOKEN")), getenv("KBRIDGE_TOKEN_FILE")); err != nil {
		return settings{}, nil, err
	}
	s.FromEnvToken = s.Token != ""
	if s.Timeout, err = envTimeout(getenv("KBRIDGE_TIMEOUT")); err != nil {
		return settings{}, nil, err
	}
	if s.JSONErrors, err = envErrorFormat(getenv("KBRIDGE_ERROR_FORMAT")); err != nil {
		return settings{}, nil, err
	}
	rest, cluster, err := stripClusterFlag(args)
	if err != nil {
		return settings{}, nil, err
	}
	if cluster != "" {
		s.Cluster = cluster
	}
	return s, rest, nil
}

// envToken returns the token from KBRIDGE_TOKEN or the file KBRIDGE_TOKEN_FILE
// names, refusing a connector token before any request carries it.
func envToken(token, file string) (string, error) {
	if token != "" && file != "" {
		return "", errors.New("both KBRIDGE_TOKEN and KBRIDGE_TOKEN_FILE are set: set only one")
	}
	if file != "" {
		var err error
		if token, err = readTokenFile(file); err != nil {
			return "", err
		}
	}
	if strings.HasPrefix(token, "kbat_") || strings.HasPrefix(token, "kbc_") {
		return "", errConnectorToken
	}
	return token, nil
}

// maxTokenFile bounds KBRIDGE_TOKEN_FILE: a token is 47 bytes.
const maxTokenFile = 4096

// readTokenFile reads the token from a regular file of at most maxTokenFile
// bytes. A device or FIFO would hang kb or exhaust its memory, so it is
// refused before it is opened.
func readTokenFile(file string) (string, error) {
	if fi, err := os.Stat(file); err != nil {
		return "", fmt.Errorf("reading KBRIDGE_TOKEN_FILE: %w", err)
	} else if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("KBRIDGE_TOKEN_FILE %s is not a regular file: point it at the file that holds the token", file)
	}
	f, err := os.Open(file)
	if err != nil {
		return "", fmt.Errorf("reading KBRIDGE_TOKEN_FILE: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTokenFile+1))
	switch {
	case err != nil:
		return "", fmt.Errorf("reading KBRIDGE_TOKEN_FILE: %w", err)
	case len(b) > maxTokenFile:
		return "", fmt.Errorf("KBRIDGE_TOKEN_FILE %s is longer than %d bytes: it must hold only the token", file, maxTokenFile)
	case strings.TrimSpace(string(b)) == "":
		return "", fmt.Errorf("KBRIDGE_TOKEN_FILE %s is empty", file)
	}
	return strings.TrimSpace(string(b)), nil
}

// envTimeout parses KBRIDGE_TIMEOUT; the control plane allows at most
// defaultKubectlTimeout, so a longer value is refused rather than cut short.
func envTimeout(v string) (time.Duration, error) {
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Second || d > defaultKubectlTimeout {
		return 0, fmt.Errorf("KBRIDGE_TIMEOUT=%q is not allowed: set a duration from 1s to %s, as in 90s or 2m", v, defaultKubectlTimeout)
	}
	return d, nil
}

func envErrorFormat(v string) (bool, error) {
	switch v {
	case "":
		return false, nil
	case "json":
		return true, nil
	}
	return false, fmt.Errorf("KBRIDGE_ERROR_FORMAT=%q is not supported: set it to json or leave it unset", v)
}

// stripClusterFlag removes --cluster from args, last one winning. kubectl
// commands are not flag-parsed, so it must go before dispatch; after a bare
// "--" the words belong to the remote command, and admin commands keep their
// own --cluster filter.
func stripClusterFlag(args []string) ([]string, string, error) {
	if len(args) > 0 && args[0] == "admin" {
		return args, "", nil
	}
	rest, cluster := make([]string, 0, len(args)), ""
	for i := 0; i < len(args); i++ {
		a, isFlag := args[i], args[i] == "--cluster"
		switch {
		case a == "--":
			return append(rest, args[i:]...), cluster, nil
		case isFlag && (i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-")):
			return nil, "", errClusterValue
		case isFlag:
			i++
			cluster = args[i]
		case strings.HasPrefix(a, "--cluster="):
			if cluster = strings.TrimPrefix(a, "--cluster="); cluster == "" {
				return nil, "", errClusterValue
			}
		default:
			rest = append(rest, a)
		}
	}
	return rest, cluster, nil
}

// currentCluster is the cluster a command runs on: flag > KBRIDGE_CLUSTER > config file.
func currentCluster() string {
	if active.Cluster != "" {
		return active.Cluster
	}
	return viper.GetString(ConfigKeyCurrentCluster)
}

// currentURL is the control plane URL: KBRIDGE_URL > config file.
func currentURL() string {
	if active.URL != "" {
		return active.URL
	}
	return viper.GetString(ConfigKeyControlPlaneURL)
}

// currentToken is the bearer token: the environment's, else the stored session's.
func currentToken() string {
	if active.FromEnvToken {
		return active.Token
	}
	if sessionWithheld() {
		return ""
	}
	return viper.GetString(ConfigKeyToken)
}

// storedRefreshToken is empty with a token from the environment: that token is
// never refreshed, so nothing is ever written back.
func storedRefreshToken() string {
	if active.FromEnvToken || sessionWithheld() {
		return ""
	}
	return viper.GetString(ConfigKeyRefreshToken)
}

// sessionWithheld reports that KBRIDGE_URL names another control plane than
// the one the stored session was issued by. A session is a credential for one
// control plane, and an environment variable must not redirect it elsewhere.
func sessionWithheld() bool {
	stored := strings.TrimSuffix(viper.GetString(ConfigKeyControlPlaneURL), "/")
	return !active.FromEnvToken && active.URL != "" && strings.TrimSuffix(active.URL, "/") != stored
}

// warnCleartextCredential prints one line on stderr when this invocation
// holds a token or session for an http:// URL off this machine. A warning,
// not an error: a lab control plane on plain http is a choice.
func warnCleartextCredential() {
	if currentToken() != "" {
		warnPlainHTTP(currentURL())
	}
}

func warnPlainHTTP(rawURL string) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "http" || isLoopback(u.Hostname()) {
		return
	}
	fmt.Fprintf(rootCmd.ErrOrStderr(), "warning: %s is plain http: the token or session crosses the network unencrypted; use https\n", rawURL)
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// commandTimeout bounds a one-shot command: KBRIDGE_TIMEOUT, else the control plane's maximum.
func commandTimeout() time.Duration {
	if active.Timeout > 0 {
		return active.Timeout
	}
	return defaultKubectlTimeout
}

// errNoCluster leaves out 'kb clusters use' with a token from the
// environment, which refuses it.
func errNoCluster() error {
	if active.FromEnvToken {
		return errors.New("no cluster selected: pass --cluster <name> or set KBRIDGE_CLUSTER")
	}
	return errors.New("no cluster selected: pass --cluster <name>, set KBRIDGE_CLUSTER, or run 'kb clusters use <name>'")
}
