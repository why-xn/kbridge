package cli

import (
	"io"
	"os"

	"github.com/spf13/cobra"
	"github.com/why-xn/kbridge/internal/version"
)

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:   "kb",
	Short: "Run kubectl on remote clusters through the kbridge control plane",
	Long: `kb is the kbridge command-line interface for managing and accessing
multiple Kubernetes clusters through a control plane.

kubectl by default: any command that is not a kbridge management command is run
as kubectl on the selected cluster. Management commands are login, logout,
status, whoami, clusters, policy, request, grants, and admin.

  kb get pods -A            # runs kubectl on the active cluster
  kb logs -f deploy/api     # streaming works too
  kb clusters use prod      # management command
  kb admin users list       # management command
  kb delete ns old --reason "INC-4521"   # justify a guarded command
  kb request prod-eu --duration 2h --reason "INC-4521"   # ask for access

Use 'kb kubectl ...' (or 'kb k ...') to force kubectl explicitly.

Environment:
  --cluster <name>        cluster for this command; beats KBRIDGE_CLUSTER
  KBRIDGE_URL             control plane URL
  KBRIDGE_TOKEN           user token for an AI agent or CI job: no kb login
  KBRIDGE_TOKEN_FILE      file that holds the user token
  KBRIDGE_CLUSTER         cluster for every command in this shell
  KBRIDGE_CLI_CONFIG      config file, instead of ~/.kbridge/config.yaml
  KBRIDGE_TIMEOUT         bound for one-shot commands, 1s to 5m
  KBRIDGE_ERROR_FORMAT    json: a failure is one JSON object on stderr

Exit codes: kubectl's own when the command ran; when kbridge stopped it:
  10 usage                fix the command or setting; do not retry unchanged
  11 unauthenticated      no token, or it is wrong, expired or revoked
  12 denied               the kbridge policy does not allow it
  13 refused              a rule for everyone; fix what the message names
  14 cluster_unavailable  unknown cluster, or its connector is not connected
  15 timeout              the command ran out of time
  16 unavailable          the control plane cannot be reached or failed

Running kb unattended (AI agents, CI): https://github.com/why-xn/kbridge/blob/master/docs/agents.md`,
	Version: version.String(),
	// Execute prints the error once; cobra would print it again with usage.
	SilenceErrors: true,
	SilenceUsage:  true,
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
func Execute() {
	// kubectl-by-default: rewrite the arguments so non-management commands are
	// dispatched to kubectl. See rewriteArgs.
	os.Exit(run(os.Args[1:], os.LookupEnv, os.Stderr))
}

// run resolves the invocation's settings, then dispatches and executes it.
func run(args []string, lookup func(string) (string, bool), stderr io.Writer) int {
	s, rest, err := loadSettings(args, lookup)
	if err != nil {
		format, _ := lookup("KBRIDGE_ERROR_FORMAT")
		active = settings{JSONErrors: format == "json"}
		return report(err, stderr)
	}
	active = s
	return execute(rewriteArgs(rest), stderr)
}

// execute runs the root command with args and returns the process exit code.
func execute(args []string, stderr io.Writer) int {
	rootCmd.SetArgs(args)
	rootCmd.SetErr(stderr)
	return report(rootCmd.Execute(), stderr)
}

func init() {
	cobra.OnInitialize(initConfig, warnCleartextCredential)

	// Declared so cobra adds no -v shorthand: kubectl owns -v for verbosity.
	rootCmd.Flags().Bool("version", false, "version for kb")

	// Add version flag template
	rootCmd.SetVersionTemplate("kb version {{.Version}}\n")
}
