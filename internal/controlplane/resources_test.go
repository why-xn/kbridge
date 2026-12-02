package controlplane

import (
	"reflect"
	"strings"
	"testing"
)

func TestCanonicalResource_EveryEntryRoundTrips(t *testing.T) {
	for plural, aliases := range builtinResources {
		for _, spelling := range append([]string{plural}, aliases...) {
			for _, s := range []string{spelling, strings.ToUpper(spelling)} {
				if got := canonicalResource(s); got != plural {
					t.Errorf("canonicalResource(%q) = %q, want %q", s, got, plural)
				}
			}
		}
	}
}

func TestCanonicalResource_Literal(t *testing.T) {
	for _, w := range []string{"widgets", "Widgets", "deployments.apps", "pods.metrics.k8s.io", "all", "", "deploy*"} {
		if got := canonicalResource(w); got != w {
			t.Errorf("canonicalResource(%q) = %q, want it unchanged", w, got)
		}
	}
}

func TestParseAccessRequests_Resources(t *testing.T) {
	tests := []struct {
		name    string
		command []string
		want    []string
	}{
		{"short name", []string{"get", "deploy"}, []string{"deployments"}},
		{"singular", []string{"get", "deployment"}, []string{"deployments"}},
		{"kind", []string{"get", "Deployment"}, []string{"deployments"}},
		{"typed short names", []string{"get", "po/a", "svc/b"}, []string{"pods", "services"}},
		{"comma list", []string{"get", "pods,services"}, []string{"pods", "services"}},
		{"comma list then names", []string{"get", "pods,svc", "a"}, []string{"pods", "services"}},
		{"typed bypass", []string{"get", "pod/a", "secret/b"}, []string{"pods", "secrets"}},
		{"custom resource", []string{"get", "widgets"}, []string{"widgets"}},
		{"dotted", []string{"get", "deployments.apps"}, []string{"deployments.apps"}},
		{"all", []string{"get", "all"}, []string{"all"}},
		{"create", []string{"create", "deployment", "web", "--image", "docker.io/nginx"}, []string{"deployments"}},
		{"create job from", []string{"create", "job", "j", "--from=cronjob/c"}, []string{"jobs", "cronjobs"}},
		{"rollout status", []string{"rollout", "status", "deployments/web"}, []string{"deployments"}},
		{"rollout type name", []string{"rollout", "restart", "deploy", "web"}, []string{"deployments"}},
		{"rollout flag value", []string{"rollout", "status", "--timeout", "30s", "deploy/web"}, []string{"deployments"}},
		{"rollout flag value", []string{"rollout", "status", "--timeout", "30s", "deploy/web"}, []string{"deployments"}},
		{"rollout boolean flag before the resource", []string{"rollout", "restart", "--show-managed-fields", "ds/a", "deploy/b"}, []string{"daemonsets", "deployments"}},
		{"rollout words after --", []string{"rollout", "status", "deploy/web", "--", "secret/x"}, []string{"deployments", "secrets"}},
		{"rollout unknown subcommand", []string{"rollout", "frobnicate", "deploy/web"}, []string{""}},
		{"rollout alone", []string{"rollout"}, []string{""}},
		{"set image", []string{"set", "image", "deploy/web", "app=docker.io/nginx:1"}, []string{"deployments"}},
		{"set env pairs", []string{"set", "env", "deploy/web", "example.com/x=y", "OLD-"}, []string{"deployments"}},
		{"set env from", []string{"set", "env", "deploy/web", "--from=secret/s"}, []string{"deployments", "secrets"}},
		{"set serviceaccount", []string{"set", "serviceaccount", "deploy/web", "builder"}, []string{"deployments"}},
		{"set sa type name", []string{"set", "sa", "deployment", "web", "builder"}, []string{"deployments"}},
		{"set unknown subcommand", []string{"set", "frob", "deploy/web"}, []string{""}},
		{"top pods", []string{"top", "pods"}, []string{"pods"}},
		{"top pod name", []string{"top", "po", "web"}, []string{"pods"}},
		{"top node", []string{"top", "node"}, []string{"nodes"}},
		{"top unknown", []string{"top", "secrets"}, []string{""}},
		{"certificate approve", []string{"certificate", "approve", "csr-1"}, []string{"certificatesigningrequests"}},
		{"certificate unknown", []string{"certificate", "frob", "csr-1"}, []string{""}},
		{"drain", []string{"drain", "node-1", "--ignore-daemonsets"}, []string{"nodes", "pods"}},
		{"cordon", []string{"cordon", "node-1"}, []string{"nodes"}},
		{"uncordon", []string{"uncordon", "node-1"}, []string{"nodes"}},
		{"debug pod", []string{"debug", "web", "-it", "--image=busybox"}, []string{"pods"}},
		{"debug typed", []string{"debug", "node/n1", "-it", "--image", "docker.io/busybox"}, []string{"nodes", "pods"}},
		{"debug image first", []string{"debug", "--image", "docker.io/busybox", "web"}, []string{"pods"}},
		{"run", []string{"run", "deploy", "--image=nginx"}, []string{"pods"}},
		{"run --expose", []string{"run", "web", "--image=nginx", "--port=80", "--expose"}, []string{"pods", "services"}},
		{"run --expose=true", []string{"run", "web", "--image=nginx", "--expose=true"}, []string{"pods", "services"}},
		{"set env --resolve", []string{"set", "env", "deploy/web", "--list", "--resolve"}, []string{"deployments", "secrets", "configmaps"}},
		{"set image --resolve is not env", []string{"set", "image", "deploy/web", "app=x", "--resolve"}, []string{"deployments"}},
		{"expose", []string{"expose", "deploy", "web", "--port", "80"}, []string{"deployments", "services"}},
		{"autoscale", []string{"autoscale", "deploy/web", "--max=5"}, []string{"deployments", "horizontalpodautoscalers"}},
		{"upper-case short name", []string{"get", "PO"}, []string{"pods"}},
		{"ip", []string{"get", "ip"}, []string{"ipaddresses"}},
		{"vac", []string{"get", "vac"}, []string{"volumeattributesclasses"}},
		{"newer built-in singular", []string{"get", "validatingadmissionpolicy"}, []string{"validatingadmissionpolicies"}},
		{"taint", []string{"taint", "no/n1", "example.com/k=v:NoSchedule"}, []string{"nodes"}},
		{"boolean flag before a built-in name", []string{"get", "--output-watch-events", "secrets", "pods"}, []string{"secrets"}},
		{"boolean flag before a dotted name", []string{"get", "--output-watch-events", "secrets.v1.", "pods", "db2"}, []string{"secrets.v1."}},
		{"known value flag took a word", []string{"get", "--sort-by", ".metadata.name", "pods"}, []string{"pods"}},
		{"auth unchanged", []string{"auth", "can-i", "get", "pods"}, []string{"can-i"}},
		// reconcile writes the RBAC objects of its manifest, which are checked as its resources
		{"auth reconcile names none", []string{"auth", "reconcile", "-f", "-"}, []string{""}},
		{"review resources", []string{"create", "-f", "-", "tokenreview", "selfsubjectaccessreview"}, []string{"tokenreviews"}},
		{"review singulars", []string{"get", "subjectaccessreview,selfsubjectrulesreview,localsubjectaccessreview,selfsubjectreview"},
			[]string{"subjectaccessreviews", "selfsubjectrulesreviews", "localsubjectaccessreviews", "selfsubjectreviews"}},
		{"exec attach", buildExecArgs("exec", "web", "app", []string{"cat", "secret/x"}, true), []string{"pods"}},
		{"port-forward", []string{"port-forward", "svc/web"}, []string{"pods"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, r := range parseAccessRequests("c1", tt.command, "") {
				got = append(got, r.Resource)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("resources = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseAccessRequests_DrainIsEveryNamespace(t *testing.T) {
	for _, r := range parseAccessRequests("c1", []string{"drain", "n1", "-n", "dev"}, "") {
		if r.Namespace != "*" {
			t.Errorf("drain %s: namespace %q, want *", r.Resource, r.Namespace)
		}
	}
}

func TestPolicy_AllowsByResourceName(t *testing.T) {
	policy := func(resources string) *Policy {
		return mustParse(t, "default: r\nroles:\n  - name: r\n    rules:\n      - clusters: [\"*\"]\n        namespaces: [\"*\"]\n        resources: "+
			resources+"\n        verbs: [\"*\"]\n")
	}
	tests := []struct {
		name, resources string
		command         []string
		want            bool
	}{
		{"plural rule, short name", `["deployments"]`, []string{"get", "deploy"}, true},
		{"short-name rule, plural", `["deploy", "po"]`, []string{"get", "deployments"}, true},
		{"short-name rule, singular", `["deploy", "po"]`, []string{"get", "pod"}, true},
		{"singular rule, comma list", `["pod", "service"]`, []string{"get", "po,svc"}, true},
		{"comma list needs every type", `["pods"]`, []string{"get", "pods,secrets"}, false},
		{"typed bypass refused", `["pods"]`, []string{"get", "pod/a", "secret/b"}, false},
		{"pattern on the plural", `["deploy*"]`, []string{"get", "deploy"}, true},
		{"pattern on a short name no longer matches", `["sv*"]`, []string{"get", "svc"}, false},
		{"literal custom resource", `["widgets"]`, []string{"get", "widgets"}, true},
		{"dotted stays literal", `["deployments"]`, []string{"get", "deployments.apps"}, false},
		{"all stays literal", `["pods"]`, []string{"get", "all"}, false},
		{"rollout", `["deployments"]`, []string{"rollout", "status", "deployment/web"}, true},
		{"set env reads the secret", `["deployments"]`, []string{"set", "env", "deploy/web", "--from=secret/s"}, false},
		{"unknown subcommand needs *", `["deployments"]`, []string{"rollout", "frob", "deploy/web"}, false},
		{"unknown subcommand under *", `["*"]`, []string{"rollout", "frob", "deploy/web"}, true},
		{"debug a node needs pods", `["nodes"]`, []string{"debug", "node/n1", "--image=busybox", "--", "true"}, false},
		{"drain needs pods", `["nodes"]`, []string{"drain", "n1", "--ignore-daemonsets"}, false},
		{"run --expose needs services", `["pods"]`, []string{"run", "web", "--image=nginx", "--port=80", "--expose"}, false},
		{"set env --resolve needs secrets", `["deployments"]`, []string{"set", "env", "deploy/web", "--list", "--resolve"}, false},
		{"expose needs services", `["deployments"]`, []string{"expose", "deploy", "web"}, false},
		{"autoscale needs hpa", `["deployments"]`, []string{"autoscale", "deploy/web", "--max=5"}, false},
		{"dotted type behind a boolean flag", `["pods"]`, []string{"get", "--output-watch-events", "secrets.v1.", "pods", "db2"}, false},
		{"dotted type under *", `["*"]`, []string{"get", "--output-watch-events", "secrets.v1.", "pods", "db2"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := policy(tt.resources)
			got := true
			for _, r := range parseAccessRequests("c1", tt.command, "") {
				got = got && p.allows("dev@x.com", r)
			}
			if got != tt.want {
				t.Errorf("allowed = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPolicy_ClusterInfoDumpNeedsEverything(t *testing.T) {
	role := func(namespaces string) *Policy {
		return mustParse(t, "default: r\nroles:\n  - name: r\n    rules:\n      - clusters: [\"*\"]\n        namespaces: "+
			namespaces+"\n        resources: [\"*\"]\n        verbs: [\"cluster-info\", \"delete\"]\n")
	}
	everything, dev := role(`["*"]`), role(`["dev"]`)
	for _, command := range [][]string{
		{"cluster-info", "dump"},
		{"cluster-info", "dump", "--namespaces", "prod"},
		{"cluster-info", "-n", "dev", "dump"},
		{"-n", "dev", "cluster-info", "dump"},
		{"cluster-info", "--request-timeout", "5s", "dump"},
		{"cluster-info", "-n", "dev", "dump", "--namespaces", "dev"},
	} {
		if !allowsAll(everything, command) {
			t.Errorf("%v: refused for a role on every namespace", command)
		}
		if allowsAll(dev, command) {
			t.Errorf("%v: allowed for a role on namespace dev only", command)
		}
	}
	if !allowsAll(dev, []string{"cluster-info", "-n", "dev"}) {
		t.Error("plain cluster-info refused in dev")
	}
	if allowsAll(dev, []string{"-n", "kube-system", "delete", "pods", "x"}) {
		t.Error("a -n before the verb is not the checked namespace")
	}
}

func allowsAll(p *Policy, command []string) bool {
	for _, r := range parseAccessRequests("c1", command, "") {
		if !p.allows("dev@x.com", r) {
			return false
		}
	}
	return true
}
