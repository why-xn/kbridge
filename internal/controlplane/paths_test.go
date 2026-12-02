package controlplane

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/why-xn/kbridge/internal/auth"
)

// routeFixture is a control plane with one connected connector on cluster prod
// and a dev@x token, under policy.
type routeFixture struct {
	srv   *HTTPServer
	queue *CommandQueue
	sm    *SessionManager
	token string
}

func newRouteFixture(t *testing.T, policy string) routeFixture {
	t.Helper()
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)
	eng := &PolicyEngine{}
	eng.current.Store(mustParse(t, policy))
	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: []string{capImpersonation}})
	queue, sm := NewCommandQueue(), NewSessionManager(10)
	store := newTestStore(t)
	srv := NewHTTPServer(connectors, queue, NewAuthHandlers(store, jm, time.Hour), NewAdminHandlers(store, testPepper, nil), eng, nil, sm, jm)
	token, _ := jm.GenerateAccessToken(&auth.UserClaims{UserID: "u1", Email: "dev@x"})
	return routeFixture{srv, queue, sm, token}
}

// post sends body to path and returns the response; nothing must be routed when it is a 403.
func (f routeFixture) post(t *testing.T, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(w, req)
	return w
}

func (f routeFixture) routed() bool { return len(f.queue.commands) != 0 || len(f.sm.sessions) != 0 }

const teamAPods = `
default: dev
roles:
  - name: dev
    rules:
      - clusters: ["*"]
        namespaces: ["team-a"]
        resources: ["pods"]
        verbs: ["*"]
`

func execBody(stdin string, cmd ...string) []byte {
	b, _ := json.Marshal(ExecRequest{Command: cmd, Namespace: "team-a", Timeout: 1, Stdin: stdin})
	return b
}

func TestEveryPathUsesTheClassifier(t *testing.T) {
	cases := []struct {
		name, path, kind string
		body             []byte
	}{
		{"one-shot refused", "/api/v1/clusters/prod/exec", "refused", execBody("", "get", "pods", "--as=admin")},
		{"one-shot denied", "/api/v1/clusters/prod/exec", "denied", execBody("", "get", "pods", "-n", "kube-system")},
		{"one-shot unknown flag", "/api/v1/clusters/prod/exec", "refused", execBody("", "get", "pods", "--frob")},
		{"one-shot unknown verb", "/api/v1/clusters/prod/exec", "refused", execBody("", "gte", "pods")},
		{"one-shot port-forward", "/api/v1/clusters/prod/exec", "refused", execBody("", "port-forward", "--address", "0.0.0.0", "web", "9999:80")},
		{"stream refused", "/api/v1/clusters/prod/stream", "refused", execBody("", "logs", "-f", "web", "--token=x")},
		{"stream denied", "/api/v1/clusters/prod/stream", "denied", execBody("", "get", "secrets", "-w")},
		{"stream port-forward", "/api/v1/clusters/prod/stream", "refused", execBody("", "port-forward", "web", "80")},
		{"attach refused", "/api/v1/clusters/prod/exec/attach?pod=--as%3Dadmin&command=sh&namespace=team-a", "refused", nil},
		{"attach denied", "/api/v1/clusters/prod/exec/attach?pod=web&command=sh&namespace=kube-system", "denied", nil},
		{"port-forward refused", "/api/v1/clusters/prod/port-forward?pod=--kubeconfig%3D%2Fx&port=80&namespace=team-a", "refused", nil},
		{"port-forward denied", "/api/v1/clusters/prod/port-forward?pod=web&port=80&namespace=kube-system", "denied", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newRouteFixture(t, teamAPods)
			w := f.post(t, c.path, c.body)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"kind":"`+c.kind+`"`) || f.routed() {
				t.Errorf("got %d %s, want 403 %s and nothing routed", w.Code, strings.TrimSpace(w.Body.String()), c.kind)
			}
		})
	}
}

// The port-forward route runs the one verb the other routes refuse.
func TestPortForwardRoute_PassesTheCheck(t *testing.T) {
	f := newRouteFixture(t, teamAPods)
	w := f.post(t, "/api/v1/clusters/prod/port-forward?pod=web&port=80&namespace=team-a", nil)
	if w.Code == http.StatusForbidden {
		t.Errorf("got 403 %s, want the port-forward allowed", w.Body.String())
	}
}

const fullAccess = `
default: dev
roles:
  - name: dev
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["*"]
`

// runOneShot sends cmd to the one-shot route and completes it as the connector would.
func (f routeFixture) runOneShot(t *testing.T, result CommandResult, cmd ...string) *httptest.ResponseRecorder {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- f.post(t, "/api/v1/clusters/prod/exec", execBody("", cmd...)) }()
	for {
		select {
		case w := <-done:
			return w
		default:
		}
		if pending := f.queue.GetPendingForConnector("a1"); len(pending) > 0 {
			result.RequestID = pending[0].RequestID
			f.queue.Complete(pending[0].RequestID, &result)
			return <-done
		}
		time.Sleep(time.Millisecond)
	}
}

// kubectl's stderr comes back apart from its stdout, so -o json output parses.
func TestOneShot_KeepsStderrApart(t *testing.T) {
	f := newRouteFixture(t, fullAccess)
	w := f.runOneShot(t, CommandResult{Stdout: []byte(`{"items":[]}`), Stderr: []byte("Warning: v1 is deprecated\n")}, "get", "pods", "-o", "json")
	var resp ExecResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Output != `{"items":[]}` || resp.Stderr != "Warning: v1 is deprecated\n" {
		t.Errorf("got %d %s, want stdout and stderr apart", w.Code, w.Body.String())
	}
}
