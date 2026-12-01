package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"

	"github.com/spf13/viper"
)

// Why kbridge stopped a command. The values and their exit codes are a
// contract with scripts and AI agents: never rename or renumber one.
const (
	kindUsage              = "usage"
	kindUnauthenticated    = "unauthenticated"
	kindDenied             = "denied"
	kindRefused            = "refused"
	kindClusterUnavailable = "cluster_unavailable"
	kindTimeout            = "timeout"
	kindUnavailable        = "unavailable"
)

var exitCodes = map[string]int{
	kindUsage: 10, kindUnauthenticated: 11, kindDenied: 12, kindRefused: 13,
	kindClusterUnavailable: 14, kindTimeout: 15, kindUnavailable: 16,
}

// failure is a command kbridge itself stopped, as opposed to one that ran and
// failed on its own: Kind says what the caller can do about it.
type failure struct{ Kind, Message string }

func (f *failure) Error() string { return f.Message }

// exitCode is a remote command's own exit status, passed through untouched.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// exitCodeFor maps a kind to kb's exit code; a kind this kb does not know is
// still a failure of the service, so it gets unavailable's code.
func exitCodeFor(kind string) int {
	if code, ok := exitCodes[kind]; ok {
		return code
	}
	return exitCodes[kindUnavailable]
}

// retryable reports whether the same command may succeed later unchanged.
func retryable(kind string) bool {
	return kind == kindClusterUnavailable || kind == kindTimeout || kind == kindUnavailable
}

// printFailure writes today's "Error: ..." line, or one JSON object for a machine.
func printFailure(w io.Writer, f *failure, jsonFormat bool) {
	if !jsonFormat {
		fmt.Fprintf(w, "Error: %s\n", f.Message)
		return
	}
	type body struct {
		Kind      string `json:"kind"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]body{"error": {f.Kind, f.Message, retryable(f.Kind)}})
}

// report prints err the way the caller asked and returns the process exit code.
func report(err error, w io.Writer) int {
	if err == nil {
		return 0
	}
	var code exitCode
	if errors.As(err, &code) {
		return int(code)
	}
	f := &failure{Kind: kindOf(err), Message: err.Error()}
	printFailure(w, f, active.JSONErrors)
	return exitCodeFor(f.Kind)
}

// kindOf classifies err. What is left after the control plane's kinds and
// network failures was raised by kb on this machine: a bad flag, file or setting.
func kindOf(err error) string {
	var f *failure
	var ue *url.Error
	switch {
	case errors.As(err, &f):
		return f.Kind
	case errors.Is(err, errConnectorToken):
		return kindUnauthenticated
	case errors.As(err, &ue) && ue.Timeout():
		return kindTimeout
	case errors.As(err, &ue):
		return kindUnavailable
	}
	return kindUsage
}

// httpFailure gives msg the kind the control plane put in body, else the one
// its status implies (older servers and bodies that carry no kind).
func httpFailure(status int, body []byte, msg string) *failure {
	var e struct {
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal(body, &e)
	return &failure{kindOr(e.Kind, statusKind(status)), msg}
}

// kindOr is kind when this kb knows it, else fallback: a server is never
// trusted to invent an exit code.
func kindOr(kind, fallback string) string {
	if _, known := exitCodes[kind]; known {
		return kind
	}
	return fallback
}

func statusKind(status int) string {
	switch status {
	case 400, 409, 422:
		return kindUsage
	case 401:
		return kindUnauthenticated
	case 403:
		return kindDenied
	}
	return kindUnavailable
}

// refusedAuth is the failure for a 401 whose body is b. 'kb login' cannot fix
// a token from the environment, so that gets the API's own message instead of
// msg: it tells a connector token from one that was rejected or has expired.
func refusedAuth(b []byte, msg string) *failure {
	if !active.FromEnvToken {
		return notSignedIn(msg)
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) != nil || e.Error == "" {
		e.Error = "invalid or expired token"
	}
	return &failure{kindUnauthenticated, fmt.Sprintf("the token from the environment was refused: %s; set a new user token in KBRIDGE_TOKEN", e.Error)}
}

// notSignedIn is the failure for a request the control plane would not
// authenticate. When the stored session was withheld from KBRIDGE_URL, msg is
// replaced to say so, since 'kb login' alone is not the only way out.
func notSignedIn(msg string) *failure {
	if sessionWithheld() && viper.GetString(ConfigKeyToken) != "" {
		msg = fmt.Sprintf("not signed in to %s: the stored session is for another control plane; run 'kb login' or set KBRIDGE_TOKEN", active.URL)
	}
	return &failure{kindUnauthenticated, msg}
}
