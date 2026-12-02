package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/spf13/cobra"
	"github.com/why-xn/kbridge/internal/kubeargs"
)

// Default timeout for kubectl commands (5 minutes)
const defaultKubectlTimeout = 5 * time.Minute

// kubectlCmd represents the kubectl command
var kubectlCmd = &cobra.Command{
	Use:   "kubectl [args...]",
	Short: "Execute kubectl commands on the selected cluster",
	Long: `Execute kubectl commands on the currently selected Kubernetes cluster.

All arguments are passed through to kubectl on the remote cluster.

Examples:
  kb kubectl get pods
  kb kubectl get pods -n kube-system
  kb kubectl describe node my-node
  kb kubectl logs my-pod -f`,
	DisableFlagParsing: true,
	RunE:               runKubectl,
}

// kCmd is an alias for kubectl
var kCmd = &cobra.Command{
	Use:   "k [args...]",
	Short: "Alias for kubectl",
	Long: `Alias for the kubectl command.

All arguments are passed through to kubectl on the remote cluster.

Examples:
  kb k get pods
  kb k get svc -A`,
	DisableFlagParsing: true,
	RunE:               runKubectl,
}

func init() {
	rootCmd.AddCommand(kubectlCmd)
	rootCmd.AddCommand(kCmd)
}

func runKubectl(cmd *cobra.Command, args []string) error {
	// Handle help flag manually since flag parsing is disabled; after "--" it is a
	// container command's (kb exec web -- ls -h).
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "-h" || arg == "--help" {
			return kubectlHelp(cmd, args)
		}
	}

	// --reason is ours, not kubectl's: strip it before the command travels.
	reason, args := extractReason(args)

	// Check if this is an edit command - handle specially
	if isEditCommand(args) {
		return runKubectlEdit(args, reason)
	}

	// What the control plane would refuse as kubectl cannot read it is refused here,
	// before any local file is read.
	line, err := kubeargs.Parse(args)
	if err != nil {
		return lineRefusal(err)
	}

	// Interactive exec (-i/-t) needs a bidirectional stream, not the one-shot path.
	if tgt, ok, err := parseExecArgs(args); ok {
		if err != nil {
			return err
		}
		tgt.reason = reason
		return execInteractiveFromConfig(tgt)
	}

	// Port-forward needs a bidi HTTP/2 stream with per-connection multiplexing.
	if tgt, ok, err := parsePortForwardArgs(args); ok {
		if err != nil {
			return err
		}
		tgt.reason = reason
		return portForwardFromConfig(tgt)
	}

	// Check control plane URL
	controlPlaneURL, err := requireURL()
	if err != nil {
		return err
	}

	// Check current cluster
	selected := currentCluster()
	if selected == "" {
		return errNoCluster()
	}

	namespace := flagNamespace(line)

	// Stream long-lived follow/watch commands via chunked HTTP.
	if isStreamingCommand(line) {
		return runStreamingKubectl(controlPlaneURL, selected, args, line, namespace, reason)
	}

	// Local manifests (-f file/dir/-) are read here and sent as stdin.
	args, manifests, parts, err := localManifests(args, os.Stdin)
	if err != nil {
		return err
	}

	// Create client with longer timeout for command execution
	client := newAuthenticatedClientWithTimeout(controlPlaneURL, commandTimeout()+10*time.Second)
	client.SetReason(reason)

	// Execute the command
	timeout := int(commandTimeout().Seconds())
	var resp *ExecResponse
	if parts != nil {
		resp, err = client.ExecCommandWithStdin(selected, args, namespace, timeout, string(manifests))
		err = parts.locate(err)
	} else {
		resp, err = client.ExecCommand(selected, args, namespace, timeout)
	}
	if err != nil {
		return err
	}

	resp.print()

	// Print error message if present
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "Error: %s\n", safeText(resp.Error))
	}

	// Exit with the same code as the remote kubectl
	if resp.ExitCode != 0 {
		return exitCode(exitStatus(int(resp.ExitCode)))
	}

	return nil
}

// kbForms are the verbs kb runs in a form of its own, with the flags it takes.
var kbForms = map[string]string{
	"port-forward": "Usage: " + pfUsage + "\n\nListens on 127.0.0.1, or on --address (IP addresses or localhost, comma separated),\n" +
		"and tunnels each connection to the pod through the control plane. PORT is LOCAL:REMOTE, :REMOTE or REMOTE.",
	"exec":   "Usage: " + execUsage + " (interactive)\n   or: kb exec [-n NAMESPACE] [-c CONTAINER] POD -- COMMAND... (one-shot)",
	"attach": "Usage: " + attachUsage,
}

// kubectlHelp prints kb's own form of a verb it runs its own way, else kb's
// kubectl help; kubectl's per-verb flags are in its reference.
func kubectlHelp(cmd *cobra.Command, args []string) error {
	verb, _ := kubeargs.VerbAt(args)
	if form, ok := kbForms[verb]; ok {
		fmt.Fprintln(cmd.OutOrStdout(), form)
		return nil
	}
	if verb != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "kb runs kubectl %s on the selected cluster; its flags: %s\n\n", verb, kubeargs.FlagsURL([]string{verb}))
	}
	return cmd.Help()
}

// print writes kubectl's stdout to stdout and its stderr to stderr.
func (r *ExecResponse) print() {
	if len(r.OutputBytes) > 0 {
		os.Stdout.Write(r.OutputBytes) //nolint:errcheck
	} else {
		fmt.Print(r.Output)
	}
	fmt.Fprint(os.Stderr, r.Stderr)
}

// runStreamingKubectl streams a follow/watch command and exits with the remote
// kubectl's exit code, so failures are not reported as success.
func runStreamingKubectl(controlPlaneURL, cluster string, args []string, line kubeargs.Line, namespace, reason string) error {
	if _, sources := filenameFlags(args, line); len(sources) > 0 {
		return fmt.Errorf("watching resources given with -f is not supported; name the resources instead")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	client := newAuthenticatedClient(controlPlaneURL)
	client.SetReason(reason)
	code, err := client.StreamCommand(ctx, cluster, args, namespace, os.Stdout)
	if err != nil {
		return err
	}
	if code != 0 {
		return exitCode(exitStatus(code))
	}
	return nil
}

// exitStatus maps a remote exit code to the CLI's: a command that never ran
// (connector disconnected, exec failure) reports -1, which is an error like any other.
func exitStatus(code int) int {
	if code < 0 {
		return 1
	}
	return code
}

// isStreamingCommand reports whether a line uses a follow/watch flag and should be
// streamed rather than run one-shot: --watch, --watch-only, or logs --follow.
// logs -f is --follow; for every other verb it is --filename.
func isStreamingCommand(line kubeargs.Line) bool {
	return flagSet(line, "--watch") || flagSet(line, "--watch-only") || (line.Verb() == "logs" && flagSet(line, "--follow"))
}

// runKubectlEdit handles the kubectl edit command using a local editor workflow.
func runKubectlEdit(args []string, reason string) error {
	handler, err := NewEditHandler(args)
	if err != nil {
		return err
	}
	handler.SetReason(reason)
	return handler.Execute()
}

// flagNamespace returns the namespace kubectl's own -n/--namespace sets, last one winning:
// none after a real "--", which belongs to a container command or names resources.
func flagNamespace(line kubeargs.Line) string {
	ns := ""
	for _, f := range line.Flags {
		if f.Name == "--namespace" {
			ns = f.Value
		}
	}
	return ns
}
