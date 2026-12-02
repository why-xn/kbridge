//go:build e2e
// +build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestManifestForwarded applies a two-document manifest through kb, which
// sends kbridge's own serialisation of the objects it checked, and checks that
// a manifest with a duplicate namespace key is refused before kubectl runs, at
// the file and line the user wrote.
func TestManifestForwarded(t *testing.T) {
	if _, _, code := runCLI(t, "clusters", "use", *clusterName); code != 0 {
		t.Fatal("failed to set cluster")
	}
	dir := t.TempDir()
	two := writeManifest(t, dir, "two.yaml", `# two config maps
apiVersion: v1
kind: ConfigMap
metadata: {name: kb-manifest-a, namespace: `+devNamespace+`}
data: {enabled: "yes", mode: "010"}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: kb-manifest-b, namespace: `+devNamespace+`}
data:
  script: |
    echo one
    echo two
`)
	t.Cleanup(func() {
		_ = exec.Command("kubectl", "delete", "configmap", "kb-manifest-a", "kb-manifest-b", "-n", devNamespace, "--ignore-not-found").Run()
	})
	if stdout, stderr, code := runCLI(t, "apply", "-f", two); code != 0 {
		t.Fatalf("apply: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	out, err := exec.Command("kubectl", "get", "configmap", "kb-manifest-a", "-n", devNamespace, "-o", "jsonpath={.data.enabled}/{.data.mode}").Output()
	if err != nil || string(out) != "yes/010" {
		t.Errorf("kb-manifest-a data = %q (err %v), want yes/010", out, err)
	}
	if err := exec.Command("kubectl", "get", "configmap", "kb-manifest-b", "-n", devNamespace).Run(); err != nil {
		t.Errorf("kb-manifest-b was not created: %v", err)
	}

	dup := writeManifest(t, dir, "dup.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: kb-manifest-dup, namespace: "+devNamespace+", namespace: kube-system}\n")
	stdout, stderr, code := runCLI(t, "apply", "-f", dup)
	if want := "the manifest in " + dup + `, line 3: the key "namespace" twice`; code != 13 || !strings.Contains(stdout+stderr, want) {
		t.Errorf("duplicate key: want exit 13 and %q, got %d: %s%s", want, code, stdout, stderr)
	}
}

func writeManifest(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
