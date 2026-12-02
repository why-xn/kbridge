//go:build e2e
// +build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// ensureShellPod creates a long-lived pod with a shell and waits until Ready.
func ensureShellPod(t *testing.T, name string) {
	t.Helper()
	ensurePod(t, name, "sleep 3600")
}

// ensurePod creates a busybox pod running script and waits until Ready.
func ensurePod(t *testing.T, name, script string) {
	t.Helper()
	_, _, _ = runCLI(t, "delete", "pod", name, "--ignore-not-found")
	if _, stderr, code := runCLI(t, "run", name, "--image=busybox:1.36", "--restart=Never",
		"--command", "--", "sh", "-c", script); code != 0 {
		t.Fatalf("create pod: %s", stderr)
	}
	if _, stderr, code := runCLI(t, "wait", "--for=condition=Ready", "pod/"+name, "--timeout=60s"); code != 0 {
		t.Fatalf("pod not ready: %s", stderr)
	}
	t.Cleanup(func() { runCLI(t, "delete", "pod", name, "--ignore-not-found") })
}

func TestExecStdin(t *testing.T) {
	if _, _, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatal("select cluster")
	}
	ensureShellPod(t, "exec-stdin-pod")

	// Pipe a script into `kb exec -i ... -- sh`; no TTY needed.
	cmd := exec.Command(getCLIPath(), "exec", "-i", "exec-stdin-pod", "--", "sh")
	cmd.Stdin = strings.NewReader("echo HELLO-FROM-POD\nexit\n")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("exec -i failed: %v, out: %s", err, out.String())
	}
	if !strings.Contains(out.String(), "HELLO-FROM-POD") {
		t.Fatalf("expected echoed output, got: %s", out.String())
	}
}

func TestExecInteractiveTTY(t *testing.T) {
	if _, _, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatal("select cluster")
	}
	ensureShellPod(t, "exec-tty-pod")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, getCLIPath(), "exec", "-it", "exec-tty-pod", "--", "sh")
	ptmx, err := pty.Start(cmd) // the test IS the terminal
	if err != nil {
		t.Fatalf("start pty: %v", err)
	}
	defer func() { _ = ptmx.Close() }()
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 40, Cols: 120})

	go func() {
		time.Sleep(500 * time.Millisecond)
		_, _ = ptmx.Write([]byte("echo TTY-MARKER\n"))
		time.Sleep(500 * time.Millisecond)
		_, _ = ptmx.Write([]byte("exit\n"))
	}()

	var got bytes.Buffer
	buf := make([]byte, 4096)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		n, rerr := ptmx.Read(buf)
		if n > 0 {
			got.Write(buf[:n])
			if strings.Contains(got.String(), "TTY-MARKER") {
				break
			}
		}
		if rerr != nil {
			break
		}
	}
	if !strings.Contains(got.String(), "TTY-MARKER") {
		t.Fatalf("did not see TTY output, got: %q", got.String())
	}
	_ = cmd.Wait()
}

func TestExecDeniedAndMissingPod(t *testing.T) {
	if _, _, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatal("select cluster")
	}
	// Missing pod -> non-zero exit with an error message.
	cmd := exec.Command(getCLIPath(), "exec", "-i", "no-such-pod-xyz", "--", "sh")
	cmd.Stdin = strings.NewReader("exit\n")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err == nil {
		t.Fatalf("expected failure for missing pod, out: %s", out.String())
	}
}

// attachEchoPod reads lines on its stdin and answers each one on stdout.
const attachEchoPod = `apiVersion: v1
kind: Pod
metadata: {name: attach-echo, namespace: default}
spec:
  containers:
  - name: echo
    image: busybox:1.36
    stdin: true
    command: ["sh", "-c", "while read l; do echo \"got $l\"; done"]
`

// TestAttach joins a running container's own process: kb sends it stdin and
// shows its output, with -i, -it and -c; a missing pod gives kubectl's reason.
func TestAttach(t *testing.T) {
	if _, _, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatal("select cluster")
	}
	apply := exec.Command("kubectl", "apply", "-f", "-")
	apply.Stdin = strings.NewReader(attachEchoPod)
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("create pod: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("kubectl", "delete", "pod", "attach-echo", "--wait=false").Run() })
	if out, err := exec.Command("kubectl", "wait", "--for=condition=Ready", "pod/attach-echo", "--timeout=60s").CombinedOutput(); err != nil {
		t.Fatalf("pod not ready: %v: %s", err, out)
	}
	for _, args := range [][]string{{"attach", "-i", "attach-echo", "-c", "echo"}, {"attach", "-it", "attach-echo"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) { attachRoundTrip(t, args) })
	}
	t.Run("the audit row keeps the flags", func(t *testing.T) {
		if out, _, _ := runCLI(t, "admin", "audit", "--limit", "5"); !strings.Contains(out, "attach -i attach-echo -c echo") {
			t.Errorf("no audit row for attach -i attach-echo -c echo:\n%s", out)
		}
	})
	t.Run("a missing pod", func(t *testing.T) {
		cmd := exec.Command(getCLIPath(), "attach", "-i", "no-such-pod-xyz")
		cmd.Stdin = strings.NewReader("")
		out, err := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); err == nil || code != 1 || !strings.Contains(string(out), `pods "no-such-pod-xyz" not found`) {
			t.Errorf("exit %d: %s; want kubectl's NotFound, exit 1", code, out)
		}
	})
}

// attachRoundTrip writes a line to kb attach and waits for the container's answer.
func attachRoundTrip(t *testing.T, args []string) {
	cmd := exec.Command(getCLIPath(), args...)
	stdin, _ := cmd.StdinPipe()
	var out syncBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf("hello-%d", time.Now().UnixNano())
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(out.String(), "got "+marker) {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("no answer from the container within 20 s: %q", out.String())
		}
		_, _ = io.WriteString(stdin, marker+"\n") // the first lines may arrive before kubectl is attached
		time.Sleep(500 * time.Millisecond)
	}
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("kb %v after stdin closed: %v: %s", args, err, out.String())
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Errorf("kb %v still attached 15 s after its stdin closed", args)
	}
}

// syncBuffer is a bytes.Buffer safe to read while a process writes to it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
