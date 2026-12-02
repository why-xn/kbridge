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
func loadSettings(args []string, lookup func(string) (string, bool)) (settings, []string, error) {
	getenv := func(k string) string { v, _ := lookup(k); return v }
	s := settings{Cluster: getenv("KBRIDGE_CLUSTER")}
	if err := blankTokenVariable(lookup); err != nil {
		return settings{}, nil, err
	}
	var err error
	if v := getenv("KBRIDGE_URL"); v != "" {
		if s.URL, err = parseControlPlaneURL(v, "KBRIDGE_URL"); err != nil {
			return settings{}, nil, err
		}
	}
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

// blankTokenVariable refuses a token variable that is set but blank: an
// unattended job whose secret did not resolve must not fall back to a person's
// sign-in, which it cannot do.
func blankTokenVariable(lookup func(string) (string, bool)) error {
	file, fileSet := lookup("KBRIDGE_TOKEN_FILE")
	token, tokenSet := lookup("KBRIDGE_TOKEN")
	name := ""
	switch {
	case fileSet && strings.TrimSpace(file) == "":
		name = "KBRIDGE_TOKEN_FILE"
	case tokenSet && strings.TrimSpace(token) == "" && !fileSet:
		name = "KBRIDGE_TOKEN"
	default:
		return nil
	}
	return &failure{kindUnauthenticated, name + " is set but empty: set it to the user token (kbu_...), or unset it to sign in with kb login"}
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
		return "", &failure{kindUnauthenticated, fmt.Sprintf("KBRIDGE_TOKEN_FILE %s is empty: write the user token (kbu_...) into it", file)}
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

// currentURL is the control plane URL: KBRIDGE_URL > config file; "" when
// neither holds a usable one (requireURL says why).
func currentURL() string {
	u, _ := requireURL()
	return u
}

// requireURL is the control plane URL for a command that calls it.
func requireURL() (string, error) {
	if active.URL != "" {
		return active.URL, nil // checked when the settings were read
	}
	raw := viper.GetString(ConfigKeyControlPlaneURL)
	if raw == "" {
		return "", errNoControlPlaneURL()
	}
	return parseControlPlaneURL(raw, fmt.Sprintf("%s in %s", ConfigKeyControlPlaneURL, configFile()))
}

// parseControlPlaneURL trims the trailing slashes of raw, which come from from,
// and refuses a value kb cannot call: a usage error, as a retry cannot fix it.
func parseControlPlaneURL(raw, from string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", final{&failure{kindUsage, fmt.Sprintf("%s %q is not a control plane URL: write it as https://HOST[:PORT], or http:// for a lab", from, raw)}}
	}
	return strings.TrimRight(raw, "/"), nil
}

// connectTimeout bounds reaching the control plane, so a host that does not
// answer fails within KBRIDGE_TIMEOUT, and within 10 s without it.
func connectTimeout() time.Duration {
	return min(commandTimeout(), 10*time.Second)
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
	stored := strings.TrimRight(viper.GetString(ConfigKeyControlPlaneURL), "/")
	return !active.FromEnvToken && active.URL != "" && active.URL != stored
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
