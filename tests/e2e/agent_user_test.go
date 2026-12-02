//go:build e2e
// +build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// agentUser is an AI agent's view of kbridge: a token user whose kb runs with
// a clean HOME and only KBRIDGE_* in its environment.
type agentUser struct {
	email, token, home string
}

const agentSleeperPod = "agent-bot-sleeper"

// TestAgentUser runs kb the way an AI agent does: a token and nothing else.
func TestAgentUser(t *testing.T) {
	bot := newAgentUser(t)
	t.Run("allowed command", bot.testAllowed)
	t.Run("policy refusal is denied", bot.testDenied)
	t.Run("protected namespace is refused", bot.testRefused)
	t.Run("timeout", bot.testTimeout)
	t.Run("unknown cluster", bot.testUnknownCluster)
	t.Run("connector token never leaves kb", bot.testConnectorToken)
	t.Run("whoami matches the policy", bot.testWhoami)
	t.Run("parallel clusters", bot.testParallelClusters)
	t.Run("rotate then revoke", bot.testRotateRevoke)
	if _, err := os.Stat(filepath.Join(bot.home, ".kbridge")); !os.IsNotExist(err) {
		t.Errorf("kb created %s/.kbridge (stat err %v); a token run must write no config", bot.home, err)
	}
}

// newAgentUser creates a token user bound to viewer and developer, waits for
// the connector to bind it in e2e-dev, and starts a pod there for it to exec into.
func newAgentUser(t *testing.T) *agentUser {
	t.Helper()
	u := createTokenUser(t, "agent-bot")
	bindAgentUser(t, u.email)
	startSleeperPod(t)
	return u
}

// createTokenUser creates a token user, deleted at cleanup, bound to no role.
func createTokenUser(t *testing.T, name string) *agentUser {
	t.Helper()
	u := &agentUser{email: fmt.Sprintf("%s-%d@e2e.test", name, time.Now().UnixNano()), home: t.TempDir()}
	stdout, stderr, code := u.adminKB(t, "admin", "users", "create", "--email", u.email, "--name", "Agent bot", "--token", "-o", "json")
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(stdout), &created); code != 0 || err != nil || !strings.HasPrefix(created.Token, "kbu_") {
		t.Fatalf("create token user: exit %d, err %v, stdout %q, stderr %q", code, err, stdout, stderr)
	}
	u.token = created.Token
	t.Cleanup(func() {
		doJSON(t, http.MethodDelete, *controlPlaneURL+"/api/v1/admin/users/"+created.ID, authToken, nil)
	})
	return u
}

// bindAgentUser gives email the developer's roles in the watched policy and
// waits until the connector has bound it in e2e-dev.
func bindAgentUser(t *testing.T, email string) {
	t.Helper()
	original, err := os.ReadFile(*rbacPolicyPath)
	if err != nil {
		t.Fatalf("read policy %s: %v (set -rbac-policy)", *rbacPolicyPath, err)
	}
	t.Cleanup(func() { restorePolicy(t, original) })
	writePolicy(t, string(original)+fmt.Sprintf("  - subject: %s\n    roles: [\"viewer\", \"developer\"]\n", email))
	if !poll(syncWait, func() bool {
		return strings.Contains(bindingUsers(t, devNamespace, developerBinding), "kbridge:"+email)
	}) {
		t.Fatalf("%s in %s does not list %s after %s", developerBinding, devNamespace, email, syncWait)
	}
}

func startSleeperPod(t *testing.T) {
	t.Helper()
	kubectl := func(args ...string) {
		if out, err := exec.Command("kubectl", append([]string{"-n", devNamespace}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("kubectl %v: %v: %s", args, err, out)
		}
	}
	kubectl("delete", "pod", agentSleeperPod, "--ignore-not-found")
	kubectl("run", agentSleeperPod, "--image=busybox:1.36", "--restart=Never", "--command", "--", "sleep", "3600")
	t.Cleanup(func() {
		_ = exec.Command("kubectl", "delete", "pod", agentSleeperPod, "-n", devNamespace, "--wait=false").Run()
	})
	kubectl("wait", "--for=condition=Ready", "pod/"+agentSleeperPod, "--timeout=60s")
}

// kb runs bin/kb with HOME set to u.home and env as the only other settings.
func (u *agentUser) kb(t *testing.T, env map[string]string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(getCLIPath(), args...)
	cmd.Env = []string{"HOME=" + u.home, "PATH=" + os.Getenv("PATH")}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run kb: %v", err)
	}
	return stdout.String(), stderr.String(), code
}

// as runs kb with token, on the e2e cluster, with JSON errors.
func (u *agentUser) as(t *testing.T, token string, args ...string) (string, string, int) {
	t.Helper()
	return u.kb(t, map[string]string{"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": token,
		"KBRIDGE_CLUSTER": *clusterName, "KBRIDGE_ERROR_FORMAT": "json"}, args...)
}

// adminKB runs kb as the e2e admin, from the environment like the bot.
func (u *agentUser) adminKB(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	return u.kb(t, map[string]string{"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": authToken}, args...)
}

// assertFailure checks kb's exit code and the kind of its JSON error.
func assertFailure(t *testing.T, stderr string, code, wantCode int, wantKind string) {
	t.Helper()
	var e struct {
		Error struct {
			Kind, Message string
			Retryable     bool
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stderr)), &e); err != nil {
		t.Errorf("stderr is not one JSON error (%v): %q", err, stderr)
	}
	if code != wantCode || e.Error.Kind != wantKind || e.Error.Message == "" {
		t.Errorf("want exit %d kind %q with a message, got exit %d: %s", wantCode, wantKind, code, stderr)
	}
}

func (u *agentUser) testAllowed(t *testing.T) {
	stdout, stderr, code := u.as(t, u.token, "get", "pods", "-n", devNamespace)
	if code != 0 || !strings.Contains(stdout, agentSleeperPod) {
		t.Fatalf("get pods: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func (u *agentUser) testDenied(t *testing.T) {
	_, stderr, code := u.as(t, u.token, "delete", "pod", "nothing-here", "-n", "default")
	assertFailure(t, stderr, code, 12, "denied")
}

func (u *agentUser) testRefused(t *testing.T) {
	_, stderr, code := u.as(t, u.token, "get", "pods", "-n", connectorNamespace)
	assertFailure(t, stderr, code, 13, "refused")
	if got := u.lastAuditStatus(t, connectorNamespace); got != "refused" {
		t.Errorf("audit row for the refused command: want refused like its kind, got %q", got)
	}
}

// lastAuditStatus is the status of the newest audit row for u in namespace.
func (u *agentUser) lastAuditStatus(t *testing.T, namespace string) string {
	t.Helper()
	q := url.Values{"user": {u.email}, "namespace": {namespace}}
	body, code := httpGetAuth(t, *controlPlaneURL+"/api/v1/admin/audit?"+q.Encode(), authToken)
	var resp struct {
		Logs []struct {
			Status string `json:"status"`
		} `json:"logs"`
	}
	if err := json.Unmarshal(body, &resp); code != http.StatusOK || err != nil || len(resp.Logs) == 0 {
		t.Fatalf("audit for %s in %s: %d %v %s", u.email, namespace, code, err, body)
	}
	return resp.Logs[0].Status
}

func (u *agentUser) testTimeout(t *testing.T) {
	start := time.Now()
	_, stderr, code := u.kb(t, map[string]string{"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": u.token,
		"KBRIDGE_CLUSTER": *clusterName, "KBRIDGE_ERROR_FORMAT": "json", "KBRIDGE_TIMEOUT": "2s"},
		"exec", agentSleeperPod, "-n", devNamespace, "--", "sleep", "30")
	assertFailure(t, stderr, code, 15, "timeout")
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("a 2s timeout took %s", took)
	}
}

func (u *agentUser) testUnknownCluster(t *testing.T) {
	_, stderr, code := u.kb(t, map[string]string{"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": u.token,
		"KBRIDGE_CLUSTER": "no-such-cluster", "KBRIDGE_ERROR_FORMAT": "json"}, "get", "pods")
	assertFailure(t, stderr, code, 14, "cluster_unavailable")
}

// testConnectorToken uses a cluster name no other request carries, so the
// control plane log shows whether kb sent anything.
func (u *agentUser) testConnectorToken(t *testing.T) {
	probe := fmt.Sprintf("connector-probe-%d", time.Now().UnixNano())
	_, stderr, code := u.kb(t, map[string]string{"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": connectorTokenForLog(t),
		"KBRIDGE_CLUSTER": probe, "KBRIDGE_ERROR_FORMAT": "json"}, "get", "pods")
	assertFailure(t, stderr, code, 11, "unauthenticated")
	if strings.Contains(controlPlaneLog(t), probe) {
		t.Errorf("a request with the connector token reached the control plane (%s in its log)", probe)
	}
}

// connectorTokenForLog issues a real connector token; it is revoked at cleanup.
func connectorTokenForLog(t *testing.T) string {
	t.Helper()
	id, token := createConnectorToken(t, fmt.Sprintf("e2e-connector-%d", time.Now().UnixNano()))
	t.Cleanup(func() {
		doJSON(t, http.MethodDelete, *controlPlaneURL+"/api/v1/admin/connector-tokens/"+id, authToken, nil)
	})
	return token
}

func controlPlaneLog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(*controlPlanePidfile), "control-plane.log"))
	if err != nil {
		t.Fatalf("read control plane log: %v", err)
	}
	return string(b)
}

func (u *agentUser) testWhoami(t *testing.T) {
	stdout, stderr, code := u.as(t, u.token, "whoami", "-o", "json")
	var me struct {
		Email       string   `json:"email"`
		SignIn      string   `json:"sign_in"`
		Roles       []string `json:"roles"`
		DefaultRole bool     `json:"default_role"`
		Expires     string   `json:"token_expires_at"`
		Access      []struct {
			Cluster    string   `json:"cluster"`
			Namespaces []string `json:"namespaces"`
			Level      string   `json:"level"`
		} `json:"access"`
	}
	if err := json.Unmarshal([]byte(stdout), &me); code != 0 || err != nil {
		t.Fatalf("whoami: exit %d, err %v, stdout %q, stderr %q", code, err, stdout, stderr)
	}
	// The policy binds developer (read-write in e2e-dev, listed first) and
	// viewer (read-only in every namespace), both on every cluster.
	var access []string
	for _, a := range me.Access {
		access = append(access, a.Cluster+"/"+strings.Join(a.Namespaces, ",")+"/"+a.Level)
	}
	if me.Email != u.email || me.SignIn != "token" || me.DefaultRole || me.Expires == "" ||
		strings.Join(me.Roles, ",") != "viewer,developer" ||
		strings.Join(access, " ") != "*/"+devNamespace+"/read-write */*/read-only" {
		t.Errorf("whoami does not match the policy (developer read-write in %s, viewer read-only everywhere): %s", devNamespace, stdout)
	}
}

// testParallelClusters runs two kb processes at once, each on its own cluster
// from KBRIDGE_CLUSTER: one connected, one registered with no connector.
func (u *agentUser) testParallelClusters(t *testing.T) {
	offline := fmt.Sprintf("e2e-offline-%d", time.Now().UnixNano())
	if stdout, stderr, code := u.adminKB(t, "admin", "connector-tokens", "create", "--cluster", offline); code != 0 {
		t.Fatalf("register %s: exit %d: %s %s", offline, code, stdout, stderr)
	}
	before := userConfig(t)
	codes, stderrs := make([]int, 2), make([]string, 2)
	var wg sync.WaitGroup
	for i, cluster := range []string{*clusterName, offline} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, stderrs[i], codes[i] = u.kb(t, map[string]string{"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": u.token,
				"KBRIDGE_CLUSTER": cluster, "KBRIDGE_ERROR_FORMAT": "json"}, "get", "pods", "-n", devNamespace)
		}()
	}
	wg.Wait()
	if codes[0] != 0 {
		t.Errorf("connected cluster: exit %d: %s", codes[0], stderrs[0])
	}
	assertFailure(t, stderrs[1], codes[1], 14, "cluster_unavailable")
	if after := userConfig(t); after != before {
		t.Errorf("a token run changed ~/.kbridge/config.yaml")
	}
}

// userConfig is the harness's CLI config, which a token run must not touch.
func userConfig(t *testing.T) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	b, err := os.ReadFile(filepath.Join(home, ".kbridge", "config.yaml"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read CLI config: %v", err)
	}
	return string(b)
}

func (u *agentUser) testRotateRevoke(t *testing.T) {
	stdout, stderr, code := u.adminKB(t, "admin", "users", "token", "rotate", u.email, "-o", "json")
	var rotated struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(stdout), &rotated); code != 0 || err != nil || !strings.HasPrefix(rotated.Token, "kbu_") {
		t.Fatalf("rotate: exit %d, err %v, stdout %q, stderr %q", code, err, stdout, stderr)
	}
	for name, tok := range map[string]string{"old": u.token, "new": rotated.Token} {
		if _, stderr, code := u.as(t, tok, "get", "pods", "-n", devNamespace); code != 0 {
			t.Errorf("after rotate the %s token: exit %d: %s", name, code, stderr)
		}
	}
	if stdout, stderr, code := u.adminKB(t, "admin", "users", "token", "revoke", u.email); code != 0 {
		t.Fatalf("revoke: exit %d: %s %s", code, stdout, stderr)
	}
	for name, tok := range map[string]string{"old": u.token, "new": rotated.Token} {
		_, stderr, code := u.as(t, tok, "get", "pods", "-n", devNamespace)
		assertFailure(t, stderr, code, 11, "unauthenticated")
		if t.Failed() {
			t.Logf("after revoke, the %s token", name)
		}
	}
}
