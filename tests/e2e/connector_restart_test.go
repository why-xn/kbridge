//go:build e2e
// +build e2e

package e2e

import (
	"bytes"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const connectorRetryCopy = "connector shut down while the command was running; retry it"

// TestConnectorRestart_FailsRunningCommand kills the connector pod under a command that
// is waiting on it. The command must fail once the replacement connector registers,
// not sit until the command timeout.
func TestConnectorRestart_FailsRunningCommand(t *testing.T) {
	if _, stderr, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatalf("clusters use: %s", stderr)
	}
	// wait --for=delete on a missing pod returns at once; use a pod that stays.
	run := exec.Command("kubectl", "run", "restart-probe", "--image=busybox", "--restart=Never", "--", "sleep", "3600")
	if out, err := run.CombinedOutput(); err != nil && !strings.Contains(string(out), "already exists") {
		t.Fatalf("create pod: %v: %s", err, out)
	}
	defer exec.Command("kubectl", "delete", "pod", "restart-probe", "--ignore-not-found", "--force", "--grace-period=0").Run()
	waitPodReady(t, "restart-probe", 60*time.Second)

	cmd := exec.Command(getCLIPath(), "wait", "--for=delete", "pod/restart-probe", "--timeout=240s")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start kb wait: %v", err)
	}
	time.Sleep(3 * time.Second) // let the connector pick the command up
	killConnectorPod(t)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("kb wait still running 90 s after the connector pod was killed")
	}
	// The connector went away, so the command never got its own exit status.
	if code := cmd.ProcessState.ExitCode(); code != 14 {
		t.Errorf("exit code = %d, want 14 (cluster_unavailable); stderr: %s", code, stderr.String())
	}
	// The control plane sees the stream close first and fails the command as
	// disconnected; the retry copy appears only if the replacement registers
	// before that.
	if out := stderr.String(); !strings.Contains(out, connectorRetryCopy) && !strings.Contains(out, "connector is disconnected") {
		t.Errorf("stderr = %q, want %q or a connector-disconnected error", out, connectorRetryCopy)
	}
	waitConnectorBack(t)
}

// TestConnectorRollout_NoOutage runs commands throughout a rolling restart of the
// connector. The replaced pod must not take the cluster back from the new one, so
// at most the one request in flight as the old pod goes away may fail; a
// command already running on the old connector finishes there, and neither pod
// restarts.
func TestConnectorRollout_NoOutage(t *testing.T) {
	if _, stderr, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatalf("clusters use: %s", stderr)
	}
	createRolloutWeb(t)
	rolledOut := make(chan time.Time, 1)
	go func() {
		defer func() { rolledOut <- time.Now() }()
		time.Sleep(3 * time.Second)
		if out, err := exec.Command("kubectl", "-n", connectorNamespace, "rollout", "restart", connectorDeployment).CombinedOutput(); err != nil {
			t.Errorf("rollout restart: %v: %s", err, out)
			return
		}
		if out, err := exec.Command("kubectl", "-n", connectorNamespace, "rollout", "status", connectorDeployment, "--timeout=90s").CombinedOutput(); err != nil {
			t.Errorf("rollout status: %v: %s", err, out)
		}
	}()

	time.Sleep(time.Second)
	execDone := startSleepExec(t) // 2 s before the rollout restart

	failures := runThroughRollout(t, 75*time.Second, rolledOut)
	if failures > 1 {
		t.Errorf("%d failed calls during the rollout, want at most 1", failures)
	}
	if res := <-execDone; res.code != 0 {
		t.Errorf("kb exec running across the rollout: exit %d, stderr %s", res.code, res.stderr)
	}
	if got := cliClusterStatus(t, *clusterName); got != "connected" {
		t.Errorf("kb clusters list shows %q after the rollout, want connected", got)
	}
	waitOneConnectorPod(t, 90*time.Second)
	out, err := exec.Command("kubectl", "-n", connectorNamespace, "get", "pod", "-l", "app.kubernetes.io/name=kbridge-connector",
		"-o", "jsonpath={.items[0].status.containerStatuses[0].restartCount}").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "0" {
		t.Errorf("connector pod restart count = %q (err %v), want 0", out, err)
	}
}

// createRolloutWeb creates deploy/rollout-web in default for a command to run
// in across the rollout, and deletes it when the test ends.
func createRolloutWeb(t *testing.T) {
	t.Helper()
	if _, stderr, code := runCLI(t, "create", "deployment", "rollout-web", "--image=nginx:1.27-alpine", "-n", "default"); code != 0 {
		t.Fatalf("create deployment: %s", stderr)
	}
	t.Cleanup(func() { runCLI(t, "delete", "deployment", "rollout-web", "-n", "default", "--ignore-not-found") })
	if _, stderr, code := runCLI(t, "rollout", "status", "deployment/rollout-web", "-n", "default", "--timeout=120s"); code != 0 {
		t.Fatalf("rollout status rollout-web: %s", stderr)
	}
}

type rolloutExec struct {
	code   int
	stderr string
}

// startSleepExec runs a 20 s command through kb in the background.
func startSleepExec(t *testing.T) <-chan rolloutExec {
	done := make(chan rolloutExec, 1)
	go func() {
		_, stderr, code := runCLI(t, "exec", "deploy/rollout-web", "-n", "default", "--", "sh", "-c", "sleep 20")
		done <- rolloutExec{code, stderr}
	}()
	return done
}

// runThroughRollout runs `kb get pods` every 500 ms for d and returns how many
// calls failed. Two failures in a row, or a failure in a call started after
// the rollout finished (rolledOut fired), fail the test.
func runThroughRollout(t *testing.T, d time.Duration, rolledOut <-chan time.Time) int {
	t.Helper()
	begin := time.Now()
	var done time.Time
	failures, prevFailed := 0, false
	for time.Since(begin) < d {
		select {
		case done = <-rolledOut:
		default:
		}
		started := time.Now()
		_, stderr, code := runCLI(t, "get", "pods", "-n", "default")
		failed := code != 0
		if failed {
			failures++
			t.Logf("call at +%s failed (exit %d): %s", started.Sub(begin).Round(time.Millisecond), code, stderr)
			if prevFailed {
				t.Errorf("two consecutive failed calls")
			}
			if !done.IsZero() && started.After(done) {
				t.Errorf("call failed after rollout status returned")
			}
		}
		prevFailed = failed
		time.Sleep(500 * time.Millisecond)
	}
	if done.IsZero() {
		done = <-rolledOut // the rollout goroutine always sends; it must finish before the test ends
	}
	return failures
}

// TestConnectorFailover_StandingByConnectorTakesOver replaces the in-cluster connector
// with a host connector for the same cluster, so the pod stands by, then kills the
// host connector. The pod must take the cluster back within one stand-by tick,
// without restarting.
func TestConnectorFailover_StandingByConnectorTakesOver(t *testing.T) {
	if _, stderr, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatalf("clusters use: %s", stderr)
	}
	standingBy := strings.Count(connectorLog(t), "standing by") // lines from earlier tests
	tokenID, token := createConnectorToken(t, *clusterName)
	t.Cleanup(func() {
		doJSON(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/admin/connector-tokens/%s", *controlPlaneURL, tokenID), authToken, nil)
	})
	host := startConnectorProcess(t, *clusterName, token)
	t.Cleanup(func() {
		t.Logf("host connector output:\n%s", host.stop())
		waitCLIClusterStatus(t, *clusterName, "connected", 60*time.Second) // the pod is current again
	})

	waitConnectorLog(t, "standing by", standingBy+1, 30*time.Second) // the pod learned it was replaced
	if _, stderr, code := runCLI(t, "get", "pods"); code != 0 {
		t.Fatalf("kb get pods through the host connector: %s", stderr)
	}

	_ = host.cmd.Process.Kill() // SIGKILL: no clean shutdown
	deadline := time.Now().Add(45 * time.Second)
	for cliClusterStatus(t, *clusterName) != "connected" || !getPodsWorks(t) {
		if time.Now().After(deadline) {
			t.Fatalf("cluster not served 45 s after the host connector was killed; pod log:\n%s", connectorLog(t))
		}
		time.Sleep(time.Second)
	}
	logs := connectorLog(t)
	if i, j := strings.LastIndex(logs, "standing by"), strings.LastIndex(logs, "Registered successfully"); i < 0 || j < i {
		t.Errorf("pod log has no re-registration after standing by:\n%s", logs)
	}
	out, err := exec.Command("kubectl", "-n", connectorNamespace, "get", "pod", "-l", "app.kubernetes.io/name=kbridge-connector",
		"-o", "jsonpath={.items[0].status.containerStatuses[0].restartCount}").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "0" {
		t.Errorf("connector pod restart count = %q (err %v), want 0", out, err)
	}
}

func getPodsWorks(t *testing.T) bool {
	_, _, code := runCLI(t, "get", "pods")
	return code == 0
}

// connectorLog returns the in-cluster connector's log.
func connectorLog(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("kubectl", "-n", connectorNamespace, "logs", connectorDeployment).CombinedOutput()
	if err != nil {
		t.Fatalf("connector logs: %v: %s", err, out)
	}
	return string(out)
}

// waitConnectorLog waits until the in-cluster connector's log contains want n times.
func waitConnectorLog(t *testing.T, want string, n int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for strings.Count(connectorLog(t), want) < n {
		if time.Now().After(deadline) {
			t.Fatalf("connector log has no %q after %s", want, within)
		}
		time.Sleep(time.Second)
	}
}

// waitOneConnectorPod waits until exactly one connector pod exists: the replaced pod
// has terminated and no second connector is serving the cluster.
func waitOneConnectorPod(t *testing.T, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		out, err := exec.Command("kubectl", "-n", connectorNamespace, "get", "pods",
			"-l", "app.kubernetes.io/name=kbridge-connector", "-o", "name").CombinedOutput()
		pods := strings.Fields(string(out))
		if err == nil && len(pods) == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("connector pods after %s: %v (err %v), want exactly one", within, pods, err)
		}
		time.Sleep(2 * time.Second)
	}
}

// killConnectorPod SIGKILLs the connector process from the Kind node, so the connector
// cannot report the command itself; kubelet restarts the container.
func killConnectorPod(t *testing.T) {
	t.Helper()
	out, err := exec.Command("docker", "exec", *clusterName+"-control-plane", "pkill", "-9", "-f", "kbridge-connector --config").CombinedOutput()
	if err != nil {
		t.Fatalf("kill connector: %v: %s", err, out)
	}
}

func waitConnectorBack(t *testing.T) {
	t.Helper()
	out, err := exec.Command("kubectl", "-n", connectorNamespace, "rollout", "status",
		"deploy/kbridge-connector", "--timeout=90s").CombinedOutput()
	if err != nil {
		t.Fatalf("connector rollout: %v: %s", err, out)
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, code := runCLI(t, "get", "pods"); code == 0 {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatal("cluster did not come back after the connector restart")
}
