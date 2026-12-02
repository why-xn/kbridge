package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const samplePolicy = `
default: viewer
roles:
  - name: admin
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["*"]
  - name: developer
    rules:
      - clusters: ["dev-*", "staging"]
        namespaces: ["*"]
        resources: ["pods", "deployments"]
        verbs: ["get", "list", "logs", "apply"]
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get", "list"]
bindings:
  - subject: alice@corp.com
    roles: ["admin"]
  - subject: "*@dev.corp.com"
    roles: ["developer"]
`

func mustParse(t *testing.T, data string) *Policy {
	t.Helper()
	p, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return p
}

func TestParsePolicy(t *testing.T) {
	p := mustParse(t, samplePolicy)
	if p.Default != "viewer" {
		t.Errorf("default = %q, want viewer", p.Default)
	}
	if len(p.Roles) != 3 || len(p.Bindings) != 2 {
		t.Fatalf("got %d roles, %d bindings", len(p.Roles), len(p.Bindings))
	}
}

func TestParsePolicy_RejectsUnknownRoleRefs(t *testing.T) {
	bad := `
roles:
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get"]
bindings:
  - subject: bob@corp.com
    roles: ["ghost"]
`
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected error for binding referencing unknown role")
	}
}

func TestParsePolicy_RejectsUnknownDefault(t *testing.T) {
	bad := `
default: nope
roles:
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get"]
`
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected error for unknown default role")
	}
}

func TestPolicy_Allows(t *testing.T) {
	p := mustParse(t, samplePolicy)

	tests := []struct {
		name    string
		subject string
		req     AccessRequest
		want    bool
	}{
		{"admin can delete anywhere", "alice@corp.com", AccessRequest{Cluster: "prod-1", Namespace: "kube-system", Resource: "pods", Verb: "delete"}, true},
		{"dev wildcard subject gets developer", "carol@dev.corp.com", AccessRequest{Cluster: "dev-2", Namespace: "default", Resource: "pods", Verb: "logs"}, true},
		{"developer denied on prod", "carol@dev.corp.com", AccessRequest{Cluster: "prod-1", Namespace: "default", Resource: "pods", Verb: "logs"}, false},
		{"developer denied delete verb", "carol@dev.corp.com", AccessRequest{Cluster: "dev-2", Namespace: "default", Resource: "pods", Verb: "delete"}, false},
		{"unbound user falls back to viewer (read allowed)", "stranger@x.com", AccessRequest{Cluster: "prod-1", Namespace: "default", Resource: "pods", Verb: "get"}, true},
		{"unbound user denied writes via viewer default", "stranger@x.com", AccessRequest{Cluster: "prod-1", Namespace: "default", Resource: "pods", Verb: "delete"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := p.allows(tt.subject, tt.req); got != tt.want {
				t.Errorf("allows(%q, %+v) = %v, want %v", tt.subject, tt.req, got, tt.want)
			}
		})
	}
}

func TestPolicy_RolesFor_DefaultOnlyWhenUnbound(t *testing.T) {
	p := mustParse(t, samplePolicy+`  - subject: dana@corp.com
    roles: ["viewer", "developer"]
`)
	tests := []struct {
		name    string
		subject string
		want    []string
	}{
		{"unbound user gets default", "stranger@x.com", []string{"viewer"}},
		{"bound user does not get default", "alice@corp.com", []string{"admin"}},
		{"bound user listing default keeps it", "dana@corp.com", []string{"viewer", "developer"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := p.rolesFor(tt.subject); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("rolesFor(%q) = %v, want %v", tt.subject, got, tt.want)
			}
		})
	}
}

func TestPolicy_NoDefault_UnboundDenied(t *testing.T) {
	noDefault := `
roles:
  - name: admin
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["*"]
bindings:
  - subject: alice@corp.com
    roles: ["admin"]
`
	p := mustParse(t, noDefault)
	if p.allows("nobody@x.com", AccessRequest{Cluster: "c", Namespace: "default", Resource: "pods", Verb: "get"}) {
		t.Error("expected deny for unbound user when no default role")
	}
}

func TestPolicyEngine_ReloadHotSwaps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rbac.yaml")
	// Start restrictive: viewer default only.
	restrictive := `
default: viewer
roles:
  - name: viewer
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["get"]
`
	if err := os.WriteFile(path, []byte(restrictive), 0o600); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngineFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	req := AccessRequest{Cluster: "prod", Namespace: "default", Resource: "pods", Verb: "delete"}
	if engine.Allows("u@x.com", req) {
		t.Fatal("delete should be denied under restrictive policy")
	}

	// Rewrite the file to grant admin to everyone, then reload.
	permissive := `
default: admin
roles:
  - name: admin
    rules:
      - clusters: ["*"]
        namespaces: ["*"]
        resources: ["*"]
        verbs: ["*"]
`
	if err := os.WriteFile(path, []byte(permissive), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := engine.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !engine.Allows("u@x.com", req) {
		t.Error("delete should be allowed after hot-reload to permissive policy")
	}
}

// TestWatch_ReloadsOnContentChangeWithoutEvent swaps the policy the way
// kubelet updates a ConfigMap mount: rbac.yaml -> ..data/rbac.yaml, and the
// ..data symlink is replaced by rename, so no event names rbac.yaml.
func TestWatch_ReloadsOnContentChangeWithoutEvent(t *testing.T) {
	defer func(d time.Duration) { policyPollInterval = d }(policyPollInterval)
	policyPollInterval = 50 * time.Millisecond

	dir := t.TempDir()
	writeVersion := func(name, policy string) {
		t.Helper()
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "rbac.yaml"), []byte(policy), 0o600); err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(dir, "..data_tmp")
		if err := os.Symlink(name, tmp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, "..data")); err != nil {
			t.Fatal(err)
		}
	}
	writeVersion("..v1", "default: viewer\nroles:\n  - name: viewer\n    rules: []\n")
	path := filepath.Join(dir, "rbac.yaml")
	if err := os.Symlink(filepath.Join("..data", "rbac.yaml"), path); err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngineFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	stop := make(chan struct{})
	defer close(stop)
	engine.Watch(stop)

	req := AccessRequest{Cluster: "c", Namespace: "n", Resource: "pods", Verb: "delete"}
	writeVersion("..v2", "default: admin\nroles:\n  - name: admin\n    rules:\n      - {clusters: [\"*\"], namespaces: [\"*\"], resources: [\"*\"], verbs: [\"*\"]}\n")
	deadline := time.Now().Add(15 * time.Second)
	for !engine.Allows("u@x.com", req) {
		if time.Now().After(deadline) {
			t.Fatal("policy not reloaded within 15s of the content changing")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func writePolicy(t *testing.T, path, doc string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestPolicyView checks the view repeats each shipped policy as written.
func TestPolicyView(t *testing.T) {
	docExample := extractYAML(t, "../../docs/rbac.md", "## Example")
	tests := []struct{ name, doc string }{
		{"default policy", readFile(t, "../../configs/rbac.yaml")},
		{"docs example", docExample},
		{"sample", samplePolicy},
		// matching canonicalises "deploy" and "po"; the view shows what the admin wrote
		{"short names", "default: r\nroles:\n  - name: r\n    rules:\n      - {clusters: [\"*\"], namespaces: [\"*\"], resources: [deploy, po, Widgets], verbs: [get]}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rbac.yaml")
			writePolicy(t, path, tt.doc)
			e, err := NewEngineFromFile(path)
			if err != nil {
				t.Fatal(err)
			}
			assertViewRoundTrips(t, e.View(), mustParse(t, tt.doc))
		})
	}
}

func assertViewRoundTrips(t *testing.T, v View, p *Policy) {
	t.Helper()
	if len(v.Version) != 8 || v.LoadedAt == nil || v.Default != p.Default || len(v.Roles) != len(p.Roles) {
		t.Fatalf("view %+v", v)
	}
	for i, r := range p.Roles {
		got := v.Roles[i]
		if got.Name != r.Name || !reflect.DeepEqual(got.Rules, orEmptyRules(r.Rules)) {
			t.Errorf("role %s rules %+v, want %+v", r.Name, got.Rules, r.Rules)
		}
		if len(got.ClusterAccess) != len(r.ClusterAccess) {
			t.Errorf("role %s cluster_access %+v", r.Name, got.ClusterAccess)
		}
		var subjects []string
		for _, b := range p.Bindings {
			if anyEqual(b.Roles, r.Name) {
				subjects = append(subjects, b.Subject)
			}
		}
		if len(got.Subjects) != len(subjects) || (len(subjects) > 0 && !reflect.DeepEqual(got.Subjects, subjects)) {
			t.Errorf("role %s subjects %v, want %v", r.Name, got.Subjects, subjects)
		}
	}
}

func orEmptyRules(r []Rule) []Rule {
	if r == nil {
		return []Rule{}
	}
	return r
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// extractYAML returns the first yaml block after heading in a Markdown file.
func extractYAML(t *testing.T, path, heading string) string {
	t.Helper()
	_, rest, ok := strings.Cut(readFile(t, path), heading+"\n")
	_, rest, ok2 := strings.Cut(rest, "```yaml\n")
	block, _, ok3 := strings.Cut(rest, "```")
	if !ok || !ok2 || !ok3 {
		t.Fatalf("no yaml block under %q in %s", heading, path)
	}
	return block
}

func TestPolicyView_Reload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rbac.yaml")
	writePolicy(t, path, samplePolicy)
	e, err := NewEngineFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	first := e.View()
	tests := []struct {
		name        string
		doc         string
		wantChanged bool
	}{
		{"reload that fails to parse keeps version and loaded_at", "roles: [", false},
		{"reload with unknown role keeps version and loaded_at", "default: nope\n", false},
		{"reload with new content changes version", strings.Replace(samplePolicy, "default: viewer", "default: admin", 1), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writePolicy(t, path, tt.doc)
			_ = e.Reload()
			v := e.View()
			if changed := v.Version != first.Version; changed != tt.wantChanged {
				t.Fatalf("version %s -> %s, want changed=%v", first.Version, v.Version, tt.wantChanged)
			}
			if !tt.wantChanged && !v.LoadedAt.Equal(*first.LoadedAt) {
				t.Errorf("loaded_at moved on a failed reload")
			}
		})
	}
}

func TestPolicyView_NoPolicy(t *testing.T) {
	var e *Engine
	v := e.View()
	if v.Version != "none" || v.LoadedAt != nil || v.Roles == nil || len(v.Roles) != 0 {
		t.Errorf("view without a policy %+v", v)
	}
}
