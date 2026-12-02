package connector

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// commandService hands out one long-running command and records the result.
type commandService struct {
	mockConnectorService
	mu      sync.Mutex
	handed  bool
	results []*connectorpb.SubmitCommandResultRequest
	seconds string // how long the handed-out command sleeps; default 30
	// replaceWhenHanded answers heartbeats as "replaced" once the command is out.
	replaceWhenHanded bool
	// revokeWhenHanded answers heartbeats NotFound once the command is out, as
	// after a revocation; set rejectAfter to refuse the re-registration.
	revokeWhenHanded bool
	streamOpen       bool // the connector's OpenStream is being served
	openAtSubmit     bool // streamOpen when the result was submitted
}

// OpenStream serves the connector's stream until the connector closes it.
func (c *commandService) OpenStream(s connectorpb.ConnectorService_OpenStreamServer) error {
	if _, err := s.Recv(); err != nil {
		return err
	}
	c.setStreamOpen(true)
	defer c.setStreamOpen(false)
	for {
		if _, err := s.Recv(); err != nil {
			return nil
		}
	}
}

func (c *commandService) setStreamOpen(open bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.streamOpen = open
}

func (c *commandService) isStreamOpen() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.streamOpen
}

func (c *commandService) Heartbeat(ctx context.Context, req *connectorpb.HeartbeatRequest) (*connectorpb.HeartbeatResponse, error) {
	if c.replaceWhenHanded && c.handedOut() {
		return nil, status.Error(codes.FailedPrecondition, "connector replaced by a newer registration for this cluster")
	}
	if c.revokeWhenHanded && c.handedOut() {
		return nil, status.Error(codes.NotFound, "connector not registered")
	}
	return c.mockConnectorService.Heartbeat(ctx, req)
}

// A revoked connector must stop at once, even mid-command: the control plane has
// already told the user the cluster is disconnected, so the command must not
// go on to take effect.
func TestConnector_RevokedKillsInFlightCommand(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not available")
	}
	defer func(d time.Duration) { initialHeartbeatInterval = d }(initialHeartbeatInterval)
	initialHeartbeatInterval = 50 * time.Millisecond
	svc := &commandService{seconds: "3", revokeWhenHanded: true}
	svc.rejectAfter = 1
	addr, stop := startCommandServer(t, svc)
	defer stop()
	a := New(&Config{
		ControlPlane: ControlPlaneConfig{URL: addr, Token: "token"},
		Cluster:      ClusterConfig{Name: "test"},
		Kubernetes:   kubeFixture(t),
	})
	a.executor = windowedExecutor(t, "sleep")

	runDone := make(chan error, 1)
	go func() { runDone <- a.Run(context.Background()) }()
	handed := waitHandedOut(t, svc)
	select {
	case err := <-runDone:
		if !errors.Is(err, errRegistrationRejected) {
			t.Fatalf("Run = %v, want the registration rejection", err)
		}
		if took := time.Since(handed); took > 2500*time.Millisecond {
			t.Fatalf("Run returned %s after the command started; it waited for the command", took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("revoked connector did not exit")
	}
}

func (c *commandService) GetPendingCommands(ctx context.Context, req *connectorpb.GetPendingCommandsRequest) (*connectorpb.GetPendingCommandsResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handed {
		return &connectorpb.GetPendingCommandsResponse{}, nil
	}
	c.handed = true
	seconds := c.seconds
	if seconds == "" {
		seconds = "30"
	}
	return &connectorpb.GetPendingCommandsResponse{Commands: []*connectorpb.CommandRequest{
		{RequestId: "req-1", Command: []string{"version", seconds}, TimeoutSeconds: 60, Identity: &connectorpb.Identity{User: "kbridge:alice@example.com"}},
	}}, nil
}

func (c *commandService) SubmitCommandResult(ctx context.Context, req *connectorpb.SubmitCommandResultRequest) (*connectorpb.SubmitCommandResultResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.results = append(c.results, req)
	c.openAtSubmit = c.streamOpen
	return &connectorpb.SubmitCommandResultResponse{Success: true}, nil
}

func startCommandServer(t *testing.T, svc *commandService) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	srv := grpc.NewServer()
	connectorpb.RegisterConnectorServiceServer(srv, svc)
	go func() { _ = srv.Serve(lis) }()
	return lis.Addr().String(), srv.Stop
}

func (c *commandService) handedOut() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.handed
}

// A command running when the connector is told to shut down (SIGTERM, e.g. the
// old pod of a rollout) must finish and be reported with its real result,
// whether or not the connector has learned yet that a newer one replaced it.
func TestConnector_ShutdownLetsInFlightCommandFinish(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not available")
	}
	tests := []struct {
		name     string
		replaced bool
	}{
		{"not yet told it was replaced", false},
		{"replaced first", true},
	}
	defer func(d time.Duration) { initialHeartbeatInterval = d }(initialHeartbeatInterval)
	initialHeartbeatInterval = 50 * time.Millisecond
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &commandService{seconds: "3", replaceWhenHanded: tt.replaced}
			addr, stop := startCommandServer(t, svc)
			defer stop()
			a := New(&Config{
				ControlPlane: ControlPlaneConfig{URL: addr, Token: "token"},
				Cluster:      ClusterConfig{Name: "test"},
				Kubernetes:   kubeFixture(t),
			})
			a.executor = windowedExecutor(t, "sleep") // "kubectl 3" -> sleep 3; Run swaps in the connector's window

			ctx, cancel := context.WithCancel(context.Background())
			runDone := make(chan error, 1)
			go func() { runDone <- a.Run(ctx) }()
			handed := waitHandedOut(t, svc)
			if tt.replaced {
				<-a.replacedC()
			}
			cancel() // same order as cmd/connector: cancel, then Stop
			a.Stop()
			if err := <-runDone; err != nil {
				t.Fatalf("Run = %v, want nil", err)
			}
			if took := time.Since(handed); took < 2500*time.Millisecond {
				t.Fatalf("Run returned %s after the command started, before it could finish", took)
			}
			svc.mu.Lock()
			defer svc.mu.Unlock()
			if len(svc.results) != 1 || svc.results[0].GetRequestId() != "req-1" ||
				svc.results[0].GetErrorMessage() != "" || svc.results[0].GetExitCode() != 0 {
				t.Fatalf("results = %+v, want req-1 reported as run (exit 0, no error)", svc.results)
			}
		})
	}
}

// waitHandedOut waits until the connector has picked up the command and returns when.
func waitHandedOut(t *testing.T, svc *commandService) time.Time {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !svc.handedOut() {
		if time.Now().After(deadline) {
			t.Fatal("connector never picked up the command")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return time.Now()
}

// The control plane treats a replaced connector with no stream as dead and fails
// its running commands, so on shutdown the stream must stay open until the
// command has reported, and close only once Run returns.
func TestConnector_StreamOutlivesShutdownUntilCommandReports(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not available")
	}
	svc := &commandService{seconds: "2"}
	addr, stop := startCommandServer(t, svc)
	defer stop()
	a := New(&Config{
		ControlPlane: ControlPlaneConfig{URL: addr, Token: "token"},
		Cluster:      ClusterConfig{Name: "test"},
		Kubernetes:   kubeFixture(t),
	})
	a.executor = windowedExecutor(t, "sleep")

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- a.Run(ctx) }()
	waitHandedOut(t, svc)
	if !svc.isStreamOpen() {
		t.Fatal("connector stream not open while the command runs")
	}
	cancel() // SIGTERM path
	time.Sleep(300 * time.Millisecond)
	if !svc.isStreamOpen() {
		t.Fatal("connector closed its stream on shutdown while the command was still running")
	}
	a.Stop()
	if err := <-runDone; err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	svc.mu.Lock()
	reported, openAtSubmit := len(svc.results), svc.openAtSubmit
	svc.mu.Unlock()
	if reported != 1 || !openAtSubmit {
		t.Fatalf("results %d, stream open at submit %v; want 1 result submitted with the stream open", reported, openAtSubmit)
	}
	deadline := time.Now().Add(2 * time.Second)
	for svc.isStreamOpen() {
		if time.Now().After(deadline) {
			t.Fatal("connector stream still open after Run returned")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
