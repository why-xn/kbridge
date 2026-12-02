package controlplane

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewCommandQueue(t *testing.T) {
	q := NewCommandQueue()
	if q == nil {
		t.Fatal("expected non-nil queue")
	}
	if q.commands == nil {
		t.Fatal("expected commands map to be initialized")
	}
}

func TestCommandQueue_Enqueue(t *testing.T) {
	q := NewCommandQueue()

	requestID, err := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "default", 30, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.HasPrefix(requestID, "req-") {
		t.Errorf("expected request ID to start with 'req-', got %q", requestID)
	}

	cmd, exists := q.Get(requestID)
	if !exists {
		t.Fatal("expected command to exist in queue")
	}

	if cmd.ConnectorID != "connector-1" {
		t.Errorf("expected connector ID 'connector-1', got %q", cmd.ConnectorID)
	}

	if cmd.ClusterName != "cluster-1" {
		t.Errorf("expected cluster name 'cluster-1', got %q", cmd.ClusterName)
	}

	if len(cmd.Command) != 2 || cmd.Command[0] != "get" || cmd.Command[1] != "pods" {
		t.Errorf("expected command [get, pods], got %v", cmd.Command)
	}

	if cmd.Status != CommandStatusPending {
		t.Errorf("expected status %q, got %q", CommandStatusPending, cmd.Status)
	}
}

func TestCommandQueue_GetPendingForConnector(t *testing.T) {
	q := NewCommandQueue()

	// Enqueue commands for different connectors
	q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)
	q.Enqueue("connector-1", "cluster-1", "", []string{"get", "services"}, "", 30, nil)
	q.Enqueue("connector-2", "cluster-2", "", []string{"get", "nodes"}, "", 30, nil)

	// Get pending for connector-1
	pending := q.GetPendingForConnector("connector-1")
	if len(pending) != 2 {
		t.Errorf("expected 2 pending commands for connector-1, got %d", len(pending))
	}

	// Get pending for connector-2
	pending = q.GetPendingForConnector("connector-2")
	if len(pending) != 1 {
		t.Errorf("expected 1 pending command for connector-2, got %d", len(pending))
	}

	// Get pending for unknown connector
	pending = q.GetPendingForConnector("unknown")
	if len(pending) != 0 {
		t.Errorf("expected 0 pending commands for unknown connector, got %d", len(pending))
	}
}

func TestCommandQueue_MarkRunning(t *testing.T) {
	q := NewCommandQueue()

	requestID, _ := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)

	// Mark as running
	ok := q.MarkRunning(requestID)
	if !ok {
		t.Error("expected MarkRunning to return true")
	}

	cmd, _ := q.Get(requestID)
	if cmd.Status != CommandStatusRunning {
		t.Errorf("expected status %q, got %q", CommandStatusRunning, cmd.Status)
	}

	// Should no longer appear in pending
	pending := q.GetPendingForConnector("connector-1")
	if len(pending) != 0 {
		t.Errorf("expected 0 pending commands after marking running, got %d", len(pending))
	}

	// Mark unknown command
	ok = q.MarkRunning("unknown-id")
	if ok {
		t.Error("expected MarkRunning to return false for unknown command")
	}
}

func TestCommandQueue_Complete(t *testing.T) {
	q := NewCommandQueue()

	requestID, _ := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)
	q.MarkRunning(requestID)

	result := &CommandResult{
		RequestID: requestID,
		Stdout:    []byte("pod-1\npod-2"),
		ExitCode:  0,
	}

	ok := q.Complete(requestID, result)
	if !ok {
		t.Error("expected Complete to return true")
	}

	cmd, _ := q.Get(requestID)
	if cmd.Status != CommandStatusCompleted {
		t.Errorf("expected status %q, got %q", CommandStatusCompleted, cmd.Status)
	}

	// Complete unknown command
	ok = q.Complete("unknown-id", result)
	if ok {
		t.Error("expected Complete to return false for unknown command")
	}
}

func TestCommandQueue_Fail(t *testing.T) {
	q := NewCommandQueue()

	requestID, _ := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)
	q.MarkRunning(requestID)

	ok := q.Fail(requestID, "command timed out")
	if !ok {
		t.Error("expected Fail to return true")
	}

	cmd, _ := q.Get(requestID)
	if cmd.Status != CommandStatusFailed {
		t.Errorf("expected status %q, got %q", CommandStatusFailed, cmd.Status)
	}

	// Fail unknown command
	ok = q.Fail("unknown-id", "error")
	if ok {
		t.Error("expected Fail to return false for unknown command")
	}
}

func TestCommandQueue_WaitForResult_Success(t *testing.T) {
	q := NewCommandQueue()

	requestID, _ := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)

	// Complete in a goroutine
	go func() {
		time.Sleep(10 * time.Millisecond)
		q.Complete(requestID, &CommandResult{
			RequestID: requestID,
			Stdout:    []byte("output"),
			ExitCode:  0,
		})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	result, err := q.WaitForResult(ctx, requestID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if string(result.Stdout) != "output" {
		t.Errorf("expected stdout 'output', got %q", string(result.Stdout))
	}

	if result.ExitCode != 0 {
		t.Errorf("expected exit code 0, got %d", result.ExitCode)
	}
}

func TestCommandQueue_WaitForResult_Timeout(t *testing.T) {
	q := NewCommandQueue()

	requestID, _ := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := q.WaitForResult(ctx, requestID)
	if err == nil {
		t.Fatal("expected error for timeout")
	}

	if err != context.DeadlineExceeded {
		t.Errorf("expected DeadlineExceeded, got %v", err)
	}

	// Verify status is marked as timeout
	cmd, _ := q.Get(requestID)
	if cmd.Status != CommandStatusTimeout {
		t.Errorf("expected status %q, got %q", CommandStatusTimeout, cmd.Status)
	}
}

func TestCommandQueue_WaitForResult_NotFound(t *testing.T) {
	q := NewCommandQueue()

	ctx := context.Background()
	_, err := q.WaitForResult(ctx, "unknown-id")
	if err == nil {
		t.Fatal("expected error for unknown command")
	}

	if !strings.Contains(err.Error(), "command not found") {
		t.Errorf("expected 'command not found' error, got %v", err)
	}
}

func TestCommandQueue_Remove(t *testing.T) {
	q := NewCommandQueue()

	requestID, _ := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)

	q.Remove(requestID)

	_, exists := q.Get(requestID)
	if exists {
		t.Error("expected command to be removed")
	}
}

func TestCommandQueue_CleanupOld(t *testing.T) {
	q := NewCommandQueue()

	// Enqueue a command
	requestID, _ := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)

	// Manually set created time to be old
	q.mu.Lock()
	q.commands[requestID].CreatedAt = time.Now().Add(-2 * time.Hour)
	q.mu.Unlock()

	// Cleanup with 1 hour max age
	removed := q.CleanupOld(1 * time.Hour)
	if removed != 1 {
		t.Errorf("expected 1 removed, got %d", removed)
	}

	_, exists := q.Get(requestID)
	if exists {
		t.Error("expected old command to be removed")
	}
}

func TestCommandQueue_Concurrent(t *testing.T) {
	q := NewCommandQueue()
	var wg sync.WaitGroup

	// Concurrent enqueue
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := q.Enqueue("connector-1", "cluster-1", "", []string{"get", "pods"}, "", 30, nil)
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}

	wg.Wait()

	pending := q.GetPendingForConnector("connector-1")
	if len(pending) != 100 {
		t.Errorf("expected 100 pending commands, got %d", len(pending))
	}
}

func TestGenerateRequestID(t *testing.T) {
	ids := make(map[string]bool)
	for i := 0; i < 100; i++ {
		id, err := generateRequestID()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if !strings.HasPrefix(id, "req-") {
			t.Errorf("expected ID to start with 'req-', got %q", id)
		}

		if ids[id] {
			t.Errorf("duplicate ID generated: %s", id)
		}
		ids[id] = true
	}
}

func TestCommandQueue_FailForConnector(t *testing.T) {
	q := NewCommandQueue()
	mine, _ := q.Enqueue("connector-1", "c", "", []string{"get", "pods"}, "default", 30, nil)
	running, _ := q.Enqueue("connector-1", "c", "", []string{"get", "pods"}, "default", 30, nil)
	other, _ := q.Enqueue("connector-2", "c", "", []string{"get", "pods"}, "default", 30, nil)
	q.MarkRunning(running)

	if n := q.FailForConnector("connector-1", "connector is disconnected"); n != 2 {
		t.Fatalf("failed %d commands, want 2", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, id := range []string{mine, running} {
		res, err := q.WaitForResult(ctx, id)
		if err != nil || res.ErrorMessage != "connector is disconnected" {
			t.Errorf("%s: res=%v err=%v", id, res, err)
		}
	}
	if cmd, _ := q.Get(other); cmd.Status != CommandStatusPending {
		t.Errorf("other connector's command status = %q, want pending", cmd.Status)
	}
}

// A connector is handed no more commands than it has slots, oldest first; the
// rest wait in the queue, where nothing has started them.
func TestCommandQueue_TakePending(t *testing.T) {
	q := NewCommandQueue()
	var ids []string
	for i := 0; i < maxRunningPerConnector+2; i++ {
		id, _ := q.Enqueue("connector-1", "c", "", []string{"get", "pods"}, "", 30, nil)
		ids = append(ids, id)
		time.Sleep(time.Millisecond) // distinct CreatedAt
	}
	q.Enqueue("connector-2", "c2", "", []string{"get", "pods"}, "", 30, nil)

	first := q.TakePending("connector-1")
	if len(first) != maxRunningPerConnector {
		t.Fatalf("handed %d, want %d", len(first), maxRunningPerConnector)
	}
	for i, cmd := range first {
		if cmd.RequestID != ids[i] || cmd.Status != CommandStatusRunning {
			t.Errorf("handed[%d] = %s (%s), want %s running", i, cmd.RequestID, cmd.Status, ids[i])
		}
	}
	if got := q.TakePending("connector-1"); len(got) != 0 {
		t.Fatalf("handed %d more while every slot is taken", len(got))
	}
	q.Remove(ids[0])
	if got := q.TakePending("connector-1"); len(got) != 1 || got[0].RequestID != ids[maxRunningPerConnector] {
		t.Fatalf("after one finished: handed %v, want the oldest waiting", got)
	}
	if got := q.TakePending("connector-2"); len(got) != 1 {
		t.Errorf("another connector's commands: handed %d, want 1", len(got))
	}
}

// A command nobody waits for any more, or that waited its whole timeout for a
// slot, is never handed to a connector.
func TestCommandQueue_UnstartedCommandNeverRuns(t *testing.T) {
	cases := []struct {
		name    string
		cancel  bool
		wantErr error
	}{
		{"caller went away", true, context.Canceled},
		{"timeout passed before a slot was free", false, ErrClusterBusy},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := NewCommandQueue()
			id, _ := q.Enqueue("connector-1", "c", "", []string{"get", "pods"}, "", 1, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if c.cancel {
				go func() { time.Sleep(50 * time.Millisecond); cancel() }()
			}
			start := time.Now()
			_, err := q.WaitForResult(ctx, id)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			if took := time.Since(start); took > 1500*time.Millisecond {
				t.Errorf("returned after %s, want within the 1 s timeout", took)
			}
			if got := q.TakePending("connector-1"); len(got) != 0 {
				t.Errorf("handed %d commands after their caller stopped waiting", len(got))
			}
		})
	}
}

// A command a connector is running is not cut off at its timeout by the queue:
// the connector reports its own timeout, with the exit code.
func TestCommandQueue_RunningCommandIsNotBusy(t *testing.T) {
	q := NewCommandQueue()
	id, _ := q.Enqueue("connector-1", "c", "", []string{"get", "pods"}, "", 1, nil)
	q.TakePending("connector-1")
	go func() {
		time.Sleep(1200 * time.Millisecond)
		q.Complete(id, &CommandResult{RequestID: id, TimedOut: true})
	}()
	res, err := q.WaitForResult(context.Background(), id)
	if err != nil || !res.TimedOut {
		t.Fatalf("got %+v, %v; want the connector's timed-out result", res, err)
	}
}

// The connector gets what is left of the timeout after the wait in the queue.
func TestPendingCommand_SecondsLeft(t *testing.T) {
	now := time.Now()
	cases := []struct {
		timeout int32
		waited  time.Duration
		want    int32
	}{
		{30, 0, 30},
		{30, 10500 * time.Millisecond, 20},
		{30, 40 * time.Second, 1},
		{0, time.Second, 0},
	}
	for _, c := range cases {
		cmd := &PendingCommand{TimeoutSeconds: c.timeout, CreatedAt: now.Add(-c.waited)}
		if got := cmd.secondsLeft(now); got != c.want {
			t.Errorf("timeout %d after %s: %d, want %d", c.timeout, c.waited, got, c.want)
		}
	}
}
