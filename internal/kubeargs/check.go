// Package kubeargs reads kubectl command lines the way kubectl does, and refuses the
// arguments the connector must not run.
package kubeargs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var connectionFlags = []string{"--server", "--token", "--kubeconfig", "--context", "--cluster",
	"--user", "--as", "--as-group", "--as-uid", "--username", "--password",
	"--certificate-authority", "--client-certificate", "--client-key",
	"--insecure-skip-tls-verify", "--tls-server-name", "--cache-dir"}
var fileFlags = []string{"--kustomize", "--from-file", "--from-env-file", "--cert", "--key",
	"--patch-file", "--template", "--profile", "--profile-output", "--custom"}
var refusedVerbs = map[string]bool{"cp": true, "proxy": true, "plugin": true, "config": true, "kustomize": true}

// containerVerbs pass the arguments after a real "--" to a container command, not to kubectl.
var containerVerbs = map[string]bool{"exec": true, "attach": true, "run": true, "debug": true}

// refusedSubcommands act past kbridge's policy, or on the connector itself: create token returns a
// cluster credential, and apply edit-last-applied starts an editor on the connector.
var refusedSubcommands = map[string]map[string]string{
	"create": {"token": "it returns a service account token, a cluster credential, and kbridge never hands a user one"},
	"apply":  {"edit-last-applied": "it would start an editor on the connector; use kb edit, which edits on your machine"},
}

func connErr(flag string) error {
	return fmt.Errorf("flag %s is not allowed: kbridge manages the cluster connection", flag)
}

func fileErr(flag string) error {
	return fmt.Errorf("flag %s is not allowed: the connector does not read local files; build the object locally with 'kubectl create ... --dry-run=client -o yaml' and send it with 'kb apply -f -'", flag)
}

// outputFileErr refuses -o <kind>-file=... with the inline form that would work.
func outputFileErr(flag, val string) error {
	kind, _, _ := strings.Cut(val, "=")
	return fmt.Errorf("flag %s %s is not allowed: the connector does not read local files; write the template inline with -o %s='...'", flag, kind, strings.TrimSuffix(kind, "-file"))
}

// Check refuses a command line kubectl v1.31 would not run or would read in a way kbridge
// cannot follow (see Parse), and arguments that change the connection, read local files, or
// run verbs that act on the connector's own environment. It never parses manifests.
// port-forward and attach are refused: each runs only on its own path (CheckPortForward,
// CheckInteractive), since on any other it never ends and holds the cluster's queue.
func Check(args []string) error { return check(args, "") }

// CheckPortForward is Check for the kubectl port-forward line the port-forward path builds.
func CheckPortForward(args []string) error { return check(args, "port-forward") }

// CheckInteractive is Check for the exec or attach line the interactive path builds.
func CheckInteractive(args []string) error { return check(args, "attach") }

// check refuses args; own is the long-running verb the calling path exists for, "" for none.
func check(args []string, own string) error {
	line, err := Parse(args)
	if err := checkPath(line.Path, own); err != nil {
		return err
	}
	if err != nil {
		return err
	}
	for _, f := range line.Flags {
		if err := checkFlag(f, written(f, args)); err != nil {
			return err
		}
	}
	return nil
}

// checkPath refuses the verbs and subcommands kbridge does not run.
func checkPath(path []string, own string) error {
	verb := ""
	if len(path) > 0 {
		verb = path[0]
	}
	switch {
	case verb == "cp":
		return fmt.Errorf("kubectl cp is not supported through kbridge: to copy a file out, run 'kb exec -i POD -- cat FILE > FILE'")
	case refusedVerbs[verb]:
		return fmt.Errorf("kubectl %s is not supported through kbridge", verb)
	case verb == "edit": // kb edit fetches, edits locally and applies; it never sends this verb
		return fmt.Errorf("kubectl edit is not supported through kbridge: it would start an editor on the connector; " +
			"use kb edit, which edits on your machine, or kb apply -f - without a terminal")
	case verb == "port-forward" && own != "port-forward":
		return fmt.Errorf("kubectl port-forward runs only as 'kb port-forward POD [LOCAL:]REMOTE...', which listens on your machine")
	case verb != "port-forward" && own == "port-forward":
		return fmt.Errorf("the port-forward path runs only kubectl port-forward, not %q", verb)
	case verb == "attach" && own != "attach":
		return fmt.Errorf("kubectl attach runs only as 'kb attach -i POD', which stays attached until you stop it; " +
			"to watch a container's output, use 'kb logs -f POD'")
	case len(path) > 1 && refusedSubcommands[verb][path[1]] != "":
		return fmt.Errorf("kubectl %s %s is not supported through kbridge: %s", verb, path[1], refusedSubcommands[verb][path[1]])
	}
	return nil
}

// written is the flag as the user wrote it: -f, or --filename.
func written(f Flag, args []string) string {
	if f.Off > 0 {
		return "-" + string(args[f.At][f.Off])
	}
	return f.Name
}

func checkFlag(f Flag, as string) error {
	switch {
	case slices.Contains(connectionFlags, f.Name):
		return connErr(as)
	case slices.Contains(fileFlags, f.Name):
		return fileErr(as)
	case f.Next && f.Value == "--": // the policy reads flags only before a real "--"
		return fmt.Errorf("flag %s must be written as %s=<value> before --", as, as)
	case f.Name == "--filename" && f.Value != "-":
		return fmt.Errorf(`-f only accepts "-" on the connector: the kb CLI uploads local files and URLs`)
	case f.Name == "--edit" && !(f.HasValue && isFalse(f.Value)): // create --edit, replace --edit
		return fmt.Errorf("flag --edit is not allowed: it would start an editor on the connector; " +
			"use kb edit, which edits on your machine, or edit the manifest locally and send it with kb apply -f -")
	case f.Name == "--output-directory":
		return fmt.Errorf("flag --output-directory is not allowed: the connector does not write local files; " +
			"without it cluster-info dump prints to stdout")
	case f.Name == "--raw":
		return fmt.Errorf("flag --raw is not allowed: it sends a request to any API path, past kbridge's policy; " +
			"use the kubectl command for the object instead, such as 'kb get pods -n <namespace>'")
	case f.Name == "--output" && strings.Contains(f.Value, "-file="):
		return outputFileErr(as, f.Value)
	}
	return nil
}

// isFalse reports a boolean flag value that pflag reads as false.
func isFalse(val string) bool {
	b, err := strconv.ParseBool(val)
	return err == nil && !b
}

// VerbAt returns the verb of args and its index; "" and len(args) when there is none.
func VerbAt(args []string) (string, int) {
	line, _ := Parse(args)
	return line.Verb(), line.VerbAt
}

// IsContainerVerb reports whether verb passes the words after a real "--" to a container command.
// Every other verb takes them as ordinary arguments: kubectl reads them as resources, never as flags.
func IsContainerVerb(verb string) bool {
	return containerVerbs[verb]
}

// StdinManifest reports whether kubectl reads its stdin as a manifest: a -f - or --filename=-
// in any form, under a command whose -f is --filename (logs -f is --follow). A line Parse
// refuses counts as reading it, so a caller that checks the manifest fails closed.
func StdinManifest(args []string) bool {
	line, err := Parse(args)
	if err != nil {
		return true
	}
	for _, f := range line.Flags {
		if f.Name == "--filename" && f.Value == "-" {
			return true
		}
	}
	return false
}
