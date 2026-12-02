package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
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
	// Handle help flag manually since flag parsing is disabled
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return cmd.Help()
		}
	}

	// Check if this is an edit command - handle specially
	if isEditCommand(args) {
		return runKubectlEdit(args)
	}

	// What the control plane would refuse as kubectl cannot read it is refused here,
	// before any local file is read.
	if _, err := kubeargs.Parse(args); err != nil {
		return lineRefusal(err)
	}

	// Interactive exec (-i/-t) needs a bidirectional stream, not the one-shot path.
	if tgt, ok := parseExecArgs(args); ok {
		return execInteractiveFromConfig(tgt)
	}

	// Port-forward needs a bidi HTTP/2 stream with per-connection multiplexing.
	if tgt, ok, err := parsePortForwardArgs(args); ok {
		if err != nil {
			return err
		}
		return portForwardFromConfig(tgt)
	}

	// Check control plane URL
	controlPlaneURL := currentURL()
	if controlPlaneURL == "" {
		return errNoControlPlaneURL()
	}

	// Check current cluster
	selected := currentCluster()
	if selected == "" {
		return errNoCluster()
	}

	namespace := flagNamespace(args)

	// Stream long-lived follow/watch commands via chunked HTTP.
	if isStreamingCommand(args) {
		return runStreamingKubectl(controlPlaneURL, selected, args, namespace)
	}

	// Local manifests (-f file/dir/-) are read here and sent as stdin.
	args, manifests, hasManifests, err := localManifests(args, os.Stdin)
	if err != nil {
		return err
	}

	// Create client with longer timeout for command execution
	client := newAuthenticatedClientWithTimeout(controlPlaneURL, commandTimeout()+10*time.Second)

	// Execute the command
	timeout := int(commandTimeout().Seconds())
	var resp *ExecResponse
	if hasManifests {
		resp, err = client.ExecCommandWithStdin(selected, args, namespace, timeout, string(manifests))
	} else {
		resp, err = client.ExecCommand(selected, args, namespace, timeout)
	}
	if err != nil {
		return err
	}

	// Print output
	if resp.Output != "" {
		fmt.Print(resp.Output)
	}

	// Print error message if present
	if resp.Error != "" {
		fmt.Fprintf(os.Stderr, "Error: %s\n", resp.Error)
	}

	// Exit with the same code as the remote kubectl
	if resp.ExitCode != 0 {
		return exitCode(exitStatus(int(resp.ExitCode)))
	}

	return nil
}

// runStreamingKubectl streams a follow/watch command and exits with the remote
// kubectl's exit code, so failures are not reported as success.
func runStreamingKubectl(controlPlaneURL, cluster string, args []string, namespace string) error {
	if _, sources := splitFilenameFlags(args); len(sources) > 0 {
		return fmt.Errorf("watching resources given with -f is not supported; name the resources instead")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	code, err := newAuthenticatedClient(controlPlaneURL).StreamCommand(ctx, cluster, args, namespace, os.Stdout)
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

// isStreamingCommand reports whether args use a follow/watch flag and should be
// streamed rather than run one-shot. -f means --follow only for logs; for every
// other verb it is --filename.
func isStreamingCommand(args []string) bool {
	follow := kubectlVerb(args) == "logs"
	for _, a := range args {
		switch a {
		case "-w", "--watch", "--watch=true", "--watch-only", "--watch-only=true":
			return true
		case "-f", "--follow", "--follow=true":
			if follow {
				return true
			}
		}
	}
	return false
}

// runKubectlEdit handles the kubectl edit command using a local editor workflow.
func runKubectlEdit(args []string) error {
	handler, err := NewEditHandler(args)
	if err != nil {
		return err
	}

	if err := handler.Execute(); err != nil {
		return err
	}

	return nil
}

// flagNamespace returns the namespace kubectl's own -n/--namespace sets, last one winning.
// Arguments after "--" belong to a container command; the control plane refuses a "--" a
// flag could take as its value, so the first "--" of a command that runs is a real one.
func flagNamespace(args []string) string {
	ns := ""
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return ns
		case a == "-n" || a == "--namespace":
			if i+1 < len(args) {
				ns = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "--namespace="):
			ns = strings.TrimPrefix(a, "--namespace=")
		case strings.HasPrefix(a, "-n"):
			ns = strings.TrimPrefix(a[2:], "=")
		}
	}
	return ns
}
