package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/auth"
)

// kindFixture is a server with a connected connector for "prod", a disconnected
// one for "down", a get-only policy, and a signed-in user.
type kindFixture struct {
	srv   *HTTPServer
	store *SQLiteStore
	queue *CommandQueue
	sm    *SessionManager
	snd   *fakeSender
	token string
}

func newKindFixture(t *testing.T) *kindFixture {
	t.Helper()
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	eng := &PolicyEngine{}
	eng.current.Store(mustParse(t, "default: viewer\nroles:\n  - name: viewer\n    rules:\n      - clusters: [\"*\"]\n        namespaces: [\"*\"]\n        resources: [\"*\"]\n        verbs: [\"get\", \"logs\"]\n"))
	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: []string{capImpersonation}})
	connectors.Register(&ConnectorInfo{ID: "a2", ClusterName: "down", Capabilities: []string{capImpersonation}})
	connectors.MarkConnectorDisconnected("a2")
	f := &kindFixture{store: store, queue: NewCommandQueue(), sm: NewSessionManager(10), snd: &fakeSender{}}
	f.sm.RegisterConnectorStream("a1", f.snd)
	f.srv = NewHTTPServer(connectors, f.queue, NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), eng, NewAuditRecorder(store), f.sm, jm)
	user := &User{Email: "dev@x.com", Name: "Dev", PasswordHash: "h", IsActive: true}
	if err := store.CreateUser(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	f.token, _ = jm.GenerateAccessToken(&auth.UserClaims{UserID: user.ID, Email: user.Email})
	return f
}

// exec posts a one-shot command; ctx bounds the wait for a result.
func (f *kindFixture) exec(ctx context.Context, cluster string, command []string) *httptest.ResponseRecorder {
	return f.execReq(ctx, cluster, ExecRequest{Command: command})
}

func (f *kindFixture) execReq(ctx context.Context, cluster string, exec ExecRequest) *httptest.ResponseRecorder {
	body, _ := json.Marshal(exec)
	req, _ := http.NewRequestWithContext(ctx, "POST", "/api/v1/clusters/"+cluster+"/exec", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.token)
	w := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(w, req)
	return w
}

// answer completes the first command the connector is sent with result.
func (f *kindFixture) answer(result CommandResult) {
	go func() {
		for i := 0; i < 400; i++ {
			if p := f.queue.GetPendingForConnector("a1"); len(p) > 0 {
				result.RequestID = p[0].RequestID
				f.queue.Complete(p[0].RequestID, &result)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

// connectorGone fails the next command the way a dropped connector does.
func (f *kindFixture) connectorGone(msg string) {
	go func() {
		for i := 0; i < 400; i++ {
			if p := f.queue.GetPendingForConnector("a1"); len(p) > 0 {
				f.queue.FailForConnector("a1", msg)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

type kindResult struct {
	code       int
	kind, msg  string
	auditState string
	auditMsg   string
}

func (f *kindFixture) result(w *httptest.ResponseRecorder) kindResult {
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	r := kindResult{code: w.Code}
	r.kind, _ = body["kind"].(string)
	r.msg, _ = body["error"].(string)
	if logs, _, _ := f.store.ListAuditLogs(context.Background(), AuditLogFilter{}); len(logs) > 0 {
		r.auditState, r.auditMsg = logs[0].Status, logs[0].ErrorMessage
	}
	return r
}

// stream runs a stream that the connector ends with errMsg and returns the kind trailer.
func (f *kindFixture) stream(t *testing.T, errMsg string) kindResult {
	go func() {
		for i := 0; i < 400 && f.snd.lastStart() == nil; i++ {
			time.Sleep(5 * time.Millisecond)
		}
		if start := f.snd.lastStart(); start != nil {
			f.sm.Route(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Exit{
				Exit: &connectorpb.StreamExit{SessionId: start.GetSessionId(), ExitCode: -1, ErrorMessage: errMsg},
			}})
		}
	}()
	ts := httptest.NewServer(f.srv.Handler())
	defer ts.Close()
	body, _ := json.Marshal(ExecRequest{Command: []string{"logs", "-f", "web"}})
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/clusters/prod/stream", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body) // trailers arrive after the body
	return kindResult{code: resp.StatusCode, kind: resp.Trailer.Get(errorKindTrailer), msg: resp.Trailer.Get(errorTrailer)}
}

func TestErrorKinds(t *testing.T) {
	bg := context.Background()
	tests := []struct {
		name string
		run  func(t *testing.T, f *kindFixture) kindResult
		want kindResult // empty audit fields are not checked
	}{
		{"no token", func(t *testing.T, f *kindFixture) kindResult {
			w := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/clusters", nil))
			return f.result(w)
		}, kindResult{code: 401, kind: KindUnauthenticated, msg: "missing authorization header"}},
		{"wrong password", func(t *testing.T, f *kindFixture) kindResult {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/auth/login", bytes.NewReader([]byte(`{"email":"dev@x.com","password":"wrong"}`)))
			req.Header.Set("Content-Type", "application/json")
			f.srv.Handler().ServeHTTP(w, req)
			return f.result(w)
		}, kindResult{code: 401, kind: KindUnauthenticated, msg: "invalid credentials"}},
		{"admin required", func(t *testing.T, f *kindFixture) kindResult {
			req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
			req.Header.Set("Authorization", "Bearer "+f.token)
			w := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(w, req)
			return f.result(w)
		}, kindResult{code: 403, kind: KindDenied, msg: "only the kbridge admin account can do this: sign in as it (auth.admin_email) with its password"}},
		{"policy denial", func(t *testing.T, f *kindFixture) kindResult {
			return f.result(f.exec(bg, "prod", []string{"delete", "pods", "x"}))
		}, kindResult{code: 403, kind: KindDenied, auditState: AuditStatusDenied}},
		{"kubeargs refusal", func(t *testing.T, f *kindFixture) kindResult {
			return f.result(f.exec(bg, "prod", []string{"--server=x", "get", "pods"}))
		}, kindResult{code: 403, kind: KindRefused, msg: "flag --server is not allowed: kbridge manages the cluster connection",
			auditState: AuditStatusRefused}},
		{"unknown cluster", func(t *testing.T, f *kindFixture) kindResult {
			return f.result(f.exec(bg, "nope", []string{"get", "pods"}))
		}, kindResult{code: 404, kind: KindClusterUnavailable, msg: "cluster not found"}},
		{"disconnected connector", func(t *testing.T, f *kindFixture) kindResult {
			return f.result(f.exec(bg, "down", []string{"get", "pods"}))
		}, kindResult{code: 503, kind: KindClusterUnavailable, msg: "cluster connector is disconnected"}},
		{"connector timed out", func(t *testing.T, f *kindFixture) kindResult {
			f.answer(CommandResult{ExitCode: -1, TimedOut: true})
			return f.result(f.exec(bg, "prod", []string{"get", "pods"}))
		}, kindResult{code: 504, kind: KindTimeout, msg: "command timed out after 30s", auditState: AuditStatusTimeout}},
		{"control plane deadline", func(t *testing.T, f *kindFixture) kindResult {
			ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
			defer cancel()
			return f.result(f.exec(ctx, "prod", []string{"get", "pods"}))
		}, kindResult{code: 504, kind: KindTimeout, msg: "command execution timed out", auditState: AuditStatusTimeout}},
		{"every slot taken until the timeout", func(t *testing.T, f *kindFixture) kindResult {
			for i := 0; i < maxRunningPerConnector; i++ {
				_, _ = f.queue.Enqueue("a1", "prod", "", []string{"get", "pods"}, "", 300, nil)
			}
			f.queue.TakePending("a1")
			return f.result(f.execReq(bg, "prod", ExecRequest{Command: []string{"get", "pods"}, Timeout: 1}))
		}, kindResult{code: 504, kind: KindTimeout, msg: "the cluster is busy: it already runs 4 commands and none ended within 1s; try again shortly",
			auditState: AuditStatusTimeout}},
		{"window refused", func(t *testing.T, f *kindFixture) kindResult {
			f.answer(CommandResult{ExitCode: 1, RefusedReason: `namespace "kbridge" is reserved for the kbridge connector`})
			return f.result(f.exec(bg, "prod", []string{"get", "pods"}))
		}, kindResult{code: 403, kind: KindRefused, msg: `namespace "kbridge" is reserved for the kbridge connector`,
			auditState: AuditStatusRefused, auditMsg: `namespace "kbridge" is reserved for the kbridge connector`}},
		{"window refused one path, kubectl still succeeded", func(t *testing.T, f *kindFixture) kindResult {
			f.answer(CommandResult{ExitCode: 0, Stdout: []byte("ok"), RefusedReason: `namespace "kbridge" is reserved for the kbridge connector`})
			return f.result(f.exec(bg, "prod", []string{"get", "pods"}))
		}, kindResult{code: 200, auditState: AuditStatusSuccess}},
		{"connector gone mid-command", func(t *testing.T, f *kindFixture) kindResult {
			f.connectorGone(`cluster "prod": connector is disconnected`)
			return f.result(f.exec(bg, "prod", []string{"get", "pods"}))
		}, kindResult{code: 200, kind: KindClusterUnavailable, msg: `cluster "prod": connector is disconnected`}},
		{"ran and exited non-zero", func(t *testing.T, f *kindFixture) kindResult {
			f.answer(CommandResult{ExitCode: 1, Stderr: []byte("not found")})
			return f.result(f.exec(bg, "prod", []string{"get", "pods"}))
		}, kindResult{code: 200, auditState: AuditStatusFailed}},
		{"store failure", func(t *testing.T, f *kindFixture) kindResult {
			_ = f.store.Close()
			req := httptest.NewRequest("GET", "/api/v1/clusters", nil)
			req.Header.Set("Authorization", "Bearer "+f.token)
			w := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(w, req)
			return f.result(w)
		}, kindResult{code: 500, kind: KindUnavailable, msg: "internal error"}},
		{"stream ends in an error", func(t *testing.T, f *kindFixture) kindResult {
			return f.stream(t, "starting kubectl: boom")
		}, kindResult{code: 200, kind: KindUnavailable, msg: "starting kubectl: boom"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.run(t, newKindFixture(t))
			if tt.want.msg == "" {
				got.msg = ""
			}
			if tt.want.auditState == "" {
				got.auditState = ""
			}
			if tt.want.auditMsg == "" {
				got.auditMsg = ""
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
