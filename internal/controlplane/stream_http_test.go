package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/auth"
)

func TestHandleStreamCommand_StreamsOutput(t *testing.T) {
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	sm := NewSessionManager(10)
	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: []string{capImpersonation}})
	snd := &fakeSender{}
	sm.RegisterConnectorStream("a1", snd)

	srv := NewHTTPServer(connectors, NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), nil, NewAuditRecorder(store), sm, jm)

	token, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	body, _ := json.Marshal(ExecRequest{Command: []string{"logs", "-f", "web"}})
	req, _ := http.NewRequest("POST", "/api/v1/clusters/prod/stream", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	// Drive output via Route once the handler has sent StartStream to the connector.
	// Poll the fakeSender under its lock rather than sleeping a fixed interval.
	go func() {
		var sid string
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if start := snd.lastStart(); start != nil {
				sid = start.GetSessionId()
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if sid == "" {
			return // handler never sent StartStream; let the HTTP request time out naturally
		}
		sm.Route(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Output{
			Output: &connectorpb.StreamOutput{
				SessionId: sid,
				Type:      connectorpb.OutputType_OUTPUT_TYPE_STDOUT,
				Data:      []byte("line-1\n"),
			},
		}})
		sm.Route(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Exit{
			Exit: &connectorpb.StreamExit{SessionId: sid, ExitCode: 0},
		}})
	}()

	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("line-1")) {
		t.Errorf("expected streamed output, got %q", w.Body.String())
	}
}

func TestHandleStreamCommand_NoConnectorStream(t *testing.T) {
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: []string{capImpersonation}}) // connected but no OpenStream
	srv := NewHTTPServer(connectors, NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), nil, NewAuditRecorder(store), NewSessionManager(10), jm)

	token, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	body, _ := json.Marshal(ExecRequest{Command: []string{"logs", "-f", "web"}})
	req, _ := http.NewRequest("POST", "/api/v1/clusters/prod/stream", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", w.Code)
	}
}

// newPolicyStreamServer serves /stream with sessions and a role on namespace dev.
func newPolicyStreamServer(t *testing.T) (*HTTPServer, string) {
	t.Helper()
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	sm := NewSessionManager(10)
	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: []string{capImpersonation}})
	sm.RegisterConnectorStream("a1", &fakeSender{})
	eng := &PolicyEngine{}
	eng.current.Store(mustParse(t, "roles:\n  - name: dev\n    rules:\n      - {clusters: [\"*\"], namespaces: [dev], resources: [\"*\"], verbs: [\"*\"]}\nbindings:\n  - {subject: dev@x.com, roles: [dev]}\n"))
	srv := NewHTTPServer(connectors, NewCommandQueue(), NewAuthHandlers(store, jm, time.Hour),
		NewAdminHandlers(store, testPepper, nil), eng, NewAuditRecorder(store), sm, jm)
	token, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	return srv, token
}

func postStream(t *testing.T, srv *HTTPServer, token string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", "/api/v1/clusters/prod/stream", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

// A stream gives kubectl no stdin, so stdin must not shape its check.
func TestHandleStreamCommand_StdinDoesNotMoveTheCheck(t *testing.T) {
	srv, token := newPolicyStreamServer(t)
	body, _ := json.Marshal(ExecRequest{Command: []string{"get", "-f", "-", "-w"}, Stdin: "kind: Secret\nmetadata: {name: s, namespace: dev}\n"})
	if w := postStream(t, srv, token, body); w.Code != http.StatusForbidden || !bytes.Contains(w.Body.Bytes(), []byte(`namespace \"default\"`)) {
		t.Errorf("want 403 checked in default, got %d: %s", w.Code, w.Body.String())
	}
}

func TestHandleStreamCommand_BodyLimit(t *testing.T) {
	srv, token := newPolicyStreamServer(t)
	body, _ := json.Marshal(ExecRequest{Command: []string{"logs", "-f", "web", "-n", "dev"}, Stdin: strings.Repeat("x", 2<<20)})
	if w := postStream(t, srv, token, body); w.Code != http.StatusBadRequest || !bytes.Contains(w.Body.Bytes(), []byte("too large")) {
		t.Errorf("want 400 too large, got %d: %s", w.Code, w.Body.String())
	}
}
