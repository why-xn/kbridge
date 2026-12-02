package controlplane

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
}

// DenialMessage tells email what was refused and who can unblock it. It names
// only the verb, resource, namespace and cluster, never the whole command.
func (a AccessRequest) DenialMessage(email string) string {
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

// matchPattern reports whether value matches pattern, where '*' is a wildcard
// matching any (possibly empty) sequence of characters. A plain pattern with no
// '*' must match value exactly.
func matchPattern(pattern, value string) bool {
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

// parseAccessRequest is the first of parseAccessRequests: the namespace is the
// same in all of them.
func parseAccessRequest(cluster string, command []string, fallbackNamespace string) AccessRequest {
	return parseAccessRequests(cluster, command, fallbackNamespace)[0]
}

// parseAccessRequests derives one AccessRequest per distinct resource a kubectl
// command (the args after "kubectl") names; see commandResources. The command is
// read as kubectl reads it (kubeargs.Parse): the verb is the first word of its
// command path, and the namespace comes from the last -n/--namespace, "*" for
// -A/--all-namespaces, else fallbackNamespace, else "default". No flag after a
// real "--" is read, so the namespace checked is the one kubectl runs in; the
// words after it are resources, except for a container verb's command. A line
// Parse refuses never reaches the policy (Check refuses it first); it is read
// as far as Parse got, for the audit log.
func parseAccessRequests(cluster string, command []string, fallbackNamespace string) []AccessRequest {
	req := AccessRequest{Cluster: cluster, Namespace: fallbackNamespace}
	line, _ := kubeargs.Parse(command)
	req.Verb = line.Verb()
	words, all := scanLine(&req, line)
	if req.Namespace == "" {
		req.Namespace = "default"
	}
	if all || everyNamespace(line.Path) { // kubectl's -A wins over any -n
		req.Namespace = "*"
	}
	var out []AccessRequest
	for _, res := range commandResources(req.Verb, words) {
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

// accessRequests lists every check a command needs: each resource it names in
// the flag namespace, plus, when the command reads its stdin with -f -
// (whatever the verb: kb sends -f content as stdin), each namespace the stdin
// manifests name. The flag namespace is skipped only when kubectl surely reads
// stdin and every manifest names its own, since kubectl then never uses it.
func accessRequests(cluster string, req ExecRequest) []AccessRequest {
	base := parseAccessRequests(cluster, req.Command, req.Namespace)
	if req.Stdin == "" || !kubeargs.StdinManifest(req.Command) {
		return base // kubectl ignores stdin it does not read, so it moves no check
	}
	namespaces, unnamed := manifestNamespaces([]byte(req.Stdin))
	var out []AccessRequest
	for _, b := range base {
		if unnamed {
			out = append(out, b)
		}
		for _, ns := range namespaces {
			r := b
			r.Namespace = ns
			out = append(out, r)
		}
	}
	return out
}

// manifestNamespaces returns the distinct namespaces the objects in a stdin
// manifest name, and whether any object names none or there is none. A manifest
// manifestObjects refuses checks namespace "*": authorizeExec refuses it first.
func manifestNamespaces(stdin []byte) (namespaces []string, unnamed bool) {
	objs, err := manifestObjects(stdin)
	if err != nil {
		return []string{"*"}, true
	}
	seen := map[string]bool{}
	for _, o := range objs {
		ns := objectNamespace(o)
		if ns == "" {
			unnamed = true
		} else if !seen[ns] {
			seen[ns] = true
			namespaces = append(namespaces, ns)
		}
	}
	return namespaces, unnamed || len(objs) == 0
}
