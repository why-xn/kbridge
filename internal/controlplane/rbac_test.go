package controlplane

import (
	"reflect"
	"testing"
)

func TestMatchPattern(t *testing.T) {
	tests := []struct {
		pattern, value string
		want           bool
	}{
		{"*", "anything", true},
		{"*", "", true},
		{"dev-cluster", "dev-cluster", true},
		{"dev-cluster", "dev-cluster-2", false},
		{"dev-*", "dev-cluster", true},
		{"dev-*", "dev-", true},
		{"dev-*", "prod-cluster", false},
		{"*-prod", "us-prod", true},
		{"*-prod", "us-prod-1", false},
		{"app-*-svc", "app-web-svc", true},
		{"app-*-svc", "app--svc", true}, // '*' matches empty
		{"app-*-svc", "app-svc", false}, // missing the second '-'
		{"app-*-svc", "app-web-api", false},
		{"", "", true},
		{"", "x", false},
	}
	for _, tt := range tests {
		if got := matchPattern(tt.pattern, tt.value); got != tt.want {
			t.Errorf("matchPattern(%q, %q) = %v, want %v", tt.pattern, tt.value, got, tt.want)
		}
	}
}

func TestVerbAllowed(t *testing.T) {
	tests := []struct {
		verbs, verb string
		want        bool
	}{
		{"*", "get", true},
		{"get,list,logs", "list", true},
		{"get,list,logs", "delete", false},
		{"get, list , logs", "list", true}, // tolerate spaces
		{"GET,LIST", "get", true},          // case-insensitive
		{"get", "GET", true},
		{"", "get", false},
	}
	for _, tt := range tests {
		if got := verbAllowed(tt.verbs, tt.verb); got != tt.want {
			t.Errorf("verbAllowed(%q, %q) = %v, want %v", tt.verbs, tt.verb, got, tt.want)
		}
	}
}

func TestParseAccessRequest(t *testing.T) {
	tests := []struct {
		name     string
		command  []string
		fallback string
		wantVerb string
		wantRes  string
		wantNS   string
	}{
		{"simple get", []string{"get", "pods"}, "", "get", "pods", "default"},
		{"fallback namespace", []string{"get", "pods"}, "app", "get", "pods", "app"},
		{"-n flag overrides fallback", []string{"get", "pods", "-n", "kube-system"}, "app", "get", "pods", "kube-system"},
		{"--namespace= form", []string{"get", "svc", "--namespace=infra"}, "", "get", "services", "infra"},
		{"all namespaces -A", []string{"get", "pods", "-A"}, "", "get", "pods", "*"},
		{"all namespaces long", []string{"get", "pods", "--all-namespaces"}, "", "get", "pods", "*"},
		{"resource/name strips name", []string{"delete", "pods/web-1"}, "", "delete", "pods", "default"},
		{"logs is pod-scoped", []string{"logs", "web-1"}, "", "logs", "pods", "default"},
		{"exec is pod-scoped", []string{"exec", "web-1", "--", "sh"}, "", "exec", "pods", "default"},
		{"empty command", []string{}, "", "", "", "default"},
		{"flags before the verb", []string{"-n", "kube-system", "delete", "pods", "x"}, "", "delete", "pods", "kube-system"},
		{"cluster-info dump is everywhere", []string{"cluster-info", "-n", "dev", "dump"}, "", "cluster-info", "", "*"},
		{"plain cluster-info", []string{"cluster-info", "-n", "dev"}, "", "cluster-info", "", "dev"},
		{"-A wins over a later -n", []string{"get", "secrets", "-A", "-n", "team-a"}, "", "get", "secrets", "*"},
		{"-n value is not the resource", []string{"get", "-n", "team-a", "secrets"}, "", "get", "secrets", "team-a"},
		// kubectl reads the tokens after a real "--" as arguments, never as its own flags
		{"-n before -- wins over the command's -n", []string{"exec", "pod", "-n", "kube-system", "--", "grep", "-n", "team-a", "/x"}, "", "exec", "pods", "kube-system"},
		{"command's -n is not the namespace", []string{"exec", "pod", "--", "grep", "-n", "team-a", "/x"}, "", "exec", "pods", "default"},
		{"-n after -- is an argument", []string{"get", "pods", "--", "-n", "kube-system"}, "", "get", "pods", "default"},
		{"-n before -- wins over -n after", []string{"get", "pods", "-n", "team-a", "--", "-n", "kube-system"}, "", "get", "pods", "team-a"},
		{"quoted -A after -- is an argument", []string{"exec", "pod", "--", "sh", "-c", "kubectl -A"}, "", "exec", "pods", "default"},
		{"-A after -- is an argument", []string{"exec", "pod", "--", "ls", "-A"}, "", "exec", "pods", "default"},
		{"resource after -- is read", []string{"get", "--", "secrets"}, "", "get", "secrets", "default"},
		// a "--" taken as a flag's value ends nothing; kubeargs.Check refuses these before the policy runs
		{"-- as -c value", []string{"exec", "pod", "-c", "--", "-n", "kube-system", "--", "sh"}, "", "exec", "pods", "kube-system"},
		{"-- as --sort-by value", []string{"get", "pods", "--sort-by", "--", "-n", "kube-system"}, "", "get", "pods", "kube-system"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseAccessRequest("c1", tt.command, tt.fallback)
			if got.Cluster != "c1" {
				t.Errorf("cluster = %q, want c1", got.Cluster)
			}
			if got.Verb != tt.wantVerb || got.Resource != tt.wantRes || got.Namespace != tt.wantNS {
				t.Errorf("got verb=%q res=%q ns=%q; want verb=%q res=%q ns=%q",
					got.Verb, got.Resource, got.Namespace, tt.wantVerb, tt.wantRes, tt.wantNS)
			}
		})
	}
}

func TestDenialMessage(t *testing.T) {
	const tail = ` on cluster "prod" is not allowed for dev@x.com; ask a kbridge admin to extend your role`
	tests := []struct {
		name    string
		command []string
		want    string
	}{
		{"namespaced", []string{"delete", "pods", "-n", "team-b"}, `permission denied: delete pods in namespace "team-b"` + tail},
		{"all namespaces", []string{"get", "pods", "-A"}, `permission denied: get pods in all namespaces` + tail},
		{"no resource", []string{"apply", "-f", "-"}, `permission denied: apply in namespace "default"` + tail},
		{"canonical name", []string{"get", "deploy", "-n", "team-b"}, `permission denied: get deployments in namespace "team-b"` + tail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseAccessRequest("prod", tt.command, "").DenialMessage("dev@x.com")
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestParseAccessRequest_AttachedNamespace(t *testing.T) {
	tests := []struct {
		name    string
		command []string
		want    string
	}{
		{"attached", []string{"get", "pods", "-nteam-b"}, "team-b"},
		{"last wins", []string{"get", "pods", "-n", "team-a", "-nteam-b"}, "team-b"},
		{"separate after attached", []string{"get", "pods", "-nteam-b", "-n", "team-a"}, "team-a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseAccessRequest("c1", tt.command, "").Namespace; got != tt.want {
				t.Errorf("namespace = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseAccessRequest_SkipsFlagValues(t *testing.T) {
	tests := []struct {
		name    string
		command []string
		wantRes string
		wantNS  string
	}{
		{"-l value", []string{"get", "-l", "pods", "secrets"}, "secrets", "default"},
		{"-o value", []string{"get", "-o", "json", "secrets"}, "secrets", "default"},
		{"--selector value", []string{"get", "--selector", "app=x", "pods"}, "pods", "default"},
		{"-o= form", []string{"get", "-o=json", "secrets"}, "secrets", "default"},
		{"global value flag", []string{"get", "--request-timeout", "pods", "secrets"}, "secrets", "default"},
		{"pod-scoped verb", []string{"logs", "-c", "app", "web"}, "pods", "default"},
		{"no aliasing", []string{"get", "--output", "wide", "-n", "dev", "deploy"}, "deployments", "dev"},
		{"short cluster ending in n", []string{"exec", "-itn", "dev", "web", "--", "sh"}, "pods", "dev"},
		{"short cluster with attached n", []string{"get", "-wndev", "secrets"}, "secrets", "dev"},
		{"logs -f is follow", []string{"logs", "-f", "-n", "dev", "web"}, "pods", "dev"},
		{"-l value that looks like -n", []string{"get", "-ln", "secrets"}, "secrets", "default"},
		{"get's value flag", []string{"get", "--sort-by", "pods", "secrets"}, "secrets", "default"},
		{"get's boolean flag", []string{"get", "--output-watch-events", "pods"}, "pods", "default"},
		{"boolean flag with =", []string{"get", "--output-watch-events=true", "pods"}, "pods", "default"},
		{"boolean flag before -n", []string{"get", "--output-watch-events", "-n", "dev", "pods"}, "pods", "dev"},
		// kubectl gives a value flag the next word whatever it is: the -n after it is that value
		{"value flag takes -n", []string{"-n", "prod", "create", "rolebinding", "--field-manager", "-n", "team-a", "--clusterrole=admin", "--group=devs"}, "rolebindings", "prod"},
		{"value flag takes --namespace", []string{"create", "secret", "generic", "--field-manager", "--namespace", "team-a"}, "secrets", "default"},
		{"run's value flag takes -n", []string{"run", "--field-manager", "-n", "team-a", "--image=nginx"}, "pods", "default"},
		{"create deployment -r takes a value", []string{"create", "deployment", "-r", "-n", "team-a", "--image=x"}, "deployments", "default"},
		{"--all-namespaces=true", []string{"get", "pods", "--all-namespaces=true"}, "pods", "*"},
		{"-A=false", []string{"get", "pods", "-A=false", "-n", "dev"}, "pods", "dev"},
		{"known global bool", []string{"get", "--warnings-as-errors", "pods"}, "pods", "default"},
		{"known common bool", []string{"get", "--no-headers", "pods"}, "pods", "default"},
		{"--all is a bool", []string{"delete", "--all", "pods"}, "pods", "default"},
		{"--sort-by takes a value", []string{"get", "--sort-by", ".metadata.name", "pods"}, "pods", "default"},
		{"--field-selector takes a value", []string{"get", "--field-selector", "status.phase=Running", "pods"}, "pods", "default"},
		{"--timeout takes a value", []string{"wait", "--timeout", "30s", "--for", "delete", "pod/a"}, "pods", "default"},
		{"--replicas takes a value", []string{"scale", "--replicas", "3", "deploy/web"}, "deployments", "default"},
		{"--grace-period takes a value", []string{"delete", "--grace-period", "0", "--force", "pod/web"}, "pods", "default"},
		{"-v takes the log level", []string{"-v", "6", "get", "secrets"}, "secrets", "default"},
		{"-v after the verb", []string{"get", "-v", "6", "secrets"}, "secrets", "default"},
		{"--to-revision takes a value", []string{"rollout", "undo", "--to-revision", "2", "deploy/web"}, "deployments", "default"},
		{"patch -p takes a value", []string{"patch", "-p", "pods: 1", "secret", "db"}, "secrets", "default"},
		{"patch --type and --patch take values", []string{"patch", "--type", "merge", "--patch", "{}", "secret", "db"}, "secrets", "default"},
		{"-p is not a value letter for logs", []string{"logs", "-p", "-n", "dev", "web"}, "pods", "dev"},
		{"-A inside a short cluster", []string{"get", "-An", "dev", "secrets"}, "secrets", "*"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseAccessRequest("c1", tt.command, "")
			if got.Resource != tt.wantRes || got.Namespace != tt.wantNS {
				t.Errorf("got res=%q ns=%q; want res=%q ns=%q", got.Resource, got.Namespace, tt.wantRes, tt.wantNS)
			}
		})
	}
}

func TestParseAccessRequests_EveryResource(t *testing.T) {
	tests := []struct {
		name    string
		command []string
		want    []string
	}{
		{"one type, names", []string{"get", "pods", "a", "b"}, []string{"pods"}},
		{"typed arguments", []string{"get", "pod/a", "secret/b"}, []string{"pods", "secrets"}},
		{"same type twice", []string{"delete", "pod/a", "pod/b"}, []string{"pods"}},
		{"bare word after a typed one", []string{"get", "pod/a", "pods"}, []string{"pods"}},
		{"names after a bare type", []string{"get", "pods", "web", "secret/b"}, []string{"pods"}},
		{"known bool takes no value", []string{"get", "--show-kind", "secret/x", "pod/y"}, []string{"secrets", "pods"}},
		{"boolean flag before typed words", []string{"get", "--output-watch-events", "secret/x", "pod/y"}, []string{"secrets", "pods"}},
		{"--from value", []string{"create", "job", "j", "--from=cronjob/c"}, []string{"jobs", "cronjobs"}},
		{"--from value spaced", []string{"create", "job", "j", "--from", "cronjob/c"}, []string{"jobs", "cronjobs"}},
		{"several slashes is no argument", []string{"get", "pod/a", "a/b/c"}, []string{"pods"}},
		{"empty parts are no argument", []string{"get", "pod/a", "/b", "c/"}, []string{"pods"}},
		{"json patch value", []string{"patch", "deploy/web", "-p", `{"metadata":{"annotations":{"a.io/b":"c"}}}`}, []string{"deployments"}},
		{"label pairs", []string{"label", "pod/a", "example.com/team=x", "example.com/old-"}, []string{"pods"}},
		{"annotate pairs", []string{"annotate", "deploy/web", "kubernetes.io/change-cause=x"}, []string{"deployments"}},
		{"get does not read pairs", []string{"get", "pod/a", "clusterrole/x=y"}, []string{"pods", "clusterroles"}},
		{"typed word after --", []string{"get", "pod/a", "--", "secret/db"}, []string{"pods", "secrets"}},
		{"delete after --", []string{"delete", "pod/a", "--", "secret/db"}, []string{"pods", "secrets"}},
		{"label after --", []string{"label", "pod/a", "--", "secret/db", "x=y"}, []string{"pods", "secrets"}},
		{"type after --", []string{"get", "--", "secrets", "db"}, []string{"secrets"}},
		{"flags after -- are words", []string{"get", "pod/a", "--", "-n", "secret/db"}, []string{"pods", "secrets"}},
		{"container verb stops at --", []string{"exec", "web", "--", "cat", "secret/db"}, []string{"pods"}},
		{"pod-scoped verb", []string{"logs", "deploy/web", "secret/b"}, []string{"pods"}},
		{"auth unchanged", []string{"auth", "can-i", "get", "secret/x"}, []string{"can-i"}},
		{"no resource", []string{"apply", "-f", "-"}, []string{""}},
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

func TestKindResource(t *testing.T) {
	tests := []struct {
		kind, apiVersion, want string
		names                  []string
	}{
		{"Deployment", "apps/v1", "deployments", nil},
		{"Endpoints", "v1", "endpoints", nil},
		{"CustomResourceDefinition", "apiextensions.k8s.io/v1", "customresourcedefinitions", nil},
		{"TokenReview", "authentication.k8s.io/v1", "tokenreviews", nil},
		{"Widget", "example.com/v1", "widgets", []string{"widget", "widgets", "widget.example.com", "widgets.example.com"}},
		{"Policy", "example.com/v1", "policies", []string{"policy", "policies", "policy.example.com", "policies.example.com"}},
		{"Gateway", "gateway.networking.k8s.io/v1", "gateways", []string{"gateway", "gateways", "gateway.gateway.networking.k8s.io", "gateways.gateway.networking.k8s.io"}},
		{"Box", "v1", "boxes", []string{"box", "boxes"}},
		{"Po", "v1", "pos", []string{"po", "pos"}}, // a short name is no kind
		{"", "v1", "", nil},
	}
	for _, tt := range tests {
		got, names := kindResource(tt.kind, tt.apiVersion)
		if got != tt.want || !reflect.DeepEqual(names, tt.names) {
			t.Errorf("kindResource(%q, %q) = %q %q, want %q %q", tt.kind, tt.apiVersion, got, names, tt.want, tt.names)
		}
	}
}
