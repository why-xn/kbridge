package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestExecute_PrintsErrorOnce(t *testing.T) {
	failing := &cobra.Command{Use: "fail-for-test", RunE: func(*cobra.Command, []string) error {
		return errors.New("boom")
	}}
	rootCmd.AddCommand(failing)
	defer rootCmd.RemoveCommand(failing)

	var stderr bytes.Buffer
	code := execute([]string{"fail-for-test"}, &stderr)
	if code != 10 {
		t.Errorf("exit code = %d, want 10 (usage)", code)
	}
	if got := stderr.String(); got != "Error: boom\n" {
		t.Errorf("stderr = %q, want exactly one Error line", got)
	}
}

// TestHelpNamesTheEnvironment: --cluster is taken out before cobra sees it, so
// only the help text tells an AI agent that learns kb from --help about it.
func TestHelpNamesTheEnvironment(t *testing.T) {
	for _, want := range []string{"--cluster", "KBRIDGE_URL", "KBRIDGE_TOKEN", "KBRIDGE_TOKEN_FILE",
		"KBRIDGE_CLUSTER", "KBRIDGE_CLI_CONFIG", "KBRIDGE_TIMEOUT", "KBRIDGE_ERROR_FORMAT", "https://github.com/why-xn/kbridge/blob/master/docs/agents.md", "14 cluster_unavailable"} {
		if !strings.Contains(rootCmd.Long, want) {
			t.Errorf("kb --help does not mention %s", want)
		}
	}
}
