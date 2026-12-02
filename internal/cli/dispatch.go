package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/why-xn/kbridge/internal/kubeargs"
)

// managementCommands are the first-argument words that select a kbridge
// management subcommand rather than a remote kubectl invocation. Everything not
// in this set is treated as a kubectl command (kubectl-by-default), so
// `kb get pods` runs kubectl while `kb admin users list` runs the admin command.
var managementCommands = map[string]bool{
	"admin":      true,
	"clusters":   true,
	"cluster":    true, // alias for "clusters"
	"login":      true,
	"policy":     true,
	"request":    true,
	"grants":     true,
	"logout":     true,
	"status":     true,
	"whoami":     true,
	"kubectl":    true, // explicit escape hatch
	"k":          true, // explicit escape hatch
	"help":       true, // cobra built-in
	"completion": true, // cobra built-in
}

// rewriteArgs implements kubectl-by-default dispatch. Given the raw CLI
// arguments (os.Args[1:]), it returns the arguments cobra should run: if the
// first argument is a management subcommand, a top-level CLI flag, or a cobra
// internal directive, it is left untouched; otherwise "kubectl" is prepended so
// the whole line is executed as a remote kubectl command.
func rewriteArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}

	first := args[0]

	// Cobra shell-completion machinery (e.g. __complete) must pass through.
	if strings.HasPrefix(first, "__") {
		return args
	}

	if strings.HasPrefix(first, "-") {
		switch first {
		case "-h", "--help", "--version":
			return args
		default:
			// A leading flag that isn't ours (e.g. `kb -n ns get pods`) belongs
			// to kubectl.
			return prependKubectl(args)
		}
	}

	if managementCommands[first] {
		return args
	}
	return prependKubectl(args)
}

func prependKubectl(args []string) []string {
	return append([]string{"kubectl"}, args...)
}

// lineRefusal is the failure for a kubectl line kubeargs.Parse refused. A first
// word that is no kubectl command may be a mistyped kb command, so it suggests
// the closest of each.
func lineRefusal(err error) error {
	var uc *kubeargs.UnknownCommandError
	if !errors.As(err, &uc) {
		return &failure{kindRefused, err.Error()}
	}
	var guesses []string
	for _, g := range []string{kubeargs.Closest(uc.Word, kbCommands()), kubeargs.Closest(uc.Word, kubeargs.Commands())} {
		if q := fmt.Sprintf("%q", "kb "+g); g != "" && !slices.Contains(guesses, q) {
			guesses = append(guesses, q)
		}
	}
	if len(guesses) == 0 {
		return &failure{kindRefused, fmt.Sprintf("unknown command %q: it is neither a kb command nor a kubectl command; run 'kb --help'", uc.Word)}
	}
	return &failure{kindRefused, fmt.Sprintf("unknown command %q: did you mean %s? Run 'kb --help' for kb's own commands", uc.Word, strings.Join(guesses, " or "))}
}

// kbCommands are kb's own commands a user may mistype, without the escape hatches.
func kbCommands() []string {
	var out []string
	for c := range managementCommands {
		if c != "k" && c != "kubectl" {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}
