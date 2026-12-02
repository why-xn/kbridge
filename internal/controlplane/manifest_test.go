package controlplane

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestManifestObjects_Refuses(t *testing.T) {
	tests := []struct{ name, stdin, want string }{
		{"duplicate namespace key", "kind: Secret\nmetadata: {name: s, namespace: dev, namespace: prod}\n", `key "namespace" twice`},
		{"duplicate key in JSON", `{"kind":"Secret","metadata":{"name":"s","namespace":"dev","namespace":"prod"}}`, `key "namespace" twice`},
		{"duplicate key in spec", "kind: X\nspec: {a: 1, a: 2}\n", `key "a" twice`},
		{"duplicate key on line 5", "kind: Secret\nmetadata:\n  name: s\n  namespace: a\n  namespace: b\n", `document 1: line 5: the key "namespace" twice`},
		{"line in the second document", "kind: A\n---\nkind: Secret\nmetadata:\n  namespace: a\n  namespace: b\n", `document 2: line 6: the key`},
		{"concatenated JSON", `{"kind":"Secret","metadata":{"namespace":"dev"}}{"kind":"Secret","metadata":{"namespace":"prod"}}`, "cannot be read"},
		{"escaped slash in YAML", "kind: Pod\nmetadata: {name: \"a\\/b\"}\n", `write the escape \/ as /`},
		{"bad YAML after a good document", "kind: A\n---\nkind: [\n", "cannot be read"},
		{"JSON array", `[{"kind":"Secret","metadata":{"namespace":"prod"}}]`, "is not an object"},
		{"scalar root", "hello\n", "is not an object"},
		{"merge key at the root", "x: &b {metadata: {namespace: prod}}\n<<: *b\nkind: Secret\n", "merge key"},
		{"merge key in metadata", "kind: Secret\nmetadata: {<<: {namespace: prod}}\n", "merge key"},
		{"metadata alias", "x: &m {namespace: prod}\nkind: Secret\nmetadata: *m\n", "alias"},
		{"namespace alias", "x: &n prod\nkind: Secret\nmetadata: {namespace: *n}\n", "alias"},
		{"items alias", "x: &i [{kind: Secret}]\nkind: List\nitems: *i\n", "alias"},
		{"kind alias", "x: &k Secret\nkind: *k\n", "alias"},
		{"tagged namespace", "kind: Secret\nmetadata: {namespace: !!str prod}\n", "explicit tag"},
		// a tagged key is decoded by kubectl's parser, so it could hide namespace, metadata or items
		{"binary namespace key", "kind: Secret\nmetadata: {name: prodsec, !!binary bmFtZXNwYWNl: prod}\n", "line 2: an explicit tag"},
		{"binary metadata key", "kind: Secret\n!!binary bWV0YWRhdGE=: {name: prodsec, namespace: prod}\n", "line 2: an explicit tag"},
		{"binary namespace key beside a plain one", "kind: Secret\nmetadata: {name: prodsec, namespace: dev, !!binary bmFtZXNwYWNl: prod}\n", "explicit tag"},
		{"binary items key", "kind: Secret\nmetadata: {name: x, namespace: dev}\n!!binary aXRlbXM=:\n- {kind: Secret, metadata: {name: p, namespace: prod}}\n", "line 3: an explicit tag"},
		{"tagged value in spec", "kind: Widget\nmetadata: {name: w}\nspec:\n  a: 1\n  b: !!int 2\n", "line 5: an explicit tag"},
		{"local tag", "kind: Widget\nspec: !thing {a: 1}\n", "explicit tag"},
		{"verbatim tag", "kind: Widget\nspec: {a: !<tag:yaml.org,2002:str> x}\n", "explicit tag"},
		{"tagged sequence", "kind: Widget\nspec: !!seq [a]\n", "explicit tag"},
		// the non-specific tag ! leaves no trace in yaml.v3, yet it makes kubectl read yes and 123 as strings
		{"non-specific tag", "kind: ConfigMap\ndata: {a: ! yes, b: ! 123}\n", "line 2: an explicit tag (!)"},
		{"non-specific tag after an anchor", "kind: ConfigMap\ndata:\n  a: &x ! yes\n", "line 3: an explicit tag (!)"},
		{"non-specific tag on a key", "kind: Secret\nmetadata:\n  ! namespace: prod\n", "line 3: an explicit tag (!)"},
		{"non-specific tag on a block scalar", "kind: ConfigMap\ndata:\n  a: ! |\n    x\n", "line 3: an explicit tag (!)"},
		{"non-specific tag after a BOM", "\xef\xbb\xbf! yes: 1\n", "line 1: an explicit tag (!)"},
		{"UTF-16", "\xff\xfek\x00i\x00n\x00d\x00", "UTF-16"},
		{"TAG directive", "%TAG !e! tag:example.com,2000:\n---\nkind: Widget\nmetadata: {name: w}\n", "%TAG"},
		{"number namespace", "kind: Secret\nmetadata: {namespace: 123}\n", "namespace"},
		{"YAML 1.1 bool namespace", "kind: Secret\nmetadata: {namespace: yes}\n", "namespace"},
		{"not a namespace name", "kind: Secret\nmetadata: {namespace: \"Prod/x\"}\n", "namespace"},
		{"metadata not a mapping", "kind: Secret\nmetadata: prod\n", "metadata"},
		{"items not a list", "kind: List\nitems: {a: b}\n", "items"},
		{"item not an object", "kind: List\nitems: [x]\n", "is not an object"},
		{"complex key", "kind: X\nspec: {[a]: b}\n", "key"},
		{"alias to another object", "kind: List\nitems:\n- &a {kind: ConfigMap, metadata: {name: a}}\n- {kind: ConfigMap, metadata: {name: b}, data: *a}\n", "outside"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := manifestObjects([]byte(tt.stdin))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestManifestObjects_Objects(t *testing.T) {
	tests := []struct {
		name, stdin string
		want        []string // each object's namespace
	}{
		{"one object", "kind: Secret\nmetadata: {name: s, namespace: prod}\n", []string{"prod"}},
		{"items on a non-List kind are the objects", "apiVersion: v1\nkind: Secret\nmetadata: {name: x, namespace: dev}\nitems:\n- {apiVersion: v1, kind: Secret, metadata: {name: prodsec, namespace: prod}}\n", []string{"prod"}},
		{"nested List", "kind: List\nitems:\n- kind: PodList\n  items:\n  - metadata: {namespace: b}\n- metadata: {name: c}\n", []string{"b", ""}},
		{"items: null", "kind: List\nitems: null\n", nil},
		{"empty documents", "---\n---\nkind: A\n---\n", []string{""}},
		{"only comments", "# nothing\n# here\n", nil},
		{"empty", "", nil},
		{"CRLF", "kind: Secret\r\nmetadata:\r\n  namespace: prod\r\n", []string{"prod"}},
		{"BOM", "\xef\xbb\xbfkind: Secret\nmetadata: {namespace: prod}\n", []string{"prod"}},
		{"end markers", "kind: A\nmetadata: {namespace: a}\n...\n---\nkind: B\n...\n", []string{"a", ""}},
		{"JSON object", `{"kind":"Secret","metadata":{"name":"s","namespace":"prod"}}`, []string{"prod"}},
		{"quoted namespace", "kind: Secret\nmetadata: {namespace: \"yes\"}\n", []string{"yes"}},
		{"empty namespace", "kind: Secret\nmetadata: {namespace: \"\"}\n", []string{""}},
		{"content starting with !", "kind: ConfigMap\nmetadata: {namespace: dev}\ndata:\n  a: \"!important\"\n  b: '!x'\n  c: |\n    !block\n  d: b!c\n  e: &x yes\n  f: *x\n  \"!k\": v\n  g: {h: \"!\", i: é}\n", []string{"dev"}},
		{"untagged plain scalars", "kind: Widget\nmetadata: {namespace: dev}\nspec: {a: 1, b: yes, c: 010, d: \"x\", e: ~, f: 2001-12-14}\n", []string{"dev"}},
		{"JSON with an escaped slash", `{"kind":"Pod","metadata":{"name":"a","namespace":"dev"},"spec":{"image":"repo\/app:1"}}`, []string{"dev"}},
		{"anchors inside spec", "kind: Deployment\nmetadata: {namespace: dev}\nspec:\n  a: &x {k: v}\n  b: *x\n  c: {<<: *x, z: 1}\n", []string{"dev"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs, err := manifestObjects([]byte(tt.stdin))
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			var got []string
			for _, o := range objs {
				got = append(got, objectNamespace(o))
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("namespaces = %q, want %q", got, tt.want)
			}
		})
	}
}

// Realistic manifests round-trip to the same objects: kubectl reads what was checked.
func TestForwardManifest_RoundTrips(t *testing.T) {
	tests := []struct{ name, stdin string }{
		{"deployment", `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web # the web tier
  namespace: dev
  labels: {app: web}
spec:
  replicas: 3
  selector:
    matchLabels: {app: web}
  template:
    metadata:
      labels: {app: web}
    spec:
      containers:
      - name: web
        image: "nginx:1.27"
        ports: [{containerPort: 80}]
        args: ["--port", "80"]
`},
		{"configmap scalars", `apiVersion: v1
kind: ConfigMap
metadata: {name: cfg, namespace: dev}
data:
  script: |
    #!/bin/sh
    echo "hi"
  folded: >
    one
    two
  yes: "yes"
  octal: "010"
  bare: yes
  big: 123456789012345678901234567890
`},
		{"secret", `apiVersion: v1
kind: Secret
metadata: {name: s, namespace: dev}
type: Opaque
data:
  password: aHVudGVyMg==
`},
		{"anchor in spec", `apiVersion: apps/v1
kind: Deployment
metadata: {name: a, namespace: dev}
spec:
  template:
    spec:
      containers:
      - &c {name: a, image: busybox, env: [{name: X, value: "1"}]}
      - {<<: *c, name: b}
`},
		{"list and JSON", `{"apiVersion":"v1","kind":"List","items":[{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"j","namespace":"dev"},"data":{"k":"v\u00e9"}}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := ExecRequest{Command: []string{"apply", "-f", "-"}, Stdin: tt.stdin}
			if err := forwardManifest(&req); err != nil {
				t.Fatalf("forwardManifest: %v", err)
			}
			if strings.Contains(req.Stdin, "#") && tt.name != "configmap scalars" {
				t.Errorf("comment forwarded:\n%s", req.Stdin)
			}
			if strings.Contains(req.Stdin, "!!merge") || strings.HasPrefix(req.Stdin, "{") {
				t.Errorf("forwarded form kubectl may read differently:\n%s", req.Stdin)
			}
			want, got := objectsJSON(t, tt.stdin, true), objectsJSON(t, req.Stdin, false)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("forwarded objects differ:\n got %s\nwant %s\nforwarded:\n%s", got, want, req.Stdin)
			}
		})
	}
}

func TestForwardManifest_KeepsScalarText(t *testing.T) {
	req := ExecRequest{Command: []string{"apply", "-f", "-"},
		Stdin: "kind: ConfigMap\nmetadata: {name: c}\ndata: {a: yes, b: \"010\", c: 010, d: 123456789012345678901234567890}\n"}
	if err := forwardManifest(&req); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a: yes", `b: "010"`, "c: 010", "d: 123456789012345678901234567890"} {
		if !strings.Contains(req.Stdin, s) {
			t.Errorf("forwarded manifest lacks %q:\n%s", s, req.Stdin)
		}
	}
}

func TestForwardManifest_OnlyWhenRead(t *testing.T) {
	const stdin = "kind: Secret\nmetadata: {namespace: prod} # x\n"
	for _, command := range [][]string{{"exec", "web", "-i", "--", "sh"}, {"get", "pods"}} {
		req := ExecRequest{Command: command, Stdin: stdin}
		if err := forwardManifest(&req); err != nil || req.Stdin != stdin {
			t.Errorf("%v: stdin changed to %q (err %v)", command, req.Stdin, err)
		}
	}
	req := ExecRequest{Command: []string{"apply", "-f", "-"}, Stdin: "metadata: {namespace: a, namespace: b}\n"}
	if err := forwardManifest(&req); err == nil {
		t.Error("a duplicate key was forwarded")
	}
	req = ExecRequest{Command: []string{"apply", "-f", "-"}}
	if err := forwardManifest(&req); err != nil || req.Stdin != "" {
		t.Errorf("empty stdin: %q, %v", req.Stdin, err)
	}
}

// objectsJSON decodes a manifest's objects to JSON, unpacking items when unpack
// is set, the way kubectl reads them.
func objectsJSON(t *testing.T, stdin string, unpack bool) []string {
	t.Helper()
	dec := yaml.NewDecoder(strings.NewReader(stdin))
	var out []string
	for {
		var v map[string]any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		objs := []any{v}
		if items, ok := v["items"].([]any); ok && unpack {
			objs = items
		}
		for _, o := range objs {
			var b bytes.Buffer
			if err := json.NewEncoder(&b).Encode(o); err != nil {
				t.Fatal(err)
			}
			out = append(out, b.String())
		}
	}
}

// A manifest of only comments forwards empty stdin, as empty stdin is today:
// kubectl itself then reports that no objects were passed.
func TestForwardManifest_NoObjects(t *testing.T) {
	req := ExecRequest{Command: []string{"apply", "-f", "-"}, Stdin: "# nothing here\n---\n"}
	if err := forwardManifest(&req); err != nil || req.Stdin != "" {
		t.Errorf("stdin %q, err %v; want empty", req.Stdin, err)
	}
}

// A large manifest (the request body limit still caps it) is read whole.
func TestForwardManifest_Large(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&b, "---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: c%d, namespace: dev}\ndata: {k: %q}\n", i, strings.Repeat("v", 50))
	}
	start := time.Now()
	objs, err := manifestObjects([]byte(b.String()))
	if err != nil || len(objs) != 5000 {
		t.Fatalf("%d objects, err %v", len(objs), err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("parsing took %s", took)
	}
}

// JSON's \/ escape (which yaml.v3 does not know) means /; an escaped backslash
// before a slash stays a backslash.
func TestForwardManifest_JSONEscapedSlash(t *testing.T) {
	in := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a","namespace":"dev"},"data":{"image":"repo\/app:1","path":"c:\\\/x","n":"\\"}}`
	req := ExecRequest{Command: []string{"apply", "-f", "-"}, Stdin: in}
	if err := forwardManifest(&req); err != nil {
		t.Fatalf("forwardManifest: %v", err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(in), &want); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := yaml.Unmarshal([]byte(req.Stdin), &got); err != nil {
		t.Fatalf("forwarded manifest: %v\n%s", err, req.Stdin)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v\nforwarded:\n%s", got, want, req.Stdin)
	}
}

func TestManifestObjects_TaggedFlag(t *testing.T) {
	var n yaml.Node
	if err := yaml.Unmarshal([]byte("a: 1\nb: !!int 1\n"), &n); err != nil {
		t.Fatal(err)
	}
	m := n.Content[0]
	if m.Content[1].Style&yaml.TaggedStyle != 0 || m.Content[3].Style&yaml.TaggedStyle == 0 {
		t.Errorf("TaggedStyle: plain %v, tagged %v", m.Content[1].Style, m.Content[3].Style)
	}
}

func TestAccessRequests_StdinManifests(t *testing.T) {
	const prod = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x, namespace: prod}\n"
	const list = "kind: List\nitems:\n- kind: Secret\n  metadata: {name: prodsec, namespace: prod}\n"
	tests := []struct {
		name    string
		command []string
		stdin   string
		want    []string // resource@namespace
	}{
		{"apply", []string{"apply", "-f", "-"}, prod, []string{"configmaps@prod"}},
		{"-f=-", []string{"apply", "-f=-"}, prod, []string{"configmaps@prod"}},
		{"-f-", []string{"apply", "-f-"}, prod, []string{"configmaps@prod"}},
		{"--filename -", []string{"apply", "--filename", "-"}, prod, []string{"configmaps@prod"}},
		{"--filename=-", []string{"apply", "--filename=-"}, prod, []string{"configmaps@prod"}},
		{"short cluster", []string{"apply", "-Rf", "-"}, prod, []string{"configmaps@prod"}},
		{"get reads the manifest's namespace", []string{"get", "-f", "-"}, prod, []string{"configmaps@prod"}},
		{"label", []string{"label", "-f", "-", "x=y"}, prod, []string{"configmaps@prod"}},
		{"diff", []string{"diff", "-f", "-"}, prod, []string{"configmaps@prod"}},
		{"unnamed keeps the flag namespace", []string{"describe", "-f", "-", "-n", "dev"}, "kind: Pod\nmetadata: {name: x}\n", []string{"pods@dev"}},
		{"named and unnamed", []string{"apply", "-f", "-", "-n", "dev"}, prod + "---\nkind: Pod\nmetadata: {name: y}\n", []string{"configmaps@prod", "pods@dev"}},
		{"no kind checks \"\"", []string{"apply", "-f", "-"}, "metadata: {name: y}\n", []string{"@default"}},
		{"cluster-scoped ignores its namespace", []string{"apply", "-f", "-", "-n", "dev"}, "kind: ClusterRole\nmetadata: {name: r, namespace: prod}\n", []string{"clusterroles@dev"}},
		{"a resource the command names is kept", []string{"expose", "-f", "-"}, prod, []string{"services@default", "configmaps@prod"}},
		{"duplicates collapse", []string{"apply", "-f", "-"}, prod + "---\n" + prod, []string{"configmaps@prod"}},
		{"empty manifest", []string{"apply", "-f", "-"}, "---\n", []string{"@default"}},
		{"no stdin", []string{"get", "pods", "-n", "dev"}, "", []string{"pods@dev"}},
		// kubectl ignores stdin unless the command reads it with -f -
		{"get ignores stdin", []string{"get", "secrets", "-n", "kube-system", "-o", "yaml"}, prod, []string{"secrets@kube-system"}},
		{"delete ignores stdin", []string{"delete", "secret", "x", "-n", "kube-system"}, prod, []string{"secrets@kube-system"}},
		{"exec ignores stdin", []string{"exec", "web", "-n", "kube-system", "-i", "--", "sh"}, prod, []string{"pods@kube-system"}},
		{"-f after a real -- is no flag", []string{"get", "pods", "-n", "kube-system", "--", "-f", "-"}, prod, []string{"pods@kube-system"}},
		{"exec -f - after --", []string{"exec", "web", "-n", "kube-system", "-i", "--", "kubectl", "apply", "-f", "-"}, prod, []string{"pods@kube-system"}},
		{"-f taken as -l's value", []string{"get", "secrets", "-n", "kube-system", "-l", "-f", "-"}, prod, []string{"secrets@kube-system"}},
		{"logs -f is follow", []string{"logs", "-f", "-", "-n", "kube-system"}, prod, []string{"pods@kube-system"}},
		// a List's items, at any depth and whatever the kind holding them, are the objects
		{"get a List", []string{"get", "-f", "-"}, list, []string{"secrets@prod"}},
		{"nested List", []string{"apply", "-f", "-"}, "kind: List\nitems:\n- kind: PodList\n  items:\n  - {kind: Pod, metadata: {namespace: b}}\n", []string{"pods@b"}},
		{"items on a Secret", []string{"delete", "-f", "-"}, "kind: Secret\nmetadata: {name: x, namespace: dev}\nitems:\n- {kind: Secret, metadata: {name: prodsec, namespace: prod}}\n", []string{"secrets@prod"}},
		// a manifest checkCommand refuses checks every namespace
		{"duplicate namespace key", []string{"delete", "-f", "-"}, "kind: Secret\nmetadata: {name: s, namespace: dev, namespace: prod}\n", []string{"@default", "@*"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, r := range accessRequests("c1", ExecRequest{Command: tt.command, Stdin: tt.stdin}) {
				got = append(got, r.Resource+"@"+r.Namespace)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("checks = %q, want %q", got, tt.want)
			}
		})
	}
}
