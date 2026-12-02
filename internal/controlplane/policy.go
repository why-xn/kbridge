package controlplane

import "github.com/why-xn/kbridge/internal/policy"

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

// accessRequests lists every check a command needs: the flag namespace plus
// each namespace its stdin manifests write to.
func accessRequests(cluster string, req ExecRequest) []AccessRequest {
	return policy.AccessRequests(cluster, req.Command, req.Namespace, req.Stdin)
}

// BindingsVersion is the hash connectors compare their sync state against.
func BindingsVersion(b []DesiredBinding) string {
	return policy.BindingsVersion(b)
}
