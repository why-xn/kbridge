package controlplane

import (
	"fmt"

	"github.com/why-xn/kbridge/internal/kubeargs"
	"github.com/why-xn/kbridge/internal/policy"
	"gopkg.in/yaml.v3"
)

// The authorization domain lives in internal/policy so the CLI can evaluate a
// policy file offline without linking the control plane's HTTP, gRPC, and
// database dependencies. These aliases keep the control plane's own call sites
// and tests reading naturally.
type (
	// PolicyEngine holds the active policy and hot-reloads it on change.
	PolicyEngine = policy.Engine
	// AccessRequest describes a single kubectl action a user wants to perform.
	AccessRequest = policy.AccessRequest
	// PolicyDecision is the verdict on a single command.
	PolicyDecision = policy.Decision
	// ClusterAccess grants a role a Kubernetes ClusterRole on matching clusters.
	ClusterAccess = policy.ClusterAccess
	// DesiredBinding is a RoleBinding a cluster should carry for the policy.
	DesiredBinding = policy.DesiredBinding
	// AccessSummary is one cluster-level line of what a subject may do.
	AccessSummary = policy.AccessSummary
	// PolicyView is the loaded policy as the admin API shows it.
	PolicyView = policy.View
	// PolicyRule grants a set of verbs on resources within clusters/namespaces.
	PolicyRule = policy.Rule
)

// NewPolicyEngineFromBytes parses a policy document into a new engine that has
// no file backing it.
func NewPolicyEngineFromBytes(data []byte) (*PolicyEngine, error) {
	return policy.NewEngineFromBytes(data)
}

// NewPolicyEngineFromFile loads a policy from path into a new engine.
func NewPolicyEngineFromFile(path string) (*PolicyEngine, error) {
	return policy.NewEngineFromFile(path)
}

// parseAccessRequest derives an AccessRequest from a kubectl command.
func parseAccessRequest(cluster string, command []string, fallbackNamespace string) AccessRequest {
	return policy.ParseAccessRequest(cluster, command, fallbackNamespace)
}

// accessRequests lists every check a command needs: each resource it names in
// the flag namespace and, when kubectl reads its stdin as a manifest (whatever
// the verb: kb sends -f content as stdin), each object in it, as the command's
// verb, the object's resource and the object's namespace (see
// policy.ObjectRequest). The objects take the place of the "" a command with
// only -f - names.
func accessRequests(cluster string, req ExecRequest) []AccessRequest {
	base := policy.ParseAccessRequests(cluster, req.Command, req.Namespace)
	if req.Stdin == "" || !kubeargs.StdinManifest(req.Command) {
		return base // kubectl ignores stdin it does not read, so it moves no check
	}
	objs, err := manifestObjects([]byte(req.Stdin))
	if err != nil { // checkCommand refuses such a manifest first
		return append(base, AccessRequest{Cluster: cluster, Verb: base[0].Verb, Namespace: "*", Args: req.Command})
	}
	if len(objs) == 0 {
		return base
	}
	var out []AccessRequest
	for _, b := range base {
		if b.Resource != "" {
			out = append(out, b)
		}
	}
	for _, o := range objs {
		out = append(out, policy.ObjectRequest(base[0], scalarField(o, "kind"), scalarField(o, "apiVersion"), objectNamespace(o)))
	}
	return distinctRequests(out)
}

func scalarField(o *yaml.Node, key string) string {
	if v := field(o, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

func distinctRequests(list []AccessRequest) []AccessRequest {
	seen := map[string]bool{}
	var out []AccessRequest
	for _, r := range list {
		key := fmt.Sprint(r.Verb, "\x00", r.Resource, "\x00", r.Namespace, "\x00", r.Names, r.FromManifest)
		if !seen[key] {
			seen[key] = true
			out = append(out, r)
		}
	}
	return out
}

// BindingsVersion is the hash connectors compare their sync state against.
func BindingsVersion(b []DesiredBinding) string {
	return policy.BindingsVersion(b)
}
