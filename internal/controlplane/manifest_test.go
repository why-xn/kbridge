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
		{"concatenated JSON", `{"kind":"Secret","metadata":{"namespace":"dev"}}{"kind":"Secret","metadata":{"namespace":"prod"}}`, "cannot be read"},
		{"bad YAML after a good document", "kind: A\n---\nkind: [\n", "cannot be read"},
		{"JSON array", `[{"kind":"Secret","metadata":{"namespace":"prod"}}]`, "is not an object"},
		{"scalar root", "hello\n", "is not an object"},
		{"merge key at the root", "x: &b {metadata: {namespace: prod}}\n<<: *b\nkind: Secret\n", "merge key"},
		{"merge key in metadata", "kind: Secret\nmetadata: {<<: {namespace: prod}}\n", "merge key"},
		{"metadata alias", "x: &m {namespace: prod}\nkind: Secret\nmetadata: *m\n", "alias"},
		{"namespace alias", "x: &n prod\nkind: Secret\nmetadata: {namespace: *n}\n", "alias"},
		{"items alias", "x: &i [{kind: Secret}]\nkind: List\nitems: *i\n", "alias"},
		{"kind alias", "x: &k Secret\nkind: *k\n", "alias"},
		{"tagged namespace", "kind: Secret\nmetadata: {namespace: !!str prod}\n", "namespace"},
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
