//go:build e2e
// +build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// connectorSlots is how many one-shot commands a connector runs at once
// (maxConcurrentCommands in internal/connector).
const connectorSlots = 4

// TestOneShot covers how a connector runs one-shot commands: side by side, and
// stopped as soon as the client that asked for one goes away.
func TestOneShot(t *testing.T) {
	if _, stderr, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatalf("clusters use: %s", stderr)
	}
	bot := newAgentUser(t)
	t.Run("a killed client frees the cluster", bot.testKilledClientFreesCluster)
	t.Run("commands run side by side", bot.testSideBySide)
	t.Run("attach without -i is refused at once", bot.testAttachRefused)
	t.Run("a caller waiting for a slot times out on its own timeout", bot.testBusyTimeout)
	t.Run("eight killed clients, four of them waiting, free the cluster", bot.testKilledWaitingClients)
	t.Run("output over the one-shot limit fails at once and streams through -i", bot.testLargeOutput)
}

// holdSlots fills every slot with an exec of sleep seconds and waits until
// the connector runs them all.
func (u *agentUser) holdSlots(t *testing.T, seconds string) []*exec.Cmd {
	t.Helper()
	var clients []*exec.Cmd
	for i := 0; i < connectorSlots; i++ {
		clients = append(clients, u.start(t, "exec", agentSleeperPod, "-n", devNamespace, "--", "sleep", seconds))
	}
	waitConnectorKubectls(t, "sleep "+seconds, connectorSlots, 20*time.Second)
	return clients
}

func killAll(clients []*exec.Cmd) {
	for _, c := range clients {
		_ = c.Process.Kill()
		_ = c.Wait()
	}
}

// testBusyTimeout: with every slot held, a fifth command gives up within its
// own KBRIDGE_TIMEOUT and says the cluster is busy.
func (u *agentUser) testBusyTimeout(t *testing.T) {
	clients := u.holdSlots(t, "304")
	defer func() { killAll(clients); waitConnectorKubectls(t, "sleep 304", 0, 10*time.Second) }()
	start := time.Now()
	_, stderr, code := u.kb(t, map[string]string{"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": u.token,
		"KBRIDGE_CLUSTER": *clusterName, "KBRIDGE_ERROR_FORMAT": "json", "KBRIDGE_TIMEOUT": "5s"},
		"get", "pods", "-n", devNamespace)
	assertFailure(t, stderr, code, 15, "timeout")
	if !strings.Contains(stderr, "the cluster is busy") {
		t.Errorf("the timeout does not say the cluster is busy: %s", stderr)
	}
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("a 5s timeout took %s while waiting for a slot", took)
	}
}

// testKilledWaitingClients kills 8 clients at once, 4 running and 4 waiting
// for a slot: none of the waiting ones may start after its client is gone.
func (u *agentUser) testKilledWaitingClients(t *testing.T) {
	clients := u.holdSlots(t, "300")
	for i := 0; i < connectorSlots; i++ {
		clients = append(clients, u.start(t, "exec", agentSleeperPod, "-n", devNamespace, "--", "sleep", "300"))
	}
	time.Sleep(3 * time.Second) // the last four wait for a slot
	killAll(clients)
	start := time.Now()
	if _, stderr, code := runCLI(t, "get", "pods", "-n", devNamespace); code != 0 {
		t.Fatalf("another user's get pods after the kill: exit %d: %s", code, stderr)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("another user's get pods answered %s after the kill", took)
	}
	waitConnectorKubectls(t, "sleep 300", 0, 10*time.Second-time.Since(start))
	time.Sleep(3 * time.Second) // a dropped command that still started would show up now
	if n := connectorKubectls(t, "sleep 300"); n != 0 {
		t.Errorf("%d killed commands started after their clients were gone", n)
	}
}

// testLargeOutput: one-shot output travels in one message, so more than the
// connector's limit is refused at once; the interactive path streams it whole.
func (u *agentUser) testLargeOutput(t *testing.T) {
	out, err := exec.Command("kubectl", "-n", devNamespace, "exec", agentSleeperPod, "--",
		"sh", "-c", "head -c 5000000 /dev/urandom > /tmp/big && sha256sum /tmp/big").CombinedOutput()
	if err != nil {
		t.Fatalf("writing the file in the pod: %v: %s", err, out)
	}
	want := strings.Fields(string(out))[0]
	start := time.Now()
	_, stderr, code := u.as(t, u.token, "exec", agentSleeperPod, "-n", devNamespace, "--", "cat", "/tmp/big")
	assertFailure(t, stderr, code, 13, "refused")
	if !strings.Contains(stderr, "larger than 3 MiB") || !strings.Contains(stderr, "kb exec -i") {
		t.Errorf("the refusal does not name the limit and kb exec -i: %s", stderr)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the refusal took %s", took)
	}
	stdout, stderr, code := u.as(t, u.token, "exec", "-i", agentSleeperPod, "-n", devNamespace, "--", "cat", "/tmp/big")
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(stdout))); code != 0 || got != want {
		t.Errorf("kb exec -i cat: exit %d, %d bytes, sha256 %s, want %s: %s", code, len(stdout), got, want, stderr)
	}
}

// testKilledClientFreesCluster fills every slot with a 300 s exec, kills the
// clients, and checks another user's command runs at once and no kubectl of
// the killed commands is left in the connector.
func (u *agentUser) testKilledClientFreesCluster(t *testing.T) {
	var clients []*exec.Cmd
	for i := 0; i < connectorSlots; i++ {
		clients = append(clients, u.start(t, "exec", agentSleeperPod, "-n", devNamespace, "--", "sleep", "301"))
	}
	waitConnectorKubectls(t, "sleep 301", connectorSlots, 20*time.Second)
	time.Sleep(3 * time.Second)
	for _, c := range clients {
		_ = c.Process.Kill()
		_ = c.Wait()
	}
	start := time.Now()
	if _, stderr, code := runCLI(t, "get", "pods", "-n", devNamespace); code != 0 {
		t.Fatalf("another user's get pods after the kill: exit %d: %s", code, stderr)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("another user's get pods took %s after the clients were killed; their commands still held the connector", took)
	}
	waitConnectorKubectls(t, "sleep 301", 0, 5*time.Second)
	if !poll(10*time.Second, func() bool { return u.lastAuditStatus(t, devNamespace) == "canceled" }) {
		t.Errorf("audit for the killed command: want canceled, got %q", u.lastAuditStatus(t, devNamespace))
	}
}

// testSideBySide runs a 20 s exec and checks another user's get does not wait for it.
func (u *agentUser) testSideBySide(t *testing.T) {
	long := u.start(t, "exec", agentSleeperPod, "-n", devNamespace, "--", "sleep", "20")
	done := make(chan error, 1)
	go func() { done <- long.Wait() }()
	waitConnectorKubectls(t, "sleep 20", 1, 20*time.Second)
	start := time.Now()
	if _, stderr, code := runCLI(t, "get", "pods", "-n", devNamespace); code != 0 {
		t.Fatalf("get pods beside the exec: exit %d: %s", code, stderr)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("get pods took %s beside a running exec; it waited for it", took)
	}
	select {
	case err := <-done:
		t.Fatalf("the 20 s exec ended before the get returned: %v", err)
	default:
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the 20 s exec: %v", err)
		}
	case <-time.After(60 * time.Second):
		_ = long.Process.Kill()
		t.Fatal("the 20 s exec still running after 60 s")
	}
}

// testAttachRefused: kb attach without -i would hold a one-shot slot for as
// long as the container runs, so it is refused before it reaches the cluster.
func (u *agentUser) testAttachRefused(t *testing.T) {
	start := time.Now()
	_, stderr, code := u.kb(t, map[string]string{"KBRIDGE_URL": *controlPlaneURL, "KBRIDGE_TOKEN": u.token,
		"KBRIDGE_CLUSTER": *clusterName, "KBRIDGE_ERROR_FORMAT": "json", "KBRIDGE_TIMEOUT": "30s"},
		"attach", agentSleeperPod, "-n", devNamespace)
	assertFailure(t, stderr, code, 13, "refused")
	if !strings.Contains(stderr, "kb attach -i") {
		t.Errorf("the refusal does not say to use kb attach -i: %s", stderr)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the refusal took %s", took)
	}
}

// start starts kb as u in the background; the test kills it at cleanup if it
// is still running.
func (u *agentUser) start(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(getCLIPath(), args...)
	cmd.Env = []string{"HOME=" + u.home, "PATH=" + os.Getenv("PATH"), "KBRIDGE_URL=" + *controlPlaneURL,
		"KBRIDGE_TOKEN=" + u.token, "KBRIDGE_CLUSTER=" + *clusterName}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start kb %v: %v", args, err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	return cmd
}

// connectorKubectls counts the kubectl processes on the Kind node whose
// command line contains pattern: the connector's, since kb runs on the host.
func connectorKubectls(t *testing.T, pattern string) int {
	t.Helper()
	out, _ := exec.Command("docker", "exec", *clusterName+"-control-plane", "pgrep", "-fc", "kubectl .*"+pattern).Output()
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("pgrep on the Kind node: %q: %v", out, err)
	}
	return n
}

func waitConnectorKubectls(t *testing.T, pattern string, want int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for got := connectorKubectls(t, pattern); got != want; got = connectorKubectls(t, pattern) {
		if time.Now().After(deadline) {
			t.Fatalf("kubectl processes running %q in the connector: %d after %s, want %d", pattern, got, within, want)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// narrowPolicy adds a role that may only change config maps in e2e-dev.
const narrowPolicy = `  - name: configmap-editor
    rules:
      - clusters: ["*"]
        namespaces: ["e2e-dev"]
        resources: ["configmaps"]
        verbs: ["*"]
`

// TestNarrowRole runs kb as a token user whose only role covers config maps
// in one namespace.
func TestNarrowRole(t *testing.T) {
	u := createTokenUser(t, "narrow")
	original, err := os.ReadFile(*rbacPolicyPath)
	if err != nil {
		t.Fatalf("read policy %s: %v (set -rbac-policy)", *rbacPolicyPath, err)
	}
	t.Cleanup(func() { restorePolicy(t, original) })
	policy := strings.Replace(string(original), "roles:\n", "roles:\n"+narrowPolicy, 1) +
		fmt.Sprintf("  - subject: %s\n    roles: [\"configmap-editor\"]\n", u.email)
	writePolicy(t, policy)
	if !poll(30*time.Second, func() bool {
		_, _, code := u.as(t, u.token, "get", "pods", "-n", "default") // the default viewer could
		return code == 12
	}) {
		t.Fatal("the narrow role did not replace the default viewer 30 s after the policy reload")
	}
	t.Run("version works", u.testVersion)
	t.Run("a manifest with a kind the role does not cover is refused whole", u.testManifestRefusedWhole)
}

func (u *agentUser) testVersion(t *testing.T) {
	stdout, stderr, code := u.as(t, u.token, "version")
	if code != 0 || !strings.Contains(stdout, "Server Version") {
		t.Errorf("kb version: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func (u *agentUser) testManifestRefusedWhole(t *testing.T) {
	path := writeManifest(t, t.TempDir(), "mixed.yaml", `apiVersion: v1
kind: ConfigMap
metadata: {name: kb-narrow-cm, namespace: `+devNamespace+`}
data: {a: "1"}
---
apiVersion: v1
kind: Secret
metadata: {name: kb-narrow-secret, namespace: `+devNamespace+`}
stringData: {a: "1"}
`)
	t.Cleanup(func() {
		_ = exec.Command("kubectl", "-n", devNamespace, "delete", "configmap/kb-narrow-cm", "secret/kb-narrow-secret", "--ignore-not-found").Run()
	})
	_, stderr, code := u.as(t, u.token, "apply", "-f", path)
	assertFailure(t, stderr, code, 12, "denied")
	if !strings.Contains(stderr, "secrets") || !strings.Contains(stderr, "nothing was applied") {
		t.Errorf("the refusal does not name the secret and say nothing was applied: %s", stderr)
	}
	for _, obj := range []string{"configmap/kb-narrow-cm", "secret/kb-narrow-secret"} {
		if out, err := exec.Command("kubectl", "-n", devNamespace, "get", obj).CombinedOutput(); err == nil {
			t.Errorf("%s exists after the refused apply: %s", obj, out)
		}
	}
}

// TestDeletedUserSessionRefused signs a password user in with kb's config,
// deletes the account, and checks the next command is refused.
func TestDeletedUserSessionRefused(t *testing.T) {
	email := fmt.Sprintf("gone-%d@e2e.test", time.Now().UnixNano())
	body, code := httpPostAuth(t, *controlPlaneURL+"/api/v1/admin/users", authToken,
		map[string]any{"email": email, "name": "Gone", "password": edgePassword})
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); code != http.StatusCreated || err != nil || created.ID == "" {
		t.Fatalf("create user: %d %v %s", code, err, body)
	}
	access, refresh := loginTokens(t, email, edgePassword)
	u := &agentUser{email: email, home: t.TempDir()}
	writeCLIConfig(t, u.home, access, refresh)
	jsonErrors := map[string]string{"KBRIDGE_ERROR_FORMAT": "json"}
	// version needs no binding in the cluster, which a new user does not have yet.
	if _, stderr, code := u.kb(t, jsonErrors, "version"); code != 0 {
		t.Fatalf("version while the account exists: exit %d: %s", code, stderr)
	}
	if out, code := doJSON(t, http.MethodDelete, *controlPlaneURL+"/api/v1/admin/users/"+created.ID, authToken, nil); code != http.StatusOK && code != http.StatusNoContent {
		t.Fatalf("delete user: %d %s", code, out)
	}
	_, stderr, code := u.kb(t, jsonErrors, "version")
	assertFailure(t, stderr, code, 11, "unauthenticated")
}

// writeCLIConfig writes a kb config under home signed in with the given tokens.
func writeCLIConfig(t *testing.T, home, access, refresh string) {
	t.Helper()
	var cfg bytes.Buffer
	fmt.Fprintf(&cfg, "control_plane_url: %q\ncurrent_cluster: %q\ntoken: %q\nrefresh_token: %q\n", *controlPlaneURL, *clusterName, access, refresh)
	if err := os.MkdirAll(filepath.Join(home, ".kbridge"), 0o700); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".kbridge", "config.yaml"), cfg.Bytes(), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}
