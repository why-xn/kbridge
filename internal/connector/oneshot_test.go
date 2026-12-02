package connector

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// pidKubectl is a stand-in kubectl that writes its pid to dir/<arg> and sleeps
// for the arg's seconds: "kubectl version 30 " runs as one process to kill.
func pidKubectl(t *testing.T, dir string) *KubectlExecutor {
	t.Helper()
	w, _, _ := windowFixture(t)
	script := filepath.Join(t.TempDir(), "kubectl")
	body := "#!/bin/sh\nshift 3\nshift\necho $$ > " + dir + "/$1\nexec sleep $1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return &KubectlExecutor{kubectlPath: script, window: w}
}

func sleepCommand(id, seconds string, timeout int32) *connectorpb.CommandRequest {
	return &connectorpb.CommandRequest{RequestId: id, Command: []string{"version", seconds}, TimeoutSeconds: timeout,
		Identity: &connectorpb.Identity{User: "dev@example.com"}}
}

// waitPid returns the pid the stand-in kubectl wrote for seconds.
func waitPid(t *testing.T, dir, seconds string) int {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(filepath.Join(dir, seconds)); err == nil && strings.TrimSpace(string(b)) != "" {
			pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			return pid
		}
	}
	t.Fatalf("kubectl for %s never started", seconds)
	return 0
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// A command the control plane cancels (its client went away) or that times out
// leaves no kubectl process behind, and returns at once.
func TestOneShot_CancelAndTimeoutKillKubectl(t *testing.T) {
	cases := []struct {
		name    string
		timeout int32
		cancel  bool
	}{
		{"cancelled by the control plane", 300, true},
		{"timed out", 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			a := New(&Config{})
			a.executor = pidKubectl(t, dir)
			done := make(chan *CommandResult)
			go func() { done <- a.runCommand(context.Background(), sleepCommand("req-1", "30", c.timeout)) }()
			pid := waitPid(t, dir, "30")
			if c.cancel {
				a.commands.cancel("req-1")
			}
			select {
			case res := <-done:
				if res.ExitCode == 0 {
					t.Errorf("exit = 0, want the killed command to fail")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the command was not stopped")
			}
			if alive(pid) {
				t.Errorf("kubectl %d still runs", pid)
			}
		})
	}
}

// One user's hung command does not delay another's: the connector runs
// one-shot commands side by side, up to maxConcurrentCommands.
func TestPoll_HungCommandDoesNotDelayAnother(t *testing.T) {
	dir := t.TempDir()
	svc := &mockConnectorService{commands: []*connectorpb.CommandRequest{
		sleepCommand("hung", "30", 300), sleepCommand("quick", "0", 300),
	}, submitted: make(chan string, 2)}
	addr, cleanup := startMockServer(t, svc)
	defer cleanup()
	a := New(&Config{ControlPlane: ControlPlaneConfig{URL: addr, Token: "token"}, Cluster: ClusterConfig{Name: "test"}})
	a.executor = pidKubectl(t, dir)
	ctx := context.Background()
	if err := a.connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer a.disconnect()
	if err := a.register(ctx); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := a.pollAndExecuteCommands(ctx); err != nil {
		t.Fatal(err)
	}
	if got := waitSubmit(t, svc.submitted); got != "quick" {
		t.Fatalf("first result %q, want quick while hung runs", got)
	}
	a.commands.cancel("hung")
	if got := waitSubmit(t, svc.submitted); got != "hung" {
		t.Fatalf("second result %q, want hung", got)
	}
	a.cmdWG.Wait()
}

// A command still waiting for a slot never starts once the control plane
// cancels it or its timeout passes, and its slot wait ends at once.
func TestPoll_WaitingCommandNeverStarts(t *testing.T) {
	cases := []struct {
		name         string
		cancel       bool
		timeout      int32
		wantTimedOut bool
	}{
		{"cancelled while waiting", true, 300, false},
		{"timed out while waiting", false, 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			busy := []string{"30", "31", "32", "33"}
			var cmds []*connectorpb.CommandRequest
			for _, s := range busy {
				cmds = append(cmds, sleepCommand("busy-"+s, s, 300))
			}
			svc := &mockConnectorService{commands: cmds, results: make(chan *connectorpb.SubmitCommandResultRequest, 8)}
			a := pollOnce(t, svc, pidKubectl(t, dir))
			for _, s := range busy {
				waitPid(t, dir, s)
			}
			svc.commands = []*connectorpb.CommandRequest{sleepCommand("waiting", "34", c.timeout)}
			if err := a.pollAndExecuteCommands(context.Background()); err != nil {
				t.Fatal(err)
			}
			if c.cancel {
				a.commands.cancel("waiting")
			}
			res := waitResult(t, svc.results)
			if res.GetRequestId() != "waiting" || res.GetTimedOut() != c.wantTimedOut {
				t.Fatalf("first result %s timed out %v, want waiting timed out %v", res.GetRequestId(), res.GetTimedOut(), c.wantTimedOut)
			}
			for _, s := range busy {
				a.commands.cancel("busy-" + s)
				waitResult(t, svc.results)
			}
			a.cmdWG.Wait()
			if _, err := os.Stat(filepath.Join(dir, "34")); err == nil {
				t.Error("the waiting command started after it was dropped")
			}
		})
	}
}

// pollOnce connects a connector running ex to svc and hands it one poll.
func pollOnce(t *testing.T, svc *mockConnectorService, ex *KubectlExecutor) *Connector {
	t.Helper()
	addr, cleanup := startMockServer(t, svc)
	t.Cleanup(cleanup)
	a := New(&Config{ControlPlane: ControlPlaneConfig{URL: addr, Token: "token"}, Cluster: ClusterConfig{Name: "test"}})
	a.executor = ex
	ctx := context.Background()
	if err := a.connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(a.disconnect)
	if err := a.register(ctx); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := a.pollAndExecuteCommands(ctx); err != nil {
		t.Fatal(err)
	}
	return a
}

func waitResult(t *testing.T, ch <-chan *connectorpb.SubmitCommandResultRequest) *connectorpb.SubmitCommandResultRequest {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no result submitted")
	}
	return nil
}

func waitSubmit(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case id := <-ch:
		return id
	case <-time.After(5 * time.Second):
		t.Fatal("no result submitted")
	}
	return ""
}

// SubmitCommandResult records each result's request id.
func (m *mockConnectorService) SubmitCommandResult(ctx context.Context, req *connectorpb.SubmitCommandResultRequest) (*connectorpb.SubmitCommandResultResponse, error) {
	if m.results != nil {
		m.results <- req
		return &connectorpb.SubmitCommandResultResponse{Success: true}, nil
	}
	if m.submitted == nil {
		return nil, status.Error(codes.Unimplemented, "not recorded")
	}
	m.submitted <- req.GetRequestId()
	return &connectorpb.SubmitCommandResultResponse{Success: true}, nil
}
