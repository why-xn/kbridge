package policy

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/why-xn/kbridge/internal/kubeargs"
)

// AccessRequest describes a single kubectl action a user wants to perform.
type AccessRequest struct {
	Cluster   string
	Namespace string
	Resource  string
	Verb      string
	// Args is the raw kubectl argument list. Role rules ignore it; guardrails
	// use it to match on flags such as --all that the verb alone cannot express.
	Args []string
	// Names are other names a rule may list Resource under: a custom kind's
	// singular and plural, with and without its API group.
	Names []string
	// FromManifest marks the check of an object kubectl reads from stdin.
	FromManifest bool
}

// DenialMessage tells email what was refused and who can unblock it. It names
// only the verb, resource, namespace and cluster, never the whole command.
func (a AccessRequest) DenialMessage(email string) string {
	if a.orientation() {
		return fmt.Sprintf("permission denied: %s needs a role on cluster %q, and %s has no access to cluster %q; ask a kbridge admin for one",
			a.what(), a.Cluster, email, a.Cluster)
	}
	what := a.Verb
	if a.Resource != "" {
		what += " " + a.Resource
	}
	where := fmt.Sprintf("in namespace %q", a.Namespace)
	if a.Namespace == "*" {
		where = "in all namespaces"
	}
	return fmt.Sprintf("permission denied: %s %s on cluster %q is not allowed for %s; ask a kbridge admin to extend your role",
		what, where, a.Cluster, email)
}

// orientationVerbs name no object and reveal nothing a role protects: the
// cluster's version and API, and what the cluster lets the caller do.
var orientationVerbs = map[string]bool{"version": true, "api-resources": true, "api-versions": true, "explain": true}

// orientation reports a command any role on the cluster admits, in any namespace.
func (a AccessRequest) orientation() bool {
	return !a.FromManifest && (orientationVerbs[a.Verb] || (a.Verb == "auth" && (a.Resource == "can-i" || a.Resource == "whoami")))
}

// what is the command as a denial names it.
func (a AccessRequest) what() string {
	if a.Verb == "auth" {
		return "auth " + a.Resource
	}
	return a.Verb
}

// MatchPattern reports whether value matches pattern, where '*' is a wildcard
// matching any (possibly empty) sequence of characters. A plain pattern with no
// '*' must match value exactly. Exported because grant scopes are matched with
// the same globs as policy rules.
func MatchPattern(pattern, value string) bool {
	// Two-pointer wildcard match with backtracking on the last '*'.
	var p, v int
	star, mark := -1, 0
	for v < len(value) {
		if p < len(pattern) && (pattern[p] == value[v]) {
			p++
			v++
		} else if p < len(pattern) && pattern[p] == '*' {
			star = p
			mark = v
			p++
		} else if star != -1 {
			p = star + 1
			mark++
			v = mark
		} else {
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

// verbAllowed reports whether verb is contained in a comma-separated verbs
// spec. A "*" entry allows any verb. Matching is case-insensitive.
func verbAllowed(verbs, verb string) bool {
	for _, v := range strings.Split(verbs, ",") {
		v = strings.TrimSpace(v)
		if v == "*" || strings.EqualFold(v, verb) {
			return true
		}
	}
	return false
}

// ParseAccessRequest is the first of ParseAccessRequests: the namespace is the
// same in all of them.
func ParseAccessRequest(cluster string, command []string, fallbackNamespace string) AccessRequest {
	return ParseAccessRequests(cluster, command, fallbackNamespace)[0]
}

// ParseAccessRequests derives one AccessRequest per distinct resource a kubectl
// command (the args after "kubectl") names; see commandResources. The command is
// read as kubectl reads it (kubeargs.Parse): the verb is the first word of its
// command path, and the namespace comes from the last -n/--namespace, "*" for
// -A/--all-namespaces, else fallbackNamespace, else "default". No flag after a
// real "--" is read, so the namespace checked is the one kubectl runs in; the
// words after it are resources, except for a container verb's command. A line
// Parse refuses never reaches the policy (Check refuses it first); it is read
// as far as Parse got, for the audit log.
func ParseAccessRequests(cluster string, command []string, fallbackNamespace string) []AccessRequest {
	req := AccessRequest{Cluster: cluster, Namespace: fallbackNamespace, Args: command}
	line, _ := kubeargs.Parse(command)
	req.Verb = line.Verb()
	words, all := scanLine(&req, line)
	if req.Namespace == "" {
		req.Namespace = "default"
	}
	if all || everyNamespace(line.Path) { // kubectl's -A wins over any -n
		req.Namespace = "*"
	}
	resources := commandResources(req.Verb, words)
	if slices.Equal(line.Path, []string{"auth", "reconcile"}) {
		req.Verb = "apply" // it writes the RBAC objects of its manifest
	}
	var out []AccessRequest
	for _, res := range resources {
		r := req
		r.Resource = res
		out = append(out, r)
	}
	return out
}

// everyNamespace reports a command that acts in every namespace whatever its
// flags: drain evicts pods anywhere, and cluster-info dump reads objects and
// logs across namespaces, so only a role on every namespace may run them.
func everyNamespace(path []string) bool {
	return slices.Equal(path, []string{"drain"}) || slices.Equal(path, []string{"cluster-info", "dump"})
}

// argWords are the words of a command that may name objects: its positional
// words, and --from's values, which set env and create job read an object from.
// flags are the long names of the flags given.
type argWords struct {
	positional, refs, flags []string
}

// scanLine sets req.Namespace from the namespace flags and returns the words
// that may name objects and whether -A was given (any value but false).
func scanLine(req *AccessRequest, line kubeargs.Line) (w argWords, all bool) {
	for _, f := range line.Flags {
		w.flags = append(w.flags, f.Name)
		switch f.Name {
		case "--namespace":
			req.Namespace = f.Value
		case "--all-namespaces":
			all = all || !(f.HasValue && isFalse(f.Value))
		case "--from":
			w.refs = append(w.refs, f.Value)
		}
	}
	w.positional = line.Words
	if !kubeargs.IsContainerVerb(req.Verb) { // kubectl reads the words after "--" as resources, not flags
		w.positional = append(slices.Clip(w.positional), line.Dash...)
	}
	return w, all
}

// isFalse reports a boolean flag value that pflag reads as false.
func isFalse(val string) bool {
	b, err := strconv.ParseBool(val)
	return err == nil && !b
}

// ObjectRequest is the check for one manifest object: base's verb, the
// object's resource (see kindResource) and its namespace, or base's when it
// names none or its kind is cluster-scoped, which is what get nodes is checked
// in: kubectl ignores a namespace on a cluster-scoped object.
func ObjectRequest(base AccessRequest, kind, apiVersion, namespace string) AccessRequest {
	r := base
	r.FromManifest = true
	r.Resource, r.Names = kindResource(kind, apiVersion)
	if namespace != "" && !clusterScoped[r.Resource] {
		r.Namespace = namespace
	}
	return r
}

// ManifestDenial is the one message for every object of a manifest the role
// does not cover: kbridge forwards all of a manifest or none of it.
func ManifestDenial(denied []AccessRequest, email string) string {
	var parts []string
	for _, a := range denied {
		what := a.Resource
		if what == "" {
			what = "objects with no kind"
		}
		where := fmt.Sprintf("in namespace %q", a.Namespace)
		if a.Namespace == "*" {
			where = "in all namespaces"
		}
		parts = append(parts, fmt.Sprintf("%s %s %s", a.Verb, what, where))
	}
	return fmt.Sprintf("permission denied: the manifest has objects the role of %s does not cover on cluster %q: %s; "+
		"%sremove these objects from the manifest, or ask a kbridge admin to extend your role",
		email, denied[0].Cluster, strings.Join(parts, ", "), nothingDone(denied[0].Verb))
}

// nothingDone says, in the verb's words, what the refusal kept from the
// cluster; a read changed nothing, so it says nothing.
func nothingDone(verb string) string {
	switch {
	case verb == "delete":
		return "nothing was deleted: "
	case readOnlyVerbs[verb] || verb == "diff":
		return ""
	}
	return "nothing was applied: "
}
