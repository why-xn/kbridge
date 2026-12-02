// Package kubeargs refuses kubectl arguments the connector must not run.
package kubeargs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var connectionFlags = []string{"-s", "--server", "--token", "--kubeconfig", "--context", "--cluster",
	"--user", "--as", "--as-group", "--as-uid", "--username", "--password",
	"--certificate-authority", "--client-certificate", "--client-key",
	"--insecure-skip-tls-verify", "--tls-server-name", "--cache-dir"}
var fileFlags = []string{"-k", "--kustomize", "--from-file", "--from-env-file", "--cert", "--key",
	"--patch-file", "--template", "--profile", "--profile-output", "--custom"}
var refusedVerbs = map[string]bool{"cp": true, "proxy": true, "plugin": true, "config": true, "kustomize": true}

// containerVerbs pass the arguments after a real "--" to a container command, not to kubectl.
var containerVerbs = map[string]bool{"exec": true, "attach": true, "run": true, "debug": true}

// boolFlags are the boolean flags of each container-command verb at kubectl v1.31.0 (`kubectl <verb> --help`).
// Any other flag written without "=" just before "--" takes "--" as its value.
var boolFlags = map[string][]string{
	"exec":   {"-i", "--stdin", "-t", "--tty", "-q", "--quiet"},
	"attach": {"-i", "--stdin", "-t", "--tty", "-q", "--quiet"},
	"run": {"-i", "--stdin", "-t", "--tty", "-q", "--quiet", "-R", "--recursive", "--allow-missing-template-keys",
		"--attach", "--command", "--expose", "--force", "--leave-stdin-open", "--privileged", "--rm",
		"--save-config", "--show-managed-fields", "--wait"},
	"debug": {"-i", "--stdin", "-t", "--tty", "-q", "--quiet", "--arguments-only", "--attach",
		"--keep-annotations", "--keep-init-containers", "--keep-labels", "--keep-liveness", "--keep-readiness",
		"--keep-startup", "--replace", "--same-node", "--share-processes"},
}

var shortValueFlags = map[byte]bool{'n': true, 'o': true, 'l': true, 'c': true, 'L': true, 'v': true} // -v is --v, the log level

// globalValueFlags and globalBoolFlags are kubectl's global options at v1.31.0 (`kubectl options`).
// Before the verb, cobra lets any other --flag written without "=" take the next token, which hides the verb.
var globalValueFlags = []string{"--as", "--as-group", "--as-uid", "--cache-dir", "--certificate-authority",
	"--client-certificate", "--client-key", "--cluster", "--context", "--kubeconfig", "--log-flush-frequency",
	"--namespace", "--password", "--profile", "--profile-output", "--request-timeout", "--server",
	"--tls-server-name", "--token", "--user", "--username", "--v", "--vmodule"}
var globalBoolFlags = []string{"--disable-compression", "--insecure-skip-tls-verify", "--match-server-version",
	"--warnings-as-errors"}

func connErr(flag string) error {
	return fmt.Errorf("flag %s is not allowed: kbridge manages the cluster connection", flag)
}

func fileErr(flag string) error {
	return fmt.Errorf("flag %s is not allowed: the connector does not read local files; build the object locally with 'kubectl create ... --dry-run=client -o yaml' and send it with 'kb apply -f -'", flag)
}

// outputFileErr refuses -o <kind>-file=... with the inline form that would work.
func outputFileErr(flag, val string) error {
	kind, _, _ := strings.Cut(strings.TrimPrefix(val, "="), "=")
	return fmt.Errorf("flag %s %s is not allowed: the connector does not read local files; write the template inline with -o %s='...'", flag, kind, strings.TrimSuffix(kind, "-file"))
}

// Check refuses kubectl arguments that change the connection, read local files,
// or run verbs that act on the connector's own environment. It never parses manifests.
// A "--" a flag could take as its value is refused for every verb, since the policy reads the
// namespace only before a real "--". A real "--" ends the check only for a container-command verb.
func Check(args []string) error {
	verb, at, err := verbOf(args)
	if err != nil {
		return err
	}
	if refusedVerbs[verb] {
		return fmt.Errorf("kubectl %s is not supported through kbridge", verb)
	}
	if verb == "edit" { // kb edit fetches, edits locally and applies; it never sends this verb
		return fmt.Errorf("kubectl edit is not supported through kbridge: it would start an editor on the connector; " +
			"use kb edit, which edits on your machine, or kb apply -f - without a terminal")
	}
	if verb != "" {
		if err := checkSubcommand(verb, args[at+1:]); err != nil {
			return err
		}
	}
	for i, tok := range args {
		if tok == "--" {
			if err := checkTerminator(args[:i], verb); err != nil || containerVerbs[verb] {
				return err
			}
		}
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		if err := checkToken(tok, next, verb); err != nil {
			return err
		}
	}
	return nil
}

// verbOf returns the first positional token, skipping flags and their values the way cobra does,
// and refuses a flag before it that cobra would let swallow the verb.
func verbOf(args []string) (string, int, error) {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch {
		case !strings.HasPrefix(tok, "-"):
			return tok, i, nil
		case tok == "--" || strings.Contains(tok, "=") || slices.Contains(globalBoolFlags, tok):
		case takesNext(tok):
			i++
		case strings.HasPrefix(tok, "--"):
			return "", 0, fmt.Errorf("flag %s must come after the command or be written as %s=<value>", tok, tok)
		}
	}
	return "", len(args), nil
}

// refusedSubcommands act past kbridge's policy, or on the connector itself: create token returns a
// cluster credential, and apply edit-last-applied starts an editor on the connector.
var refusedSubcommands = map[string]map[string]string{
	"create": {"token": "it returns a service account token, a cluster credential, and kbridge never hands a user one"},
	"apply":  {"edit-last-applied": "it would start an editor on the connector; use kb edit, which edits on your machine"},
}

// VerbAt returns the verb of args and its index, skipping flags before it as cobra does; "" and
// len(args) when there is none.
func VerbAt(args []string) (string, int) {
	verb, at, _ := verbOf(args)
	return verb, at
}

// checkSubcommand refuses a refused subcommand of verb wherever cobra could find it in rest.
func checkSubcommand(verb string, rest []string) error {
	for sub, why := range refusedSubcommands[verb] {
		if MaySubcommand(rest, sub) {
			return fmt.Errorf("kubectl %s %s is not supported through kbridge: %s", verb, sub, why)
		}
	}
	return nil
}

// MaySubcommand reports whether sub may be the subcommand in rest: the first word that is not a
// flag's value. Any word right after a flag written without "=" may be its value, so the search
// goes on past it: this fails closed.
func MaySubcommand(rest []string, sub string) bool {
	maybeValue := false
	for _, tok := range rest {
		switch {
		case strings.HasPrefix(tok, "-"):
			maybeValue = !strings.Contains(tok, "=") && !IsBoolFlag(tok)
		case tok == sub:
			return true
		case !maybeValue:
			return false
		default:
			maybeValue = false
		}
	}
	return false
}

// checkTerminator refuses a "--" that the flag just before it would take as its value.
func checkTerminator(before []string, verb string) error {
	if len(before) == 0 {
		return nil
	}
	if flag := swallower(before[len(before)-1], verb); flag != "" {
		return fmt.Errorf("flag %s must be written as %s=<value> before --", flag, flag)
	}
	return nil
}

// IsContainerVerb reports whether verb passes the words after a real "--" to a container command.
// Every other verb takes them as ordinary arguments: kubectl reads them as resources, never as flags.
func IsContainerVerb(verb string) bool {
	return containerVerbs[verb]
}

// EndsFlags reports whether a "--" after before is real: no flag just before it takes it as its value.
func EndsFlags(before []string, verb string) bool {
	return checkTerminator(before, verb) == nil
}

// swallower returns the flag in tok that would take the next token as its value, or "".
func swallower(tok, verb string) string {
	switch {
	case strings.HasPrefix(tok, "--"):
		if !strings.Contains(tok, "=") && !slices.Contains(boolFlags[verb], tok) {
			return tok
		}
	case len(tok) > 1 && tok[0] == '-':
		return shortSwallower(tok, verb)
	}
	return ""
}

// shortSwallower finds the first non-boolean letter of a cluster; it takes the next token only when it is last.
func shortSwallower(tok, verb string) string {
	for i := 1; i < len(tok); i++ {
		if f := "-" + string(tok[i]); !slices.Contains(boolFlags[verb], f) {
			if i == len(tok)-1 {
				return f
			}
			return ""
		}
	}
	return ""
}

// takesNext reports whether cobra gives tok the next token: any two-letter short flag, or a global value option.
func takesNext(tok string) bool {
	return (len(tok) == 2 && tok[1] != '-') || slices.Contains(globalValueFlags, tok)
}

func checkToken(tok, next, verb string) error {
	switch {
	case strings.HasPrefix(tok, "--"):
		return checkLongFlag(tok, next)
	case len(tok) > 1 && tok[0] == '-':
		return walkShortCluster(tok, next, verb)
	}
	return nil
}

func checkLongFlag(tok, next string) error {
	name, val, hasValue := strings.Cut(tok, "=")
	if !hasValue {
		val = next
	}
	switch {
	case slices.Contains(connectionFlags, name):
		return connErr(name)
	case slices.Contains(fileFlags, name):
		return fileErr(name)
	case name == "--filename":
		return checkFilename(val)
	case name == "--edit" && !(hasValue && isFalse(val)): // create --edit, replace --edit
		return fmt.Errorf("flag --edit is not allowed: it would start an editor on the connector; " +
			"use kb edit, which edits on your machine, or edit the manifest locally and send it with kb apply -f -")
	case name == "--output-directory":
		return fmt.Errorf("flag --output-directory is not allowed: the connector does not write local files; " +
			"without it cluster-info dump prints to stdout")
	case name == "--raw":
		return fmt.Errorf("flag --raw is not allowed: it sends a request to any API path, past kbridge's policy; " +
			"use the kubectl command for the object instead, such as 'kb get pods -n <namespace>'")
	case name == "--output" && strings.Contains(val, "-file="):
		return outputFileErr(name, val)
	}
	return nil
}

// isFalse reports a boolean flag value that pflag reads as false.
func isFalse(val string) bool {
	b, err := strconv.ParseBool(val)
	return err == nil && !b
}

func checkFilename(val string) error {
	if val != "-" {
		return fmt.Errorf(`-f only accepts "-" on the connector: the kb CLI uploads local files and URLs`)
	}
	return nil
}

// walkShortCluster walks a single-dash token letter by letter; a value flag ends the walk.
func walkShortCluster(tok, next, verb string) error {
	for i := 1; i < len(tok); i++ {
		c, rest := tok[i], tok[i+1:]
		if rest == "" {
			rest = next
		}
		switch {
		case c == 'f' && verb == "logs":
		case c == 'f':
			return checkFilename(rest)
		case c == 'o' && strings.Contains(rest, "-file="):
			return outputFileErr("-o", rest)
		case shortValueFlags[c]:
			return nil
		case slices.Contains(connectionFlags, "-"+string(c)):
			return connErr("-" + string(c))
		case slices.Contains(fileFlags, "-"+string(c)):
			return fileErr("-" + string(c))
		}
	}
	return nil
}

// longValueFlags are the long forms of the short value letters, and long flags that take a value on
// every verb that has them (kubectl v1.30 help); kubectl refuses them on any other verb. The policy
// treats any other long flag before the resource as a value flag, unless IsBoolFlag knows it, and
// also checks that value if it names a resource.
var longValueFlags = []string{"--output", "--selector", "--container", "--label-columns", "--filename", "--image",
	"--timeout", "--sort-by", "--field-selector", "--for", "--replicas", "--to-revision", "--revision",
	"--chunk-size", "--type", "--patch", "--subresource", "--grace-period", "--current-replicas"}

// commonBoolFlags are boolean on every verb that has them (kubectl v1.30 help). --containers is not:
// it is boolean for top pod and takes a value for set env.
var commonBoolFlags = []string{"--all", "--no-headers", "--show-kind", "--show-labels", "--watch", "--ignore-not-found",
	"--expose", "--resolve", "--force"}

// TakesValue reports whether flag, written without "=", takes the next token as its value.
// A short cluster takes it when its first value letter is its last, as in -itn.
func TakesValue(flag string) bool {
	switch {
	case strings.Contains(flag, "=") || slices.Contains(globalBoolFlags, flag):
		return false
	case strings.HasPrefix(flag, "--"):
		return slices.Contains(globalValueFlags, flag) || slices.Contains(longValueFlags, flag) ||
			slices.Contains(connectionFlags, flag) || slices.Contains(fileFlags, flag)
	case len(flag) > 1 && flag[0] == '-':
		for i := 1; i < len(flag); i++ {
			if valueLetter(flag[i]) {
				return i == len(flag)-1
			}
		}
	}
	return false
}

// IsBoolFlag reports whether flag is one of kubectl's boolean global options or commonBoolFlags.
func IsBoolFlag(flag string) bool {
	return slices.Contains(globalBoolFlags, flag) || slices.Contains(commonBoolFlags, flag)
}

func valueLetter(c byte) bool {
	f := "-" + string(c)
	return shortValueFlags[c] || c == 'f' || slices.Contains(connectionFlags, f) || slices.Contains(fileFlags, f)
}

// StdinUse says whether kubectl reads a command's stdin as a manifest.
type StdinUse int

const (
	StdinUnread    StdinUse = iota // nothing reads stdin as a manifest: kubectl ignores it
	StdinRead                      // a -f - that kubectl reads
	StdinMaybeRead                 // a -f - that an unknown flag may take as its value
)

// StdinManifest reports whether kubectl reads stdin as a manifest: -f -, -f=-, -f-, --filename -,
// --filename=- or a short cluster such as -Rf -, before a real "--". A -f a known value flag takes
// is that flag's value; one an unknown flag may take could be either, which the caller checks both ways.
func StdinManifest(args []string) StdinUse {
	verb, _, _ := verbOf(args)
	use, maybeValue := StdinUnread, false
	for i := 0; i < len(args); i++ {
		tok, next := args[i], ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		if tok == "--" && EndsFlags(args[:i], verb) {
			break
		}
		if value, ok := filenameValue(tok, next, verb); ok && value == "-" {
			if !maybeValue {
				return StdinRead
			}
			use = StdinMaybeRead
		}
		maybeValue = false
		switch {
		case tok == "-" || !strings.HasPrefix(tok, "-"):
		case TakesValue(tok):
			i++
		case swallower(tok, verb) != "" && !IsBoolFlag(tok):
			maybeValue = true
		}
	}
	return use
}

// filenameValue returns the value tok gives -f or --filename, taking next when tok ends in the flag.
func filenameValue(tok, next, verb string) (string, bool) {
	switch {
	case tok == "--filename":
		return next, true
	case strings.HasPrefix(tok, "--filename="):
		return strings.TrimPrefix(tok, "--filename="), true
	case strings.HasPrefix(tok, "--") || len(tok) < 2 || tok[0] != '-':
		return "", false
	}
	for i := 1; i < len(tok); i++ {
		switch c := tok[i]; {
		case c == 'f' && verb != "logs" && tok[i+1:] == "":
			return next, true
		case c == 'f' && verb != "logs":
			return strings.TrimPrefix(tok[i+1:], "="), true
		case valueLetter(c):
			return "", false
		}
	}
	return "", false
}
