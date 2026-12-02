package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"golang.org/x/term"
)

// loginCmd represents the login command
var loginCmd = &cobra.Command{
	Use:   "login",
	Short: "Authenticate with the control plane",
	Long: `Authenticate with the kbridge control plane.

This command will prompt for email and password to authenticate
and obtain an access token.`,
	RunE: runLogin,
}

func init() {
	rootCmd.AddCommand(loginCmd)
}

func runLogin(cmd *cobra.Command, args []string) error {
	if active.FromEnvToken {
		fmt.Fprintln(cmd.OutOrStdout(), "kb signs in with the token from the environment (KBRIDGE_TOKEN or KBRIDGE_TOKEN_FILE): no login needed")
		return nil
	}
	reader := bufio.NewReader(cmd.InOrStdin())
	controlPlaneURL, err := requireURL()
	if err != nil && viper.GetString(ConfigKeyControlPlaneURL) != "" {
		return err // a stored URL kb cannot call
	}
	if controlPlaneURL == "" {
		if controlPlaneURL, err = promptControlPlaneURL(reader, os.Stderr); errors.Is(err, io.EOF) {
			if !stdinIsTerminal() {
				return errLoginNoTerminal()
			}
			return errNoControlPlaneURL()
		} else if err != nil {
			return err
		}
		viper.Set(ConfigKeyControlPlaneURL, controlPlaneURL)
	}

	fmt.Fprint(os.Stderr, "Email: ") // prompts go to stderr, so stdout carries only results
	email, err := reader.ReadString('\n')
	if errors.Is(err, io.EOF) && email == "" && !stdinIsTerminal() {
		return errLoginNoTerminal()
	}
	if err != nil {
		return fmt.Errorf("reading email: %w", err)
	}
	email = strings.TrimSpace(email)

	fmt.Fprint(os.Stderr, "Password: ")
	password, err := readPassword(reader, int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return fmt.Errorf("reading password: %w", err)
	}

	if currentToken() == "" { // with a session the start-up check has warned already
		warnPlainHTTP(controlPlaneURL)
	}
	client := NewControlPlaneClient(controlPlaneURL)
	resp, err := client.Login(email, password)
	if err != nil {
		return err
	}

	// The session belongs to the control plane that issued it, so its URL is
	// stored with it; KBRIDGE_URL naming another one then withholds the session.
	viper.Set(ConfigKeyControlPlaneURL, controlPlaneURL)
	viper.Set(ConfigKeyToken, resp.AccessToken)
	viper.Set(ConfigKeyRefreshToken, resp.RefreshToken)
	if err := saveConfig(); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	fmt.Println("Login successful.")
	return nil
}

// errLoginNoTerminal is the end of input at a prompt nobody can answer.
func errLoginNoTerminal() error {
	return &failure{kindUsage, "no terminal and no input to sign in with: set KBRIDGE_URL and KBRIDGE_TOKEN for unattended use, or run 'kb login' in a terminal"}
}

// promptControlPlaneURL asks for the URL on first login so no config file edit is needed.
func promptControlPlaneURL(in *bufio.Reader, out io.Writer) (string, error) {
	fmt.Fprint(out, "Control plane URL: ")
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("reading control plane URL: %w", err)
	}
	if line = strings.TrimSpace(line); line == "" {
		return "", errors.New("control plane URL is required")
	}
	return parseControlPlaneURL(line, "the control plane URL")
}

// readPassword hides input on a terminal and reads one line from a pipe.
func readPassword(in *bufio.Reader, fd int) (string, error) {
	if term.IsTerminal(fd) {
		b, err := term.ReadPassword(fd)
		return string(b), err
	}
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
