//go:build e2e
// +build e2e

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const (
	deployerRole    = "deployer"
	deployerBinding = "kbridge-deployer-edit"
	deployerApp     = "names-web"
)

// TestResourceNames runs, as a user whose role lists only deployments and pods,
// the spellings an AI agent types, the typed bypasses the policy must deny
// (also after --), and --raw, which is refused for everyone.
func TestResourceNames(t *testing.T) {
	u := createTokenUser(t, "deployer")
	bindDeployer(t, u.email)
	startDeployment(t)
	for _, args := range [][]string{
		{"get", "deploy"},
		{"rollout", "status", "deployment/" + deployerApp, "--timeout=60s"},
		{"get", "pods,deploy"},
	} {
		if stdout, stderr, code := u.as(t, u.token, append(args, "-n", devNamespace)...); code != 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
	// -n goes before --: after a real -- kubectl reads every word as a resource, not a flag
	for _, args := range [][]string{
		{"get", "pod/x", "secret/y", "-n", devNamespace},
		{"get", "pod/x", "-n", devNamespace, "--", "secret/y"},
	} {
		_, stderr, code := u.as(t, u.token, args...)
		assertFailure(t, stderr, code, 12, "denied")
		if !strings.Contains(stderr, "get secrets") {
			t.Errorf("%v: denial should name secrets: %s", args, stderr)
		}
	}
	_, stderr, code := u.as(t, u.token, "get", "--raw", "/api/v1/namespaces/"+devNamespace+"/secrets")
	assertFailure(t, stderr, code, 13, "refused")
	if !strings.Contains(stderr, "--raw") {
		t.Errorf("refusal should name --raw: %s", stderr)
	}
}

// bindDeployer adds a role allowing deployments and pods in e2e-dev to the
// watched policy, binds email to it alone, and waits for the connector.
func bindDeployer(t *testing.T, email string) {
	t.Helper()
	original, err := os.ReadFile(*rbacPolicyPath)
	if err != nil || !strings.Contains(string(original), "\nbindings:\n") {
		t.Fatalf("read policy %s: %v (set -rbac-policy)", *rbacPolicyPath, err)
	}
	t.Cleanup(func() { restorePolicy(t, original) })
	role := fmt.Sprintf(`  - name: %s
    rules:
      - clusters: ["*"]
        namespaces: [%q]
        resources: ["deployments", "pods"]
        verbs: ["*"]
    clusterAccess:
      - clusters: ["*"]
        clusterRole: edit
        namespaces: [%q]
`, deployerRole, devNamespace, devNamespace)
	policy := strings.Replace(string(original), "\nbindings:\n", "\n"+role+"bindings:\n", 1)
	writePolicy(t, policy+fmt.Sprintf("  - subject: %s\n    roles: [%q]\n", email, deployerRole))
	if !poll(syncWait, func() bool {
		return strings.Contains(bindingUsers(t, devNamespace, deployerBinding), "kbridge:"+email)
	}) {
		t.Fatalf("%s in %s does not list %s after %s", deployerBinding, devNamespace, email, syncWait)
	}
}

func startDeployment(t *testing.T) {
	t.Helper()
	kubectl := func(args ...string) {
		if out, err := exec.Command("kubectl", append([]string{"-n", devNamespace}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("kubectl %v: %v: %s", args, err, out)
		}
	}
	kubectl("delete", "deployment", deployerApp, "--ignore-not-found")
	kubectl("create", "deployment", deployerApp, "--image=busybox:1.36", "--", "sleep", "3600")
	t.Cleanup(func() {
		_ = exec.Command("kubectl", "delete", "deployment", deployerApp, "-n", devNamespace, "--wait=false").Run()
	})
	kubectl("rollout", "status", "deployment/"+deployerApp, "--timeout=90s")
}
