package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/viper"
	"github.com/why-xn/kbridge/internal/execframe"
	"github.com/why-xn/kbridge/internal/kubeargs"
	"golang.org/x/net/http2"
	"golang.org/x/term"
)

type execTarget struct {
	namespace string
	pod       string
	container string
	command   []string
	tty       bool
	stdin     bool
	reason    string
	attach    bool // kubectl attach, which joins the container's own process: no command
}

// execUsage and attachUsage are the forms the interactive path runs.
const (
	execUsage   = "kb exec [-n NAMESPACE] [-c CONTAINER] -i|-t POD -- COMMAND..."
	attachUsage = "kb attach [-n NAMESPACE] [-c CONTAINER] -i|-t POD"
)

// parseExecArgs reads an interactive exec or attach (-i and/or -t), with
// kubectl's own flag tables. ok is false for any other line and for a
// non-interactive exec, which the one-shot path runs (attach is refused there).
// A flag the interactive path does not carry is refused: dropping it would run
// another command than the one typed.
func parseExecArgs(args []string) (execTarget, bool, error) {
	line, err := kubeargs.Parse(args)
	if err != nil || (line.Verb() != "exec" && line.Verb() != "attach") || !(flagSet(line, "--stdin") || flagSet(line, "--tty")) {
		return execTarget{}, false, nil
	}
	tgt := execTarget{stdin: flagSet(line, "--stdin"), tty: flagSet(line, "--tty"), command: line.Dash, attach: line.Verb() == "attach"}
	if err := tgt.readFlags(line.Flags); err != nil {
		return execTarget{}, true, err
	}
	switch {
	case tgt.attach && (len(line.Words) != 1 || line.HasDash):
		return execTarget{}, true, &failure{kindUsage, "kb attach needs one pod and no command: " + attachUsage}
	case !tgt.attach && (len(line.Words) != 1 || len(tgt.command) == 0):
		return execTarget{}, true, &failure{kindUsage, "kb exec needs one pod, and the command after --: " + execUsage}
	}
	tgt.pod = line.Words[0]
	return tgt, true, nil
}

// readFlags takes the namespace and container, and refuses any flag the interactive path does not carry.
func (tgt *execTarget) readFlags(flags []kubeargs.Flag) error {
	for _, f := range flags {
		switch f.Name {
		case "--namespace":
			tgt.namespace = f.Value
		case "--container":
			tgt.container = f.Value
		case "--stdin", "--tty":
		default:
			if tgt.attach {
				return &failure{kindUsage, fmt.Sprintf("flag %s is not supported by kb attach: %s", f.Name, attachUsage)}
			}
			return &failure{kindUsage, fmt.Sprintf("flag %s is not supported by an interactive kb exec: %s", f.Name, execUsage)}
		}
	}
	return nil
}

func httpStatusError(resp *http.Response) error {
	body, _ := io.ReadAll(resp.Body)
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return refusedAuth(body, "authentication required, run kb login")
	case http.StatusForbidden:
		return httpFailure(resp.StatusCode, body, policyRejectionError(body).Error())
	case http.StatusNotFound:
		return clusterNotFound(resp.StatusCode, body, currentCluster())
	case http.StatusServiceUnavailable:
		return httpFailure(resp.StatusCode, body, "cluster connector is disconnected")
	case http.StatusTooManyRequests:
		return httpFailure(resp.StatusCode, body, "too many concurrent sessions")
	default:
		return httpFailure(resp.StatusCode, body, fmt.Sprintf("exec failed: %s: %s", resp.Status, strings.TrimSpace(string(body))))
	}
}

// refreshTokenViaHTTP exchanges a refresh token for a new access/refresh pair.
// It is used by the streaming connect paths that bypass ControlPlaneClient.doRequest.
func refreshTokenViaHTTP(controlPlaneURL, refreshToken string, insecure bool) (newAccess, newRefresh string, err error) {
	body, _ := json.Marshal(map[string]string{"refresh_token": refreshToken})
	req, err := http.NewRequest(http.MethodPost, controlPlaneURL+"/auth/refresh", bytes.NewReader(body))
	if err != nil {
		return "", "", fmt.Errorf("creating refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec
	}
	c := &http.Client{Transport: tr}
	resp, err := c.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("refresh request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("refresh failed with status %d", resp.StatusCode)
	}
	var lr LoginResponse
	if err := json.NewDecoder(resp.Body).Decode(&lr); err != nil {
		return "", "", fmt.Errorf("decoding refresh response: %w", err)
	}
	return lr.AccessToken, lr.RefreshToken, nil
}

// runExecInteractive opens the bidi exec stream and bridges the local terminal.
func runExecInteractive(controlPlaneURL, cluster, token string, tgt execTarget, insecure bool) error {
	if tgt.pod == "" {
		return fmt.Errorf("exec requires a pod name")
	}

	rows, cols := uint16(24), uint16(80)
	stdinFd := int(os.Stdin.Fd())
	isTTY := tgt.tty && term.IsTerminal(stdinFd)
	if isTTY {
		if w, h, err := term.GetSize(stdinFd); err == nil {
			cols, rows = uint16(w), uint16(h)
		}
	}

	reqURL := execURL(controlPlaneURL, cluster, tgt, rows, cols)
	client, err := http2Client(controlPlaneURL, insecure)
	if err != nil {
		return err
	}

	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, reqURL, pr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connecting: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		refreshToken := storedRefreshToken()
		if refreshToken != "" {
			newAccess, newRefresh, rerr := refreshTokenViaHTTP(controlPlaneURL, refreshToken, insecure)
			if rerr == nil {
				viper.Set(ConfigKeyToken, newAccess)
				viper.Set(ConfigKeyRefreshToken, newRefresh)
				_ = saveConfig()
				token = newAccess

				// Rebuild the pipe and request for the retry.
				pr, pw = io.Pipe()
				req2, err2 := http.NewRequest(http.MethodPost, reqURL, pr)
				if err2 != nil {
					return err2
				}
				req2.Header.Set("Authorization", "Bearer "+token)
				resp, err = client.Do(req2)
				if err != nil {
					return fmt.Errorf("connecting: %w", err)
				}
			}
		}
	}

	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return httpStatusError(resp)
	}

	// Raw mode only after a successful 200, restored on every exit path.
	var restore func()
	if isTTY {
		old, err := term.MakeRaw(stdinFd)
		if err == nil {
			restore = func() { _ = term.Restore(stdinFd, old) }
			defer restore()
		}
	}
	stopSig := make(chan os.Signal, 1)
	notifyStopSignals(stopSig)
	go func() {
		<-stopSig
		if restore != nil {
			restore()
		}
		os.Exit(1)
	}()

	// stdin -> STDIN frames
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				if werr := execframe.Encode(pw, execframe.Stdin, buf[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				_ = pw.Close() // half-close request: send EOF to remote stdin
				return
			}
		}
	}()

	// SIGWINCH -> RESIZE frames
	if isTTY {
		winch := make(chan os.Signal, 1)
		notifyWinchSignals(winch)
		go func() {
			for range winch {
				if w, h, err := term.GetSize(stdinFd); err == nil {
					_ = execframe.Encode(pw, execframe.Resize, execframe.EncodeResize(uint16(h), uint16(w)))
				}
			}
		}()
	}

	// response frames -> stdout/stderr; EXIT ends the session
	for {
		t, payload, derr := execframe.Decode(resp.Body)
		if derr != nil {
			return sessionEnd(-1, "") // closed without an exit frame
		}
		switch t {
		case execframe.Stdout:
			os.Stdout.Write(payload) //nolint:errcheck
		case execframe.Stderr:
			os.Stderr.Write(payload) //nolint:errcheck
		case execframe.Exit:
			code, msg, _ := execframe.DecodeExit(payload)
			if restore != nil {
				restore()
			}
			if code >= 0 && msg != "" {
				fmt.Fprintln(os.Stderr, msg)
			}
			return sessionEnd(code, msg)
		}
	}
}

// connectorGone is the control plane's reason for a session or stream whose
// connector went away, its one cluster_unavailable reason.
const connectorGone = "connector disconnected"

// sessionEnd is the result of an interactive session's exit code and message.
// A session that never finished (-1) failed as a cut stream does.
func sessionEnd(code int32, msg string) error {
	switch {
	case code == 0:
		return nil
	case code > 0:
		return exitCode(code)
	case msg == connectorGone:
		return &failure{kindClusterUnavailable, msg}
	case msg == "":
		return &failure{kindUnavailable, "the session ended before the command finished; run it again"}
	}
	return &failure{kindUnavailable, msg}
}

func execURL(controlPlaneURL, cluster string, tgt execTarget, rows, cols uint16) string {
	q := url.Values{}
	q.Set("pod", tgt.pod)
	if tgt.container != "" {
		q.Set("container", tgt.container)
	}
	if tgt.namespace != "" {
		q.Set("namespace", tgt.namespace)
	}
	for _, a := range tgt.command {
		q.Add("command", a)
	}
	if tgt.tty {
		q.Set("tty", "true")
	}
	if tgt.reason != "" {
		q.Set("reason", tgt.reason)
	}
	if tgt.attach {
		q.Set("verb", "attach")
	}
	q.Set("rows", strconv.Itoa(int(rows)))
	q.Set("cols", strconv.Itoa(int(cols)))
	return fmt.Sprintf("%s/api/v1/clusters/%s/exec/attach?%s", controlPlaneURL, url.PathEscape(cluster), q.Encode())
}

// http2Client returns a client that forces HTTP/2 over the control plane URL scheme.
func http2Client(controlPlaneURL string, insecure bool) (*http.Client, error) {
	u, err := url.Parse(controlPlaneURL)
	if err != nil {
		return nil, fmt.Errorf("parsing control plane url: %w", err)
	}
	if u.Scheme == "https" {
		return &http.Client{Transport: &http2.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec
		}}, nil
	}
	// cleartext h2c
	return &http.Client{Transport: &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}, nil
}

// stdinIsTerminal is a variable so tests do not depend on the runner's terminal.
var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// withoutTTY drops a TTY request that no terminal can serve, keeping -i.
func withoutTTY(tgt execTarget, warn io.Writer) execTarget {
	if tgt.tty && !stdinIsTerminal() {
		tgt.tty = false
		fmt.Fprintln(warn, "warning: no terminal on stdin, running without -t")
	}
	return tgt
}

// execInteractiveFromConfig reads viper config and delegates to runExecInteractive.
func execInteractiveFromConfig(tgt execTarget) error {
	controlPlaneURL, err := requireURL()
	if err != nil {
		return err
	}
	selected := currentCluster()
	if selected == "" {
		return errNoCluster()
	}
	token := currentToken()
	insecure := viper.GetBool(ConfigKeyInsecure)
	return runExecInteractive(controlPlaneURL, selected, token, withoutTTY(tgt, os.Stderr), insecure)
}
