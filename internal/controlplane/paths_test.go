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
	connectors.Register(&ConnectorInfo{ID: "a1", ClusterName: "prod", Capabilities: []string{capImpersonation}, ProtectedNamespaces: []string{"kbridge"}})
	queue, sm := NewCommandQueue(), NewSessionManager(10)
	store := newTestStore(t)
	srv := NewHTTPServer(connectors, queue, NewAuthHandlers(store, jm, time.Hour), NewAdminHandlers(store, testPepper, nil), eng, nil, sm, jm)
	token, _ := mintSession(t, store, jm, &auth.UserClaims{UserID: "u1", Email: "dev@x"})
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
		{"one-shot attach", "/api/v1/clusters/prod/exec", "refused", execBody("", "attach", "web")},
		{"stream attach", "/api/v1/clusters/prod/stream", "refused", execBody("", "attach", "-i", "web")},
		{"interactive attach denied", "/api/v1/clusters/prod/exec/attach?pod=web&verb=attach&namespace=kube-system", "denied", nil},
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

// The interactive route runs attach, which the other routes refuse, and only exec or attach.
func TestInteractiveRoute_Verbs(t *testing.T) {
	cases := []struct {
		name, query string
		want        int
	}{
		{"attach passes the check", "pod=web&verb=attach", http.StatusServiceUnavailable}, // no connector stream in the fixture
		{"exec passes the check", "pod=web&command=sh", http.StatusServiceUnavailable},
		{"attach takes no command", "pod=web&verb=attach&command=sh", http.StatusBadRequest},
		{"unknown verb", "pod=web&verb=port-forward&command=sh", http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newRouteFixture(t, teamAPods)
			w := f.post(t, "/api/v1/clusters/prod/exec/attach?namespace=team-a&"+c.query, nil)
			if w.Code != c.want {
				t.Errorf("got %d %s, want %d", w.Code, w.Body.String(), c.want)
			}
		})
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

// runOneShot sends body to the one-shot route and completes it as the connector would.
func (f routeFixture) runOneShot(t *testing.T, result CommandResult, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- f.post(t, "/api/v1/clusters/prod/exec", body) }()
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
	w := f.runOneShot(t, CommandResult{Stdout: []byte(`{"items":[]}`), Stderr: []byte("Warning: v1 is deprecated\n")}, execBody("", "get", "pods", "-o", "json"))
	var resp ExecResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Output != `{"items":[]}` || resp.Stderr != "Warning: v1 is deprecated\n" {
		t.Errorf("got %d %s, want stdout and stderr apart", w.Code, w.Body.String())
	}
}

const teamAWorkloads = `
default: dev
roles:
  - name: dev
    rules:
      - clusters: ["*"]
        namespaces: ["team-a"]
        resources: ["pods", "deployments", "configmaps", "widgets", "gadgets.example.com"]
        verbs: ["*"]
`

const (
	deployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web, namespace: team-a}\n"
	secret     = "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: team-a}\n"
	roleList   = "apiVersion: v1\nkind: List\nitems:\n- apiVersion: rbac.authorization.k8s.io/v1\n  kind: Role\n  metadata: {name: r, namespace: team-a}\n"
	widget     = "apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w}\n"
	gadget     = "apiVersion: example.com/v1\nkind: Gadget\nmetadata: {name: g}\n"
	gizmo      = "apiVersion: example.com/v1\nkind: Gizmo\nmetadata: {name: z}\n"
	namespace  = "apiVersion: v1\nkind: Namespace\nmetadata: {name: team-b, namespace: team-a}\n"
	noun       = "apiVersion: example.com/v1\nkind: Policy\nmetadata: {name: p}\n"
)

// Every object of a manifest is checked as the command's verb, its resource and
// its namespace; one object the role does not cover refuses the whole manifest.
func TestManifest_EveryObjectIsChecked(t *testing.T) {
	const nothing = "nothing was applied: remove these objects from the manifest, or ask a kbridge admin to extend your role"
	// The refusal says what did not happen in the verb's own words; a read changes nothing.
	tails := map[string]string{
		"apply":  nothing,
		"delete": "; nothing was deleted: remove these objects from the manifest, or ask a kbridge admin to extend your role",
		"get":    `in namespace "team-a"; remove these objects from the manifest, or ask a kbridge admin to extend your role`,
		"diff":   `in namespace "team-a"; remove these objects from the manifest, or ask a kbridge admin to extend your role`,
	}
	tests := []struct {
		name, policy, stdin string
		cmd                 []string
		denied              string // "" when allowed
	}{
		{"a deployment", teamAWorkloads, deployment, []string{"apply", "-f", "-"}, ""},
		{"deployment and secret", teamAWorkloads, deployment + "---\n" + secret, []string{"apply", "-f", "-"},
			`apply secrets in namespace "team-a"; ` + nothing},
		{"every uncovered object is named", teamAWorkloads, secret + "---\n" + deployment + "---\n" + roleList, []string{"apply", "-f", "-"},
			`apply secrets in namespace "team-a", apply roles in namespace "team-a"; ` + nothing},
		// kb edit fetches with get and applies with apply -f -: a role with both verbs on the kind may edit it
		{"kb edit's fetch", getApplyConfigmaps, "", []string{"get", "configmap/c", "-o", "yaml", "-n", "team-a"}, ""},
		{"kb edit's apply", getApplyConfigmaps, "kind: ConfigMap\nmetadata: {name: c, namespace: team-a}\n", []string{"apply", "-f", "-"}, ""},
		{"a List holding a Role", teamAWorkloads, roleList, []string{"apply", "-f", "-"}, `apply roles in namespace "team-a"`},
		{"a custom kind the role lists", teamAWorkloads, widget, []string{"apply", "-f", "-"}, ""},
		{"a custom kind the role lists with its group", teamAWorkloads, gadget, []string{"apply", "-f", "-"}, ""},
		{"a custom kind the role does not list", teamAWorkloads, gizmo, []string{"apply", "-f", "-"}, `apply gizmos in namespace "team-a"`},
		{"a y-plural custom kind", teamAWorkloads, noun, []string{"apply", "-f", "-"}, `apply policies in namespace "team-a"`},
		{"a Namespace", teamAWorkloads, namespace, []string{"apply", "-f", "-"}, `apply namespaces in namespace "team-a"`},
		{"full access", fullAccess, deployment + "---\n" + secret + "---\n" + roleList + "---\n" + namespace, []string{"apply", "-f", "-"}, ""},
		{"delete uses its own verb", deleteOnlyConfigmaps, deployment, []string{"delete", "-f", "-"}, `delete deployments in namespace "team-a"`},
		{"get uses its own verb", deleteOnlyConfigmaps, "kind: ConfigMap\nmetadata: {name: c, namespace: team-a}\n", []string{"get", "-f", "-"}, `get configmaps in namespace "team-a"`},
		{"diff uses its own verb", deleteOnlyConfigmaps, "kind: ConfigMap\nmetadata: {name: c, namespace: team-a}\n", []string{"diff", "-f", "-"}, `diff configmaps in namespace "team-a"`},
		{"delete of a covered kind", deleteOnlyConfigmaps, "kind: ConfigMap\nmetadata: {name: c, namespace: team-a}\n", []string{"delete", "-f", "-"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRouteFixture(t, tt.policy)
			if tt.denied == "" {
				w := f.runOneShot(t, CommandResult{}, execBody(tt.stdin, tt.cmd...))
				if w.Code != http.StatusOK {
					t.Fatalf("got %d %s, want it allowed", w.Code, w.Body.String())
				}
				return
			}
			w := f.post(t, "/api/v1/clusters/prod/exec", execBody(tt.stdin, tt.cmd...))
			var got struct{ Error, Kind string }
			_ = json.Unmarshal(w.Body.Bytes(), &got)
			if w.Code != http.StatusForbidden || got.Kind != "denied" || !strings.Contains(got.Error, tt.denied) ||
				!strings.HasSuffix(got.Error, tails[tt.cmd[0]]) || f.routed() {
				t.Errorf("got %d %s, want 403 denied naming %q and nothing queued", w.Code, w.Body.String(), tt.denied)
			}
		})
	}
}

const deleteOnlyConfigmaps = `
default: dev
roles:
  - name: dev
    rules:
      - clusters: ["*"]
        namespaces: ["team-a"]
        resources: ["configmaps"]
        verbs: ["delete"]
`

const getApplyConfigmaps = `
default: dev
roles:
  - name: dev
    rules:
      - clusters: ["*"]
        namespaces: ["team-a"]
        resources: ["configmaps"]
        verbs: ["get", "apply"]
`

// No role unblocks a namespace the connector refuses, so it is refused for
// everyone (exit 13) before the policy, which would send the user to an admin.
func TestReservedNamespace_IsRefusedBeforePolicy(t *testing.T) {
	const reserved = `namespace "kbridge" is reserved for the kbridge connector`
	cases := []struct {
		name, policy, path string
		body               []byte
	}{
		{"one-shot, no role there", teamAPods, "/api/v1/clusters/prod/exec", execBody("", "delete", "pod", "x", "-n", "kbridge")},
		{"one-shot, full access", fullAccess, "/api/v1/clusters/prod/exec", execBody("", "get", "secrets", "-n", "kbridge")},
		{"stream", teamAPods, "/api/v1/clusters/prod/stream", execBody("", "logs", "-f", "web", "-n", "kbridge")},
		{"port-forward", teamAPods, "/api/v1/clusters/prod/port-forward?pod=web&port=80&namespace=kbridge", nil},
		{"attach", teamAPods, "/api/v1/clusters/prod/exec/attach?pod=web&command=sh&namespace=kbridge", nil},
		{"a manifest object", fullAccess, "/api/v1/clusters/prod/exec", execBody("kind: Secret\nmetadata: {name: s, namespace: kbridge}\n", "apply", "-f", "-")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newRouteFixture(t, c.policy)
			w := f.post(t, c.path, c.body)
			var got struct{ Error, Kind string }
			_ = json.Unmarshal(w.Body.Bytes(), &got)
			if w.Code != http.StatusForbidden || got.Kind != "refused" || got.Error != reserved || f.routed() {
				t.Errorf("got %d %s, want 403 refused %q and nothing routed", w.Code, w.Body.String(), reserved)
			}
		})
	}
}

// A one-shot command whose client went away is cancelled on the connector, so
// its kubectl stops and the cluster's other commands do not wait behind it.
func TestOneShot_ClientGoneCancelsOnConnector(t *testing.T) {
	f := newRouteFixture(t, teamAPods)
	sender := &fakeSender{}
	f.sm.RegisterConnectorStream("a1", sender)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/clusters/prod/exec", bytes.NewReader(execBody("", "get", "pods")))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	done := make(chan struct{})
	go func() { f.srv.Handler().ServeHTTP(httptest.NewRecorder(), req); close(done) }()
	var id string
	for id == "" {
		if pending := f.queue.GetPendingForConnector("a1"); len(pending) > 0 {
			id = pending[0].RequestID
		}
		time.Sleep(time.Millisecond)
	}
	f.queue.MarkRunning(id)
	cancel()
	<-done
	for _, m := range sender.sentMessages() {
		if m.GetCancel().GetSessionId() == id {
			return
		}
	}
	t.Errorf("sent %v, want a cancel for command %s", sender.sentMessages(), id)
}

const otherClusterOnly = `
default: dev
roles:
  - name: dev
    rules:
      - clusters: ["staging"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["*"]
`

const viewerOnly = `
default: viewer
roles:
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get", "list", "watch", "describe", "logs", "auth"]
  - name: rbac-writer
    rules:
      - clusters: ["*"]
        namespaces: ["team-a"]
        resources: ["roles"]
        verbs: ["apply"]
bindings:
  - subject: writer@x
    roles: ["rbac-writer"]
`

// Orientation commands name no object and reveal nothing a role protects: any
// access to the cluster admits them, in any namespace; none does not.
func TestOrientationCommands(t *testing.T) {
	commands := [][]string{{"version"}, {"api-resources"}, {"api-versions"}, {"explain", "deploy.spec"},
		{"auth", "can-i", "get", "pods"}, {"auth", "whoami"}, {"version", "-n", "kube-system"}}
	for _, cmd := range commands {
		t.Run(strings.Join(cmd, " "), func(t *testing.T) {
			if w := newRouteFixture(t, teamAPods).runOneShot(t, CommandResult{}, execBody("", cmd...)); w.Code != http.StatusOK {
				t.Errorf("role on team-a only: got %d %s, want it run", w.Code, w.Body.String())
			}
			w := newRouteFixture(t, otherClusterOnly).runOneShot(t, CommandResult{}, execBody("", cmd...))
			if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "in namespace") || !strings.Contains(w.Body.String(), `no access to cluster \"prod\"`) {
				t.Errorf("no role on prod: got %d %s, want 403 saying there is no access to the cluster", w.Code, w.Body.String())
			}
		})
	}
}

// auth reconcile writes RBAC: it is checked as apply on its manifest's objects,
// so the default viewer's auth verb does not admit it.
func TestAuthReconcileIsApply(t *testing.T) {
	role := "kind: Role\napiVersion: rbac.authorization.k8s.io/v1\nmetadata: {name: r, namespace: team-a}\n"
	f := newRouteFixture(t, viewerOnly)
	w := f.runOneShot(t, CommandResult{}, execBody(role, "auth", "reconcile", "-f", "-"))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `apply roles in namespace \"team-a\"`) {
		t.Errorf("viewer: got %d %s, want 403 naming apply roles", w.Code, w.Body.String())
	}
	writer := newRouteFixture(t, strings.ReplaceAll(viewerOnly, "writer@x", "dev@x"))
	if w := writer.runOneShot(t, CommandResult{}, execBody(role, "auth", "reconcile", "-f", "-")); w.Code != http.StatusOK {
		t.Errorf("role that may apply roles: got %d %s, want it run", w.Code, w.Body.String())
	}
}

// A group-qualified name the role does not list as written points at the plain
// name the role allows.
func TestDottedNameDenialHintsPlainName(t *testing.T) {
	w := newRouteFixture(t, teamAPods).runOneShot(t, CommandResult{}, execBody("", "get", "pods.v1.", "-n", "team-a"))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `try \"pods\"`) {
		t.Errorf("got %d %s, want 403 suggesting pods", w.Code, w.Body.String())
	}
	w = newRouteFixture(t, teamAPods).runOneShot(t, CommandResult{}, execBody("", "get", "deployments.apps", "-n", "team-a"))
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "try") {
		t.Errorf("got %d %s, want 403 with no hint: the plain name is not allowed either", w.Code, w.Body.String())
	}
}

// Output that is not UTF-8 survives the JSON response byte for byte, in
// output_bytes; output keeps the text an older kb reads.
func TestOneShot_BinaryOutput(t *testing.T) {
	raw := []byte{0x00, 0xff, 0xfe, 'a', 0x9b, '\n'}
	w := newRouteFixture(t, teamAPods).runOneShot(t, CommandResult{Stdout: raw}, execBody("", "exec", "web", "--", "cat", "f"))
	var got ExecResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !bytes.Equal(got.OutputBytes, raw) || got.Output == "" {
		t.Errorf("got %s, want output_bytes holding the raw bytes and output the text", w.Body.String())
	}
	w = newRouteFixture(t, teamAPods).runOneShot(t, CommandResult{Stdout: []byte("text\n")}, execBody("", "get", "pods"))
	if strings.Contains(w.Body.String(), "output_bytes") {
		t.Errorf("got %s, want no output_bytes for text", w.Body.String())
	}
}
