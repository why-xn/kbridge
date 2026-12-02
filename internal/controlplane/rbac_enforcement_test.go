package controlplane

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/why-xn/kbridge/internal/auth"
)

// newRBACTestServer builds an HTTP server enforcing the given policy, with one
// connected connector for cluster "prod".
func newRBACTestServer(t *testing.T, policyYAML string) (*HTTPServer, *auth.JWTManager) {
	t.Helper()
	store := newTestStore(t)
	jm := auth.NewJWTManager("test-secret-at-least-32-chars!!", time.Hour)

	eng := &PolicyEngine{}
	eng.current.Store(mustParse(t, policyYAML))

	connectors := NewConnectorStore()
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: []string{capImpersonation}})

	srv := NewHTTPServer(connectors, NewCommandQueue(),
		NewAuthHandlers(store, jm, time.Hour), NewAdminHandlers(store, testPepper, nil), eng, nil, nil, jm)
	return srv, jm
}

func execRequest(t *testing.T, srv *HTTPServer, token string, command []string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(ExecRequest{Command: command})
	req, _ := http.NewRequest("POST", "/api/v1/clusters/prod/exec", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func TestExecHandler_RBACDeniesUnpermittedCommand(t *testing.T) {
	// viewer default: read-only on everything.
	srv, jm := newRBACTestServer(t, `
default: viewer
roles:
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get", "list"]
`)
	token, err := mintSession(t, srv.adminHandlers.store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	if err != nil {
		t.Fatalf("token: %v", err)
	}

	// "delete" is not in the viewer verb set -> must be rejected with 403,
	// before the command is ever routed to the connector.
	w := execRequest(t, srv, token, []string{"delete", "pods", "web-1"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("want 403 for denied command, got %d: %s", w.Code, w.Body.String())
	}
}

func TestExecHandler_RBACRequiresAuthClaims(t *testing.T) {
	srv, _ := newRBACTestServer(t, `
default: viewer
roles:
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get"]
`)
	// No token -> the auth middleware on /api/v1 rejects with 401 before the
	// handler runs.
	w := execRequest(t, srv, "", []string{"get", "pods"})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without token, got %d: %s", w.Code, w.Body.String())
	}
}

func TestExecHandler_RBACChecksNamespaceBeforeTerminator(t *testing.T) {
	srv, jm := newRBACTestServer(t, `
roles:
  - name: team-a
    rules:
      - clusters: ["*"]
        namespaces: ["team-a"]
        resources: ["*"]
        verbs: ["*"]
bindings:
  - subject: dev@x.com
    roles: ["team-a"]
`)
	token, err := mintSession(t, srv.adminHandlers.store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	// kubectl execs in kube-system; the -n after "--" belongs to grep.
	w := execRequest(t, srv, token, []string{"exec", "pod", "-n", "kube-system", "--", "grep", "-n", "team-a", "/x"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("want 403 for exec in kube-system, got %d: %s", w.Code, w.Body.String())
	}
}

// A command that names several objects is allowed only if every one is.
func TestExecHandler_RBACChecksEveryResource(t *testing.T) {
	srv, jm := newRBACTestServer(t, `
roles:
  - name: pods-only
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["pod"]
        verbs: ["get"]
bindings:
  - subject: dev@x.com
    roles: ["pods-only"]
`)
	token, err := mintSession(t, srv.adminHandlers.store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	for _, command := range [][]string{{"get", "pod/a", "secret/b"}, {"get", "pod/a", "--", "secret/b"}} {
		w := execRequest(t, srv, token, command)
		if w.Code != http.StatusForbidden || !bytes.Contains(w.Body.Bytes(), []byte("get secret")) {
			t.Errorf("%v: want 403 naming secret, got %d: %s", command, w.Code, w.Body.String())
		}
	}
}

// Stdin a command does not read must not move the namespace the policy checks.
func TestExecHandler_RBACIgnoresUnreadStdin(t *testing.T) {
	srv, jm := newRBACTestServer(t, `
roles:
  - name: prod
    rules:
      - clusters: ["*"]
        namespaces: ["prod"]
        resources: ["*"]
        verbs: ["*"]
bindings:
  - subject: dev@x.com
    roles: ["prod"]
`)
	token, err := mintSession(t, srv.adminHandlers.store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	stdin := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x, namespace: prod}\n"
	for _, command := range [][]string{
		{"get", "secrets", "-n", "kube-system", "-o", "yaml"},
		{"delete", "secret", "x", "-n", "kube-system"},
		{"exec", "web", "-n", "kube-system", "-i", "--", "sh"},
	} {
		body, _ := json.Marshal(ExecRequest{Command: command, Stdin: stdin})
		req, _ := http.NewRequest("POST", "/api/v1/clusters/prod/exec", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%v with stdin: want 403, got %d: %s", command, w.Code, w.Body.String())
		}
	}
}

// The manifest kubectl reads is the one kbridge checked: what it cannot read
// the same way is refused, and items on any kind are the objects.
func TestExecHandler_ManifestOnStdin(t *testing.T) {
	srv, jm := newRBACTestServer(t, `
roles:
  - name: dev
    rules:
      - clusters: ["*"]
        namespaces: ["dev"]
        resources: ["*"]
        verbs: ["*"]
bindings:
  - subject: dev@x.com
    roles: ["dev"]
`)
	token, err := mintSession(t, srv.adminHandlers.store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x.com"})
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	command := []string{"delete", "--dry-run=server", "-f", "-"}
	tests := []struct{ name, stdin, kind string }{
		{"items on a Secret", "apiVersion: v1\nkind: Secret\nmetadata: {name: x, namespace: dev}\nitems:\n- {apiVersion: v1, kind: Secret, metadata: {name: prodsec, namespace: prod}}\n", KindDenied},
		{"duplicate namespace key", "apiVersion: v1\nkind: Secret\nmetadata: {name: prodsec, namespace: dev, namespace: prod}\n", KindRefused},
		{"concatenated JSON", `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db2","namespace":"dev"}}{"apiVersion":"v1","kind":"Secret","metadata":{"name":"prodsec","namespace":"prod"}}`, KindRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := json.Marshal(ExecRequest{Command: command, Stdin: tt.stdin})
			req, _ := http.NewRequest("POST", "/api/v1/clusters/prod/exec", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)
			var resp struct{ Kind string }
			_ = json.Unmarshal(w.Body.Bytes(), &resp)
			if w.Code != http.StatusForbidden || resp.Kind != tt.kind {
				t.Errorf("want 403 %s, got %d: %s", tt.kind, w.Code, w.Body.String())
			}
		})
	}
}
