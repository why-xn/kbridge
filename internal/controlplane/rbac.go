package controlplane

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/why-xn/kbridge/internal/kubeargs"
	"gopkg.in/yaml.v3"
)

// AccessRequest describes a single kubectl action a user wants to perform.
type AccessRequest struct {
	Cluster   string
	Namespace string
	Resource  string
	Verb      string
	// FlagHidResource is set when an unknown long flag before the resource
	// took the next token as its value, so the resource may be missing.
	FlagHidResource bool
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
	msg := fmt.Sprintf("permission denied: %s %s on cluster %q is not allowed for %s; ask a kbridge admin to extend your role",
		what, where, a.Cluster, email)
	if a.Resource == "" && a.FlagHidResource {
		msg += " (write flags as --flag=value or put them after the resource)"
	}
	return msg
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
// command (the args after "kubectl") names; see commandResources. The verb is
// the first word that is not a flag or a flag's value, as kubeargs reads it. The namespace comes from the last -n/--namespace, "*" for
// --all-namespaces/-A, else fallbackNamespace, else "default". No flag after a
// real "--" is read, so the namespace checked is the one kubectl runs in; the
// words after it are resources, except for a container verb's command.
func parseAccessRequests(cluster string, command []string, fallbackNamespace string) []AccessRequest {
	req := AccessRequest{Cluster: cluster, Namespace: fallbackNamespace}
	if req.Namespace == "" {
		req.Namespace = "default"
	}
	if len(command) == 0 {
		return []AccessRequest{req}
	}
	verb, at := kubeargs.VerbAt(command)
	req.Verb = verb
	words, all := scanArgs(&req, withoutVerb(command, at))
	if all || everyNamespace(verb, command, at) { // kubectl's -A wins over any -n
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

// withoutVerb is command less the verb at index at, so flags written before
// the verb are read too.
func withoutVerb(command []string, at int) []string {
	if at >= len(command) {
		return command
	}
	return append(append([]string{}, command[:at]...), command[at+1:]...)
}

// everyNamespace reports a command that acts in every namespace whatever its
// flags: drain evicts pods anywhere, and cluster-info dump reads objects and
// logs across namespaces, so only a role on every namespace may run them.
func everyNamespace(verb string, command []string, at int) bool {
	return verb == "drain" || (verb == "cluster-info" && kubeargs.MaySubcommand(command[at+1:], "dump"))
}

// argWords are the words of a command that may name objects: its positional
// words, and flag values that may name one (the value an unknown flag took, or
// --from's, which set env and create job read an object from).
// hid is set when an unknown flag took a word before the resource: that word
// may be the resource, under a name kbridge cannot read (such as secrets.v1.).
// flags are the long flag names given, without any "=value".
type argWords struct {
	positional, refs, flags []string
	hid                     bool
}

// scanArgs sets req.Namespace from the namespace flags and returns the words
// that may name objects and whether -A was given. A flag value is never taken
// for a positional word: "get -l pods secrets" reads secrets.
func scanArgs(req *AccessRequest, args []string) (w argWords, all bool) {
	for i := 0; i < len(args); i++ {
		a, next := args[i], ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		switch {
		case a == "--" && kubeargs.EndsFlags(args[:i], req.Verb):
			if !kubeargs.IsContainerVerb(req.Verb) { // kubectl reads the rest as resources, not flags
				w.positional = append(w.positional, args[i+1:]...)
			}
			return w, all
		case !strings.HasPrefix(a, "-"):
			w.positional = append(w.positional, a)
		case a == "--all-namespaces":
			all = true
		case a == "--namespace":
			req.Namespace = next
			i++
		case strings.HasPrefix(a, "--namespace="):
			req.Namespace = strings.TrimPrefix(a, "--namespace=")
		case a == "--from":
			w.refs = append(w.refs, next)
			i++
		case strings.HasPrefix(a, "--from="):
			w.refs = append(w.refs, strings.TrimPrefix(a, "--from="))
		case strings.HasPrefix(a, "--"):
			name, _, _ := strings.Cut(a, "=")
			w.flags = append(w.flags, name)
			if kubeargs.TakesValue(a) {
				i++
			} else if beforeResource(req.Verb, w.positional) && unknownTakesNext(a, next) {
				req.FlagHidResource, w.hid = true, true
				w.refs = append(w.refs, next)
				i++
			}
		default:
			ns, clusterAll, takesNext := shortFlag(a, next, req.Verb)
			all = all || clusterAll
			if ns != "" {
				req.Namespace = ns
			}
			if takesNext {
				i++
			}
		}
	}
	return w, all
}

// beforeResource reports whether no resource word has been read yet: none, or
// only the subcommand of a verb that takes one.
func beforeResource(verb string, positional []string) bool {
	return len(positional) == 0 || (len(positional) == 1 && subcommands[verb] != nil)
}

// unknownTakesNext fails closed on a long flag kbridge does not know: before
// the resource it is read as taking a value, so "get --sort-by pods secrets"
// reads secrets. It never takes a flag, so "--no-headers -n dev" keeps -n.
func unknownTakesNext(flag, next string) bool {
	return !strings.Contains(flag, "=") && !kubeargs.IsBoolFlag(flag) && next != "" && !strings.HasPrefix(next, "-")
}

// shortFlag reads a single-dash cluster such as -n, -nteam-b, -n=x or -itn:
// the namespace it sets, whether it holds -A, and whether its value letter
// takes the next token.
func shortFlag(tok, next, verb string) (ns string, all, takesNext bool) {
	for i := 1; i < len(tok); i++ {
		c := tok[i]
		all = all || c == 'A'
		takes := kubeargs.TakesValue("-"+string(c)) || (c == 'p' && verb == "patch") // patch -p is --patch
		if (c == 'f' && verb == "logs") || !takes {
			continue // logs -f is --follow
		}
		value := strings.TrimPrefix(tok[i+1:], "=")
		takesNext = tok[i+1:] == ""
		if takesNext {
			value = next
		}
		if c == 'n' {
			ns = value
		}
		return ns, all, takesNext
	}
	return "", all, false
}

// accessRequests lists every check a command needs: each resource it names in
// the flag namespace, plus, when the command reads its stdin with -f -
// (whatever the verb: kb sends -f content as stdin), each namespace the stdin
// manifests name. The flag namespace is skipped only when kubectl surely reads
// stdin and every manifest names its own, since kubectl then never uses it.
func accessRequests(cluster string, req ExecRequest) []AccessRequest {
	base := parseAccessRequests(cluster, req.Command, req.Namespace)
	use := kubeargs.StdinManifest(req.Command)
	if req.Stdin == "" || use == kubeargs.StdinUnread {
		return base // kubectl ignores stdin it does not read, so it moves no check
	}
	namespaces, unnamed := manifestNamespaces([]byte(req.Stdin))
	unnamed = unnamed || use == kubeargs.StdinMaybeRead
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

// manifestNamespaces returns the distinct metadata.namespace values of the
// objects in stdin's YAML documents, a List's items included, and whether any
// object lacks one or none was found. A document that does not decode is
// counted as lacking one; at a syntax error it stops: kubectl rejects bad YAML.
func manifestNamespaces(stdin []byte) (namespaces []string, unnamed bool) {
	dec := yaml.NewDecoder(bytes.NewReader(stdin))
	seen := map[string]bool{}
	add := func(ns string) {
		if !seen[ns] {
			seen[ns] = true
			namespaces = append(namespaces, ns)
		}
	}
	for {
		var doc manifestDoc
		err := dec.Decode(&doc)
		var typeErr *yaml.TypeError
		if err != nil && !errors.As(err, &typeErr) {
			return namespaces, unnamed || len(namespaces) == 0 || !errors.Is(err, io.EOF)
		}
		unnamed = doc.namespaces(add) || unnamed || err != nil
	}
}

// manifestDoc is one object of a manifest; a kind ending in List holds items.
type manifestDoc struct {
	Kind     string
	Metadata struct{ Namespace string }
	Items    []manifestDoc
}

// namespaces adds the namespaces d's objects name and reports whether one
// names none. A List's own namespace is added too, though kubectl ignores it.
func (d manifestDoc) namespaces(add func(string)) (unnamed bool) {
	if d.Metadata.Namespace != "" {
		add(d.Metadata.Namespace)
	}
	if !strings.HasSuffix(d.Kind, "List") {
		return d.Metadata.Namespace == ""
	}
	for _, item := range d.Items {
		unnamed = item.namespaces(add) || unnamed
	}
	return unnamed
}
