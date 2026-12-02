package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/auth"
	"github.com/why-xn/kbridge/internal/execframe"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A restarted connector registers under a new ID; the old registration must not
// linger and receive requests for the cluster.
func TestConnectorStore_RegisterReplacesSameCluster(t *testing.T) {
	tests := []struct {
		name         string
		existing     []*ConnectorInfo
		register     *ConnectorInfo
		wantReplaced []string
		wantIDs      []string
	}{
		{
			name:     "first connector for a cluster",
			register: &ConnectorInfo{ID: "new", ClusterName: "prod"},
			wantIDs:  []string{"new"},
		},
		{
			name:         "restart replaces the previous connector",
			existing:     []*ConnectorInfo{{ID: "old", ClusterName: "prod"}},
			register:     &ConnectorInfo{ID: "new", ClusterName: "prod"},
			wantReplaced: []string{"old"},
			wantIDs:      []string{"new"},
		},
		{
			name:     "other clusters are untouched",
			existing: []*ConnectorInfo{{ID: "dev-connector", ClusterName: "dev"}},
			register: &ConnectorInfo{ID: "new", ClusterName: "prod"},
			wantIDs:  []string{"dev-connector", "new"},
		},
		{
			name:     "re-registering the same ID replaces nothing",
			existing: []*ConnectorInfo{{ID: "same", ClusterName: "prod"}},
			register: &ConnectorInfo{ID: "same", ClusterName: "prod"},
			wantIDs:  []string{"same"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := NewConnectorStore()
			for _, a := range tt.existing {
				store.Register(a)
			}
			replaced := store.Register(tt.register)
			if !slices.Equal(replaced, tt.wantReplaced) {
				t.Fatalf("replaced = %v, want %v", replaced, tt.wantReplaced)
			}
			var ids []string
			for _, a := range store.List() {
				ids = append(ids, a.ID)
			}
			slices.Sort(ids)
			if !slices.Equal(ids, tt.wantIDs) {
				t.Fatalf("connectors = %v, want %v", ids, tt.wantIDs)
			}
			got, ok := store.GetByClusterName(tt.register.ClusterName)
			if !ok || got.ID != tt.register.ID {
				t.Fatalf("cluster routes to %+v, want %s", got, tt.register.ID)
			}
		})
	}
}

// When the CLI half-closes the request (its stdin hit EOF), the connector must be
// told so the remote process sees EOF instead of waiting forever.
func TestRunExecBridge_HalfCloseSendsStdinEOF(t *testing.T) {
	m := NewSessionManager(10)
	rs := &recordingSender{}
	m.RegisterConnectorStream("a1", rs)
	sess, _ := m.StartWithStdin("a1", "", []string{"exec", "-i", "p", "--", "sh"}, "ns")

	upR, upW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runExecBridge(ctx, upR, io.Discard, sess, m, func() {})

	_ = execframe.Encode(upW, execframe.Stdin, []byte("echo hi\n"))
	_ = upW.Close() // clean half-close: io.EOF upstream
	waitFor(t, func() bool { return rs.last().GetStdin().GetEof() })
	if got := rs.last().GetStdin().GetSessionId(); got != sess.ID {
		t.Fatalf("EOF sent for session %q, want %q", got, sess.ID)
	}
}

// A streamed command's exit code must reach the CLI (as a trailer), so a
// failing `kb logs -f` does not look like success.
func TestHandleStreamCommand_ExitCodeTrailer(t *testing.T) {
	tests := []struct {
		name     string
		exitCode int32
		drop     bool // the connector goes away instead of reporting an exit
		want     string
		wantErr  string
	}{
		{"success", 0, false, "0", ""},
		{"failure", 1, false, "1", ""},
		{"connector went away", 0, true, "-1", "connector disconnected"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newTestStore(t)
			jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
			sm := NewSessionManager(10)
			connectors := NewConnectorStore()
			connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: []string{capImpersonation}})
			snd := &fakeSender{}
			sm.RegisterConnectorStream("a1", snd)
			srv := NewHTTPServer(connectors, NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour),
				NewAdminHandlers(store, testPepper, nil), nil, NewAuditRecorder(store), sm, jm)

			go func() {
				for i := 0; i < 400 && snd.lastStart() == nil; i++ {
					time.Sleep(5 * time.Millisecond)
				}
				if tt.drop {
					sm.DropConnector("a1")
				} else if start := snd.lastStart(); start != nil {
					sm.Route(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Exit{
						Exit: &connectorpb.StreamExit{SessionId: start.GetSessionId(), ExitCode: tt.exitCode},
					}})
				}
			}()

			token, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
			body, _ := json.Marshal(ExecRequest{Command: []string{"logs", "-f", "web"}})
			ts := httptest.NewServer(srv.Handler())
			defer ts.Close()
			req, _ := http.NewRequest("POST", ts.URL+"/api/v1/clusters/prod/stream", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			_, _ = io.ReadAll(resp.Body) // trailers are available only after the body
			if got := resp.Trailer.Get(exitCodeTrailer); got != tt.want {
				t.Fatalf("exit code trailer = %q, want %q", got, tt.want)
			}
			if got := resp.Trailer.Get(errorTrailer); got != tt.wantErr {
				t.Fatalf("error trailer = %q, want %q", got, tt.wantErr)
			}
		})
	}
}

func TestCommandQueue_Reassign(t *testing.T) {
	tests := []struct {
		name          string
		connectorID   string
		status        CommandStatus
		wantMoved     int
		wantConnector string
	}{
		{"pending command follows the new connector", "old", CommandStatusPending, 1, "new"},
		{"picked-up command stays with the old connector", "old", CommandStatusRunning, 0, "old"},
		{"other connectors' commands are untouched", "other", CommandStatusPending, 0, "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := NewCommandQueue()
			id, _ := q.Enqueue(tt.connectorID, "prod", "", []string{"get", "pods"}, "", 30, nil)
			if tt.status == CommandStatusRunning {
				q.MarkRunning(id)
			}
			if moved := q.Reassign("old", "new"); moved != tt.wantMoved {
				t.Fatalf("moved = %d, want %d", moved, tt.wantMoved)
			}
			cmd, _ := q.Get(id)
			if cmd.ConnectorID != tt.wantConnector {
				t.Fatalf("command connector = %q, want %q", cmd.ConnectorID, tt.wantConnector)
			}
		})
	}
}

// End to end through the gRPC handler: a restarted connector takes over both the
// cluster's routing and the commands queued for its predecessor.
func TestGRPCServer_Register_RestartTakesOverCluster(t *testing.T) {
	srv, connectors, queue := newTestGRPCServer(t)
	ctx := context.Background()
	req := &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName}

	first, err := srv.Register(ctx, req)
	if err != nil || !first.Success {
		t.Fatalf("first register: %v %+v", err, first)
	}
	queued, _ := queue.Enqueue(first.ConnectorId, testClusterName, "", []string{"get", "pods"}, "", 30, nil)

	second, err := srv.Register(ctx, req)
	if err != nil || !second.Success {
		t.Fatalf("second register: %v %+v", err, second)
	}
	if _, ok := connectors.Get(first.ConnectorId); ok {
		t.Fatal("replaced connector is still registered")
	}
	if got, _ := connectors.GetByClusterName(testClusterName); got.ID != second.ConnectorId {
		t.Fatalf("cluster routes to %s, want %s", got.ID, second.ConnectorId)
	}
	if pending := queue.GetPendingForConnector(second.ConnectorId); len(pending) != 1 || pending[0].RequestID != queued {
		t.Fatalf("queued command not moved to the new connector: %+v", pending)
	}
}

// A replaced id is remembered so its late calls can be told apart from an
// unknown connector; entries older than replacedTTL are dropped on Register.
func TestConnectorStore_WasReplaced(t *testing.T) {
	tests := []struct {
		name string
		age  time.Duration
		want bool
	}{
		{name: "recently replaced", age: 0, want: true},
		{name: "replaced long ago is evicted", age: replacedTTL + time.Minute, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := NewConnectorStore()
			store.Register(&ConnectorInfo{ID: "old", ClusterName: "prod"})
			store.Register(&ConnectorInfo{ID: "new", ClusterName: "prod"})
			store.replaced["old"] = replacedConnector{at: time.Now().Add(-tt.age), cluster: "prod"}
			store.Register(&ConnectorInfo{ID: "other", ClusterName: "dev"})
			if got := store.WasReplaced("old"); got != tt.want {
				t.Fatalf("WasReplaced(old) = %v, want %v", got, tt.want)
			}
			if store.WasReplaced("new") || store.WasReplaced("never-seen") {
				t.Fatal("current or unknown id reported as replaced")
			}
		})
	}
}

// The pod a rollout replaced must not re-register and take the cluster back:
// every call from its id is refused with FailedPrecondition, and the new
// connector keeps the cluster.
func TestGRPCServer_ReplacedConnectorRefused(t *testing.T) {
	srv, connectors, _ := newTestGRPCServer(t)
	ctx := context.Background()
	req := &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName}
	old, _ := srv.Register(ctx, req)
	current, _ := srv.Register(ctx, req)

	calls := map[string]func(id string) error{
		"Heartbeat": func(id string) error {
			_, err := srv.Heartbeat(ctx, &connectorpb.HeartbeatRequest{ConnectorId: id})
			return err
		},
		"GetPendingCommands": func(id string) error {
			_, err := srv.GetPendingCommands(ctx, &connectorpb.GetPendingCommandsRequest{ConnectorId: id})
			return err
		},
		"OpenStream": func(id string) error {
			fs := newFakeOpenStream(id)
			close(fs.incoming)
			return srv.OpenStream(fs)
		},
		"GetDesiredBindings": func(id string) error {
			_, err := srv.GetDesiredBindings(ctx, &connectorpb.GetDesiredBindingsRequest{ConnectorId: id})
			return err
		},
		"ReportBindingSync": func(id string) error {
			_, err := srv.ReportBindingSync(ctx, &connectorpb.ReportBindingSyncRequest{ConnectorId: id})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			st, _ := status.FromError(call(old.ConnectorId))
			if st.Code() != codes.FailedPrecondition || st.Message() != "connector replaced by a newer registration for this cluster" {
				t.Fatalf("replaced connector got %v %q", st.Code(), st.Message())
			}
		})
	}
	if _, err := srv.Heartbeat(ctx, &connectorpb.HeartbeatRequest{ConnectorId: current.ConnectorId}); err != nil {
		t.Fatalf("current connector heartbeat: %v", err)
	}
	if got, _ := connectors.GetByClusterName(testClusterName); got.ID != current.ConnectorId || got.Status != ConnectorStatusConnected {
		t.Fatalf("cluster routes to %+v, want connected %s", got, current.ConnectorId)
	}
}

// A replaced connector is told to stand by only while the connector that replaced it
// serves the cluster; once that one is gone it is told NotFound, so it
// registers again and the cluster is not left without a connector.
func TestGRPCServer_ReplacedConnectorToldNotFoundWhenReplacerGone(t *testing.T) {
	tests := []struct {
		name     string
		goAway   func(*ConnectorStore, string)
		wantCode codes.Code
	}{
		{"replacer connected", func(*ConnectorStore, string) {}, codes.FailedPrecondition},
		{"replacer disconnected", func(a *ConnectorStore, id string) { a.MarkConnectorDisconnected(id) }, codes.NotFound},
		{"replacer dropped", func(a *ConnectorStore, id string) { a.Remove(id) }, codes.NotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, connectors, _ := newTestGRPCServer(t)
			ctx := context.Background()
			req := &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName}
			old, _ := srv.Register(ctx, req)
			current, _ := srv.Register(ctx, req)
			tt.goAway(connectors, current.ConnectorId)
			_, err := srv.Heartbeat(ctx, &connectorpb.HeartbeatRequest{ConnectorId: old.ConnectorId})
			if got := status.Code(err); got != tt.wantCode {
				t.Fatalf("replaced connector heartbeat = %v, want %v", got, tt.wantCode)
			}
		})
	}
}

// A replaced connector whose stream is still open is alive and standing by: the
// command it is running must finish and be reported, not be failed when the
// new connector registers. Once its stream closes it never will report, so the
// command fails then.
func TestGRPCServer_ReplacedConnectorFinishesRunningCommand(t *testing.T) {
	tests := []struct {
		name      string
		closeOld  bool
		wantError string
	}{
		{"result reported while standing by", false, ""},
		{"stream closes before the result", true, "connector shut down while the command was running; retry it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, queue := newTestGRPCServer(t)
			ctx := context.Background()
			req := &connectorpb.RegisterRequest{ConnectorToken: testConnectorToken, ClusterName: testClusterName}
			old, _ := srv.Register(ctx, req)
			fs := newFakeOpenStream(old.ConnectorId)
			streamDone := make(chan struct{})
			go func() { _ = srv.OpenStream(fs); close(streamDone) }()
			fs.waitRegistered(t)
			running, _ := queue.Enqueue(old.ConnectorId, testClusterName, "u@x", []string{"get", "pods"}, "", 30, nil)
			queue.MarkRunning(running)

			srv.Register(ctx, req)
			if c, _ := queue.Get(running); c.Status != CommandStatusRunning {
				t.Fatalf("running command became %s when the new connector registered", c.Status)
			}
			if tt.closeOld {
				close(fs.incoming)
				<-streamDone
			} else {
				srv.SubmitCommandResult(ctx, &connectorpb.SubmitCommandResultRequest{RequestId: running, Stdout: []byte("ok")})
			}
			waitCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			res, err := queue.WaitForResult(waitCtx, running)
			if err != nil || res.ErrorMessage != tt.wantError {
				t.Fatalf("result = %+v, %v; want error %q", res, err, tt.wantError)
			}
			if !tt.closeOld {
				close(fs.incoming)
				<-streamDone
			}
		})
	}
}
