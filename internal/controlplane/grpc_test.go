package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/auth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	testConnectorToken = "valid-token"
	testClusterName    = "test-cluster"
)

func newTestGRPCServer(t *testing.T) (*GRPCServer, *ConnectorStore, *CommandQueue) {
	t.Helper()
	connectors := NewConnectorStore()
	cmdQueue := NewCommandQueue()
	db := newTestStore(t)
	seedClusterToken(t, db, testClusterName, testConnectorToken, nil)
	authn := NewConnectorAuthenticator(db, testPepper)
	return NewGRPCServer(connectors, cmdQueue, authn, NewSessionManager(10)), connectors, cmdQueue
}

func TestGRPCServer_Register_Success(t *testing.T) {
	srv, store, _ := newTestGRPCServer(t)
	ctx := context.Background()

	req := &connectorpb.RegisterRequest{
		ConnectorToken: "valid-token",
		ClusterName:    "test-cluster",
	}

	resp, err := srv.Register(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !resp.Success {
		t.Errorf("expected success=true, got error: %s", resp.ErrorMessage)
	}

	if !strings.HasPrefix(resp.ConnectorId, "connector-") {
		t.Errorf("expected connector_id to start with 'connector-', got %q", resp.ConnectorId)
	}

	// Verify connector is stored
	connector, exists := store.Get(resp.ConnectorId)
	if !exists {
		t.Fatal("connector should be stored after registration")
	}

	if connector.ClusterName != "test-cluster" {
		t.Errorf("expected cluster name 'test-cluster', got %q", connector.ClusterName)
	}
}

func TestGRPCServer_Register_PersistsClusterConnected(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	cluster := seedClusterToken(t, db, "edge", "edge-token", nil)
	srv := NewGRPCServer(NewConnectorStore(), NewCommandQueue(), NewConnectorAuthenticator(db, testPepper), NewSessionManager(10))

	resp, err := srv.Register(ctx, &connectorpb.RegisterRequest{
		ConnectorToken: "edge-token",
		ClusterName:    "edge",
	})
	if err != nil || !resp.Success {
		t.Fatalf("register failed: err=%v resp=%+v", err, resp)
	}

	got, err := db.GetClusterByID(ctx, cluster.ID)
	if err != nil {
		t.Fatalf("get cluster: %v", err)
	}
	if got.Status != ConnectorStatusConnected {
		t.Errorf("want status connected, got %q", got.Status)
	}
	if got.ConnectorID != resp.ConnectorId {
		t.Errorf("want connector id %q, got %q", resp.ConnectorId, got.ConnectorID)
	}
	if got.LastSeenAt == nil {
		t.Errorf("expected last_seen persisted, got %+v", got)
	}
}

func TestGRPCServer_Register_RevokedToken(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	seedClusterToken(t, db, "edge", "edge-token", func(at *ConnectorToken) { at.IsRevoked = true })
	srv := NewGRPCServer(NewConnectorStore(), NewCommandQueue(), NewConnectorAuthenticator(db, testPepper), NewSessionManager(10))

	resp, err := srv.Register(ctx, &connectorpb.RegisterRequest{
		ConnectorToken: "edge-token",
		ClusterName:    "edge",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Success {
		t.Fatal("expected revoked token to be rejected")
	}
	if resp.ErrorMessage != "connector token revoked" {
		t.Errorf("want 'connector token revoked', got %q", resp.ErrorMessage)
	}
}

// revokeDuringRegister revokes the connector token the way HandleRevokeConnectorToken
// does (DB first, then drop) when Register persists the cluster: after
// Authenticate passed and before the connector is tracked.
type revokeDuringRegister struct {
	*SQLiteStore
	connectors *ConnectorStore
	hash       string
}

func (r *revokeDuringRegister) UpdateCluster(ctx context.Context, c *Cluster) error {
	tok, err := r.GetConnectorTokenByHash(ctx, r.hash)
	if err != nil || tok == nil {
		return fmt.Errorf("finding token: %v", err)
	}
	if err := r.RevokeConnectorToken(ctx, tok.ID); err != nil {
		return err
	}
	r.connectors.DropByToken(tok.ID)
	return r.SQLiteStore.UpdateCluster(ctx, c)
}

func TestGRPCServer_Register_RevokedDuringRegister(t *testing.T) {
	db := newTestStore(t)
	seedClusterToken(t, db, testClusterName, testConnectorToken, nil)
	connectors := NewConnectorStore()
	hook := &revokeDuringRegister{SQLiteStore: db, connectors: connectors, hash: hashConnectorToken(testPepper, testConnectorToken)}
	srv := NewGRPCServer(connectors, NewCommandQueue(), NewConnectorAuthenticator(hook, testPepper), NewSessionManager(10))

	resp, err := srv.Register(context.Background(), &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Success || resp.ErrorMessage != "connector token revoked" {
		t.Fatalf("resp = %+v, want refused with 'connector token revoked'", resp)
	}
	if _, ok := connectors.GetByClusterName(testClusterName); ok {
		t.Fatal("connector registered with a token revoked during registration")
	}
}

func TestGRPCServer_Register_InvalidToken(t *testing.T) {
	srv, _, _ := newTestGRPCServer(t)
	ctx := context.Background()

	req := &connectorpb.RegisterRequest{
		ConnectorToken: "invalid-token",
		ClusterName:    "test-cluster",
	}

	resp, err := srv.Register(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.Success {
		t.Error("expected success=false for invalid token")
	}

	if resp.ErrorMessage != "invalid connector token" {
		t.Errorf("expected error message 'invalid connector token', got %q", resp.ErrorMessage)
	}
}

func TestGRPCServer_Register_MissingClusterName(t *testing.T) {
	srv, _, _ := newTestGRPCServer(t)
	ctx := context.Background()

	req := &connectorpb.RegisterRequest{
		ConnectorToken: "valid-token",
		ClusterName:    "",
	}

	resp, err := srv.Register(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.Success {
		t.Error("expected success=false for missing cluster name")
	}

	if resp.ErrorMessage != "cluster_name is required" {
		t.Errorf("expected error message 'cluster_name is required', got %q", resp.ErrorMessage)
	}
}

func TestGRPCServer_Register_MultipleConnectors(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	store := NewConnectorStore()
	srv := NewGRPCServer(store, NewCommandQueue(), NewConnectorAuthenticator(db, testPepper), NewSessionManager(10))

	// Each cluster has its own token: a token authorizes exactly one cluster.
	clusters := []string{"cluster-a", "cluster-b", "cluster-c"}
	connectorIDs := make([]string, len(clusters))

	for i, cluster := range clusters {
		token := "token-" + cluster
		seedClusterToken(t, db, cluster, token, nil)

		req := &connectorpb.RegisterRequest{
			ConnectorToken: token,
			ClusterName:    cluster,
		}

		resp, err := srv.Register(ctx, req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if !resp.Success {
			t.Errorf("expected success for cluster %s", cluster)
		}

		connectorIDs[i] = resp.ConnectorId
	}

	// Verify all connectors are stored
	connectors := store.List()
	if len(connectors) != 3 {
		t.Errorf("expected 3 connectors, got %d", len(connectors))
	}

	// Verify all connector IDs are unique
	seen := make(map[string]bool)
	for _, id := range connectorIDs {
		if seen[id] {
			t.Errorf("duplicate connector ID: %s", id)
		}
		seen[id] = true
	}
}

func TestGRPCServer_Heartbeat_Success(t *testing.T) {
	srv, store, _ := newTestGRPCServer(t)
	ctx := context.Background()

	// First register a connector
	regReq := &connectorpb.RegisterRequest{
		ConnectorToken: "valid-token",
		ClusterName:    "test-cluster",
	}

	regResp, _ := srv.Register(ctx, regReq)

	// Send heartbeat
	req := &connectorpb.HeartbeatRequest{
		ConnectorId: regResp.ConnectorId,
		Status:      connectorpb.ConnectorStatus_CONNECTOR_STATUS_HEALTHY,
	}

	resp, err := srv.Heartbeat(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !resp.Acknowledged {
		t.Error("expected acknowledged=true")
	}

	if resp.NextHeartbeatSeconds != DefaultHeartbeatInterval {
		t.Errorf("expected next_heartbeat_seconds=%d, got %d",
			DefaultHeartbeatInterval, resp.NextHeartbeatSeconds)
	}

	// Verify connector status is updated
	connector, _ := store.Get(regResp.ConnectorId)
	if connector.Status != ConnectorStatusConnected {
		t.Errorf("expected status %q, got %q", ConnectorStatusConnected, connector.Status)
	}
}

func TestGRPCServer_Heartbeat_UnregisteredConnector(t *testing.T) {
	srv, _, _ := newTestGRPCServer(t)
	ctx := context.Background()

	req := &connectorpb.HeartbeatRequest{
		ConnectorId: "unknown-connector",
		Status:      connectorpb.ConnectorStatus_CONNECTOR_STATUS_HEALTHY,
	}

	_, err := srv.Heartbeat(ctx, req)
	if err == nil {
		t.Fatal("expected error for unknown connector")
	}

	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %v", err)
	}

	if st.Code() != codes.NotFound {
		t.Errorf("expected code %v, got %v", codes.NotFound, st.Code())
	}
}

func TestGRPCServer_Heartbeat_MissingConnectorID(t *testing.T) {
	srv, _, _ := newTestGRPCServer(t)
	ctx := context.Background()

	req := &connectorpb.HeartbeatRequest{
		ConnectorId: "",
		Status:      connectorpb.ConnectorStatus_CONNECTOR_STATUS_HEALTHY,
	}

	_, err := srv.Heartbeat(ctx, req)
	if err == nil {
		t.Fatal("expected error for missing connector ID")
	}

	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %v", err)
	}

	if st.Code() != codes.InvalidArgument {
		t.Errorf("expected code %v, got %v", codes.InvalidArgument, st.Code())
	}
}

func TestConvertConnectorStatus(t *testing.T) {
	tests := []struct {
		input connectorpb.ConnectorStatus
		want  string
	}{
		{connectorpb.ConnectorStatus_CONNECTOR_STATUS_HEALTHY, ConnectorStatusConnected},
		{connectorpb.ConnectorStatus_CONNECTOR_STATUS_DEGRADED, ConnectorStatusConnected},
		{connectorpb.ConnectorStatus_CONNECTOR_STATUS_UNKNOWN, ConnectorStatusConnected},
	}

	for _, tt := range tests {
		t.Run(tt.input.String(), func(t *testing.T) {
			got := convertConnectorStatus(tt.input)
			if got != tt.want {
				t.Errorf("expected %q, got %q", tt.want, got)
			}
		})
	}
}

func TestGenerateConnectorID(t *testing.T) {
	// Generate multiple IDs and check they are unique
	ids := make(map[string]bool)
	for i := 0; i < 100; i++ {
		id, err := generateConnectorID()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if !strings.HasPrefix(id, "connector-") {
			t.Errorf("expected ID to start with 'connector-', got %q", id)
		}

		if ids[id] {
			t.Errorf("duplicate ID generated: %s", id)
		}
		ids[id] = true
	}
}

func TestGRPCServer_GetPendingCommands_Success(t *testing.T) {
	srv, store, cmdQueue := newTestGRPCServer(t)
	ctx := context.Background()

	// Register a connector
	regReq := &connectorpb.RegisterRequest{
		ConnectorToken: "valid-token",
		ClusterName:    "test-cluster",
	}
	regResp, _ := srv.Register(ctx, regReq)
	connectorID := regResp.ConnectorId

	// Queue some commands
	cmdQueue.Enqueue(connectorID, "test-cluster", "", []string{"get", "pods"}, "default", 30, nil)
	cmdQueue.Enqueue(connectorID, "test-cluster", "", []string{"get", "services"}, "", 30, nil)

	// Get pending commands
	req := &connectorpb.GetPendingCommandsRequest{
		ConnectorId: connectorID,
	}

	resp, err := srv.GetPendingCommands(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(resp.Commands) != 2 {
		t.Fatalf("expected 2 commands, got %d", len(resp.Commands))
	}

	// Verify commands are marked as running
	pending := cmdQueue.GetPendingForConnector(connectorID)
	if len(pending) != 0 {
		t.Errorf("expected 0 pending commands after retrieval, got %d", len(pending))
	}

	// Verify connector is registered (used to silence unused variable warning)
	_, exists := store.Get(connectorID)
	if !exists {
		t.Error("expected connector to be registered")
	}
}

func TestGRPCServer_GetPendingCommands_MissingConnectorID(t *testing.T) {
	srv, _, _ := newTestGRPCServer(t)
	ctx := context.Background()

	req := &connectorpb.GetPendingCommandsRequest{
		ConnectorId: "",
	}

	_, err := srv.GetPendingCommands(ctx, req)
	if err == nil {
		t.Fatal("expected error for missing connector ID")
	}

	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %v", err)
	}

	if st.Code() != codes.InvalidArgument {
		t.Errorf("expected code %v, got %v", codes.InvalidArgument, st.Code())
	}
}

func TestGRPCServer_GetPendingCommands_UnregisteredConnector(t *testing.T) {
	srv, _, _ := newTestGRPCServer(t)
	ctx := context.Background()

	req := &connectorpb.GetPendingCommandsRequest{
		ConnectorId: "unknown-connector",
	}

	_, err := srv.GetPendingCommands(ctx, req)
	if err == nil {
		t.Fatal("expected error for unregistered connector")
	}

	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %v", err)
	}

	if st.Code() != codes.NotFound {
		t.Errorf("expected code %v, got %v", codes.NotFound, st.Code())
	}
}

func TestGRPCServer_SubmitCommandResult_Success(t *testing.T) {
	srv, _, cmdQueue := newTestGRPCServer(t)
	ctx := context.Background()

	// Queue a command
	requestID, _ := cmdQueue.Enqueue("connector-1", "test-cluster", "", []string{"get", "pods"}, "", 30, nil)
	cmdQueue.MarkRunning(requestID)

	// Submit result
	req := &connectorpb.SubmitCommandResultRequest{
		RequestId: requestID,
		Stdout:    []byte("pod-1\npod-2"),
		Stderr:    nil,
		ExitCode:  0,
	}

	resp, err := srv.SubmitCommandResult(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !resp.Success {
		t.Error("expected success=true")
	}

	// Verify command is marked as completed
	cmd, _ := cmdQueue.Get(requestID)
	if cmd.Status != CommandStatusCompleted {
		t.Errorf("expected status %q, got %q", CommandStatusCompleted, cmd.Status)
	}
}

func TestGRPCServer_SubmitCommandResult_WithError(t *testing.T) {
	srv, _, cmdQueue := newTestGRPCServer(t)
	ctx := context.Background()

	// Queue a command
	requestID, _ := cmdQueue.Enqueue("connector-1", "test-cluster", "", []string{"get", "pods"}, "", 30, nil)
	cmdQueue.MarkRunning(requestID)

	// Submit result with error
	req := &connectorpb.SubmitCommandResultRequest{
		RequestId:    requestID,
		ErrorMessage: "kubectl not found",
	}

	resp, err := srv.SubmitCommandResult(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !resp.Success {
		t.Error("expected success=true")
	}

	// Verify command is marked as failed
	cmd, _ := cmdQueue.Get(requestID)
	if cmd.Status != CommandStatusFailed {
		t.Errorf("expected status %q, got %q", CommandStatusFailed, cmd.Status)
	}
}

func TestGRPCServer_SubmitCommandResult_MissingRequestID(t *testing.T) {
	srv, _, _ := newTestGRPCServer(t)
	ctx := context.Background()

	req := &connectorpb.SubmitCommandResultRequest{
		RequestId: "",
	}

	_, err := srv.SubmitCommandResult(ctx, req)
	if err == nil {
		t.Fatal("expected error for missing request ID")
	}

	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %v", err)
	}

	if st.Code() != codes.InvalidArgument {
		t.Errorf("expected code %v, got %v", codes.InvalidArgument, st.Code())
	}
}

func TestGRPCServer_OpenStream_RegistersAndRoutes(t *testing.T) {
	ctx := context.Background()
	db := newTestStore(t)
	seedClusterToken(t, db, "edge", "edge-stream-token", nil)
	sm := NewSessionManager(10)
	srv := NewGRPCServer(NewConnectorStore(), NewCommandQueue(), NewConnectorAuthenticator(db, testPepper), sm)

	// Register the connector in the in-memory store so OpenStream accepts it.
	resp, _ := srv.Register(ctx, &connectorpb.RegisterRequest{ConnectorToken: "edge-stream-token", ClusterName: "edge"})

	fs := newFakeOpenStream(resp.ConnectorId)
	go func() { _ = srv.OpenStream(fs) }()
	fs.waitRegistered(t)

	// Once registered, the manager can start a session for this connector.
	if _, err := sm.Start(resp.ConnectorId, "", []string{"logs", "-f"}, ""); err != nil {
		t.Fatalf("start after OpenStream: %v", err)
	}
}

type fakeOpenStream struct {
	connectorpb.ConnectorService_OpenStreamServer
	connectorID string
	incoming    chan *connectorpb.ConnectorStreamMessage
	sent        chan *connectorpb.ControlPlaneStreamMessage
	ctx         context.Context
}

func newFakeOpenStream(connectorID string) *fakeOpenStream {
	f := &fakeOpenStream{
		connectorID: connectorID,
		incoming:    make(chan *connectorpb.ConnectorStreamMessage, 4),
		sent:        make(chan *connectorpb.ControlPlaneStreamMessage, 4),
		ctx:         context.Background(),
	}
	f.incoming <- &connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Register{
		Register: &connectorpb.StreamRegister{ConnectorId: connectorID},
	}}
	return f
}

func (f *fakeOpenStream) Context() context.Context { return f.ctx }
func (f *fakeOpenStream) Send(m *connectorpb.ControlPlaneStreamMessage) error {
	f.sent <- m
	return nil
}
func (f *fakeOpenStream) Recv() (*connectorpb.ConnectorStreamMessage, error) {
	msg, ok := <-f.incoming
	if !ok {
		return nil, io.EOF
	}
	return msg, nil
}
func (f *fakeOpenStream) waitRegistered(t *testing.T) {
	t.Helper()
	// Give the handler a moment to process the Register message.
	time.Sleep(100 * time.Millisecond)
}

func TestExec_SendsIdentity(t *testing.T) {
	t.Run("queued command", func(t *testing.T) {
		grpcSrv, connectors, queue := newTestGRPCServer(t)
		reg, _ := grpcSrv.Register(context.Background(), &connectorpb.RegisterRequest{
			ConnectorToken: testConnectorToken, ClusterName: testClusterName, Capabilities: []string{"impersonation"},
		})
		jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
		httpSrv := NewHTTPServer(connectors, queue, nil, nil, nil, nil, nil, jm)
		token, _ := jm.GenerateAccessToken(&auth.UserClaims{UserID: "u1", Email: "alice@x"})
		body, _ := json.Marshal(ExecRequest{Command: []string{"get", "pods"}, Timeout: 1})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/clusters/"+testClusterName+"/exec", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		go httpSrv.Handler().ServeHTTP(httptest.NewRecorder(), req)

		cmd := waitPendingCommand(t, grpcSrv, reg.ConnectorId)
		if got := cmd.GetIdentity().GetUser(); got != "kbridge:alice@x" {
			t.Errorf("identity user = %q, want kbridge:alice@x", got)
		}
	})
	t.Run("stream start", func(t *testing.T) {
		sm, snd := NewSessionManager(10), &fakeSender{}
		sm.RegisterConnectorStream("a1", snd)
		if _, err := sm.Start("a1", "alice@x", []string{"logs", "-f"}, ""); err != nil {
			t.Fatalf("start: %v", err)
		}
		if got := snd.lastStart().GetIdentity().GetUser(); got != "kbridge:alice@x" {
			t.Errorf("identity user = %q, want kbridge:alice@x", got)
		}
	})
	t.Run("port-forward start", func(t *testing.T) {
		sm, snd := NewSessionManager(10), &fakeSender{}
		sm.RegisterConnectorStream("a1", snd)
		if _, err := sm.StartPortForward("a1", "alice@x", "pod", "ns", []uint32{80}); err != nil {
			t.Fatalf("start: %v", err)
		}
		if got := snd.sentMessages()[0].GetPfStart().GetIdentity().GetUser(); got != "kbridge:alice@x" {
			t.Errorf("identity user = %q, want kbridge:alice@x", got)
		}
	})
}

// waitPendingCommand polls the connector's queue until the handler has enqueued a command.
func waitPendingCommand(t *testing.T, srv *GRPCServer, connectorID string) *connectorpb.CommandRequest {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		resp, err := srv.GetPendingCommands(context.Background(), &connectorpb.GetPendingCommandsRequest{ConnectorId: connectorID})
		if err == nil && len(resp.Commands) > 0 {
			return resp.Commands[0]
		}
	}
	t.Fatal("no command was queued")
	return nil
}

func TestGRPCServer_Register_ReplacedConnectorCommands(t *testing.T) {
	srv, _, cmdQueue := newTestGRPCServer(t)
	ctx := context.Background()
	req := &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName}

	first, err := srv.Register(ctx, req)
	if err != nil || !first.Success {
		t.Fatalf("first register: %v %s", err, first.GetErrorMessage())
	}
	running, _ := cmdQueue.Enqueue(first.ConnectorId, testClusterName, "u@x", []string{"get", "pods"}, "", 30, nil)
	cmdQueue.MarkRunning(running)
	pending, _ := cmdQueue.Enqueue(first.ConnectorId, testClusterName, "u@x", []string{"get", "pods"}, "", 30, nil)

	second, err := srv.Register(ctx, req)
	if err != nil || !second.Success {
		t.Fatalf("second register: %v %s", err, second.GetErrorMessage())
	}

	waitCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	res, err := cmdQueue.WaitForResult(waitCtx, running)
	if err != nil {
		t.Fatalf("running command was not failed: %v", err)
	}
	if want := "connector shut down while the command was running; retry it"; res.ErrorMessage != want || res.ExitCode != -1 {
		t.Errorf("got (%q, %d), want (%q, -1)", res.ErrorMessage, res.ExitCode, want)
	}
	p, _ := cmdQueue.Get(pending)
	if p.ConnectorID != second.ConnectorId || p.Status != CommandStatusPending {
		t.Errorf("pending command: connector %s status %s, want moved to %s and still pending", p.ConnectorID, p.Status, second.ConnectorId)
	}
}

// A dead connector's stream ends long before its heartbeat times out; the cluster
// must read disconnected as soon as the stream closes, unless the stream that
// closed is no longer the connector's current one.
func TestOpenStream_CloseMarksDisconnected(t *testing.T) {
	tests := []struct {
		name string
		// between runs after the first stream opened and before it closes; it
		// returns the connector id expected to stay connected, or "" for none.
		between       func(t *testing.T, srv *GRPCServer, first string) string
		wantQueuedErr string
	}{
		{"stream close marks the connector disconnected", func(*testing.T, *GRPCServer, string) string { return "" },
			`cluster "test-cluster": connector is disconnected`},
		{"replacement connector is unaffected", registerReplacement, ""},
		{"re-opened stream is unaffected", reopenStream, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, connectors, queue := newTestGRPCServer(t)
			connectors.OnDisconnect = failQueuedOnDisconnect(queue)
			reg, _ := srv.Register(context.Background(), &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName})
			cmdID, _ := queue.Enqueue(reg.ConnectorId, testClusterName, "", []string{"get", "pods"}, "default", 30, nil)
			fs := newFakeOpenStream(reg.ConnectorId)
			done := make(chan struct{})
			go func() { _ = srv.OpenStream(fs); close(done) }()
			fs.waitRegistered(t)
			live := tt.between(t, srv, reg.ConnectorId)
			close(fs.incoming)
			<-done

			assertStreamCloseOutcome(t, srv, reg.ConnectorId, live)
			if tt.wantQueuedErr != "" {
				assertQueuedFailed(t, queue, cmdID, tt.wantQueuedErr)
			}
		})
	}
}

func registerReplacement(t *testing.T, srv *GRPCServer, _ string) string {
	resp, err := srv.Register(context.Background(), &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName})
	if err != nil || !resp.Success {
		t.Fatalf("register replacement: %v", err)
	}
	return resp.ConnectorId
}

// reopenStream reopens the connector's stream after a blip marked it disconnected;
// the new stream alone must mark it connected again.
func reopenStream(t *testing.T, srv *GRPCServer, first string) string {
	srv.connectors.MarkConnectorDisconnected(first)
	go func() { _ = srv.OpenStream(newFakeOpenStream(first)) }()
	time.Sleep(100 * time.Millisecond)
	return first
}

func assertStreamCloseOutcome(t *testing.T, srv *GRPCServer, first, live string) {
	t.Helper()
	if live == "" {
		a, ok := srv.connectors.Get(first)
		if !ok || a.Status != ConnectorStatusDisconnected {
			t.Fatalf("connector after stream close = %+v, want disconnected", a)
		}
		return
	}
	a, ok := srv.connectors.Get(live)
	if !ok || a.Status != ConnectorStatusConnected {
		t.Fatalf("connector %s = %+v, want still connected", live, a)
	}
	if live == first {
		if _, err := srv.sessions.Start(first, "", []string{"logs"}, ""); err != nil {
			t.Fatalf("re-opened stream was unregistered by the old one: %v", err)
		}
	}
}

func assertQueuedFailed(t *testing.T, q *CommandQueue, id, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := q.WaitForResult(ctx, id)
	if err != nil || res.ErrorMessage != want {
		t.Fatalf("queued command: res=%+v err=%v, want %q", res, err, want)
	}
}

// A heartbeat from a live connector heals a transient stream drop.
func TestHeartbeat_ReconnectsAfterStreamDrop(t *testing.T) {
	srv, connectors, _ := newTestGRPCServer(t)
	reg, _ := srv.Register(context.Background(), &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName})
	if !connectors.MarkConnectorDisconnected(reg.ConnectorId) {
		t.Fatal("MarkConnectorDisconnected = false for a connected connector")
	}
	if connectors.MarkConnectorDisconnected(reg.ConnectorId) {
		t.Error("MarkConnectorDisconnected = true for an already disconnected connector")
	}
	if _, err := srv.Heartbeat(context.Background(), &connectorpb.HeartbeatRequest{ConnectorId: reg.ConnectorId}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if a, _ := connectors.Get(reg.ConnectorId); a.Status != ConnectorStatusConnected {
		t.Fatalf("status after heartbeat = %s, want connected", a.Status)
	}
}

// fakeTransportStream names the method a fake server stream was called for.
type fakeTransportStream struct{ grpc.ServerTransportStream }

func (fakeTransportStream) Method() string { return "/kbridge.agent.v1.AgentService/Register" } // pre-rename: the 0.3.1 service

// A 0.3.1 agent calls a service that no longer exists; the control plane
// says so in its log instead of answering Unimplemented in silence.
func TestUnknownServiceIsLogged(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	ctx := grpc.NewContextWithServerTransportStream(context.Background(), fakeTransportStream{})
	err := logUnknownService(nil, fakeServerStream{ctx: ctx})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("err = %v, want Unimplemented", err)
	}
	if !strings.Contains(buf.String(), "kbridge agent of 0.3.1 or older called /kbridge.agent.v1.AgentService/Register: replace it with kbridge-connector") { // pre-rename
		t.Errorf("log = %q", buf.String())
	}
}

type fakeServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (f fakeServerStream) Context() context.Context { return f.ctx }
