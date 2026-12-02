package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var adminUsersTokenCmd = &cobra.Command{
	Use:   "token",
	Short: "Rotate or revoke a token user's token",
}

var adminUsersTokenRotateCmd = &cobra.Command{
	Use:   "rotate <email>",
	Short: "Issue a token user a new token",
	Long: `Issue a token user a new token. The new token is printed once.

The old token keeps working for --grace (whole hours, 24h by default; 0h ends it
at once), so an AI agent or CI job can switch over without a gap.`,
	Args: cobra.ExactArgs(1),
	RunE: runTokenRotate,
}

var adminUsersTokenRevokeCmd = &cobra.Command{
	Use:   "revoke <email>",
	Short: "End every token of a token user at once",
	Args:  cobra.ExactArgs(1),
	RunE:  runTokenRevoke,
}

func init() {
	adminUsersCmd.AddCommand(adminUsersTokenCmd)
	adminUsersTokenCmd.AddCommand(adminUsersTokenRotateCmd, adminUsersTokenRevokeCmd)
	adminUsersTokenRotateCmd.Flags().Int("expires-in-days", 0, "days until the new token expires (1-365, default 30)")
	adminUsersTokenRotateCmd.Flags().Duration("grace", 24*time.Hour, "how long the old token keeps working, in whole hours (0h = end it now)")
	addOutputFlag(adminUsersTokenRotateCmd)
}

func runTokenRotate(cmd *cobra.Command, args []string) error {
	asJSON, err := wantJSON(cmd)
	if err != nil {
		return err
	}
	payload, err := rotatePayload(cmd)
	if err != nil {
		return err
	}
	client, id, err := clientAndUserID(args[0])
	if err != nil {
		return err
	}
	body, err := client.do(http.MethodPost, tokenPath(id), payload, http.StatusOK)
	if err != nil {
		return fmt.Errorf("failed to rotate token: %w", err)
	}
	if asJSON {
		return printJSON(json.RawMessage(body))
	}
	var r struct {
		Token               string `json:"token"`
		ExpiresAt           string `json:"expires_at"`
		RetiringTokenPrefix string `json:"retiring_token_prefix"`
		RetiringTokenEnds   string `json:"retiring_token_ends_at"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	fmt.Printf("New token for %s.\n", args[0])
	printNewToken(r.Token, r.ExpiresAt)
	if r.RetiringTokenEnds == "" {
		fmt.Println("The old token stopped working now.")
	} else {
		fmt.Printf("The old token (%s) stops working at %s.\n", r.RetiringTokenPrefix, formatTime(r.RetiringTokenEnds, timeLayout))
	}
	return nil
}

// checkTokenDays refuses --expires-in-days 0 for a user token, which the API
// would read as "the default"; a negative one is left for the API to refuse.
func checkTokenDays(set bool, days int) error {
	if set && days == 0 {
		return &failure{kindUsage, "--expires-in-days must be 1 to 365; leave it out for 30"}
	}
	return nil
}

// rotatePayload reads --expires-in-days and --grace; the API counts grace in whole hours.
func rotatePayload(cmd *cobra.Command) (map[string]any, error) {
	grace, _ := cmd.Flags().GetDuration("grace")
	if grace < 0 || grace%time.Hour != 0 {
		return nil, &failure{kindUsage, fmt.Sprintf("--grace %s is not a whole number of hours: use a value such as 24h, or 0h to end the old token now", grace)}
	}
	payload := map[string]any{"grace_hours": int(grace / time.Hour)}
	days, _ := cmd.Flags().GetInt("expires-in-days")
	if err := checkTokenDays(cmd.Flags().Changed("expires-in-days"), days); err != nil {
		return nil, err
	}
	if days != 0 { // the server refuses a negative one
		payload["expires_in_days"] = days
	}
	return payload, nil
}

func runTokenRevoke(cmd *cobra.Command, args []string) error {
	client, id, err := clientAndUserID(args[0])
	if err != nil {
		return err
	}
	if _, err := client.do(http.MethodDelete, tokenPath(id), nil, http.StatusNoContent); err != nil {
		return fmt.Errorf("failed to revoke token: %w", err)
	}
	fmt.Printf("Every token of %s is revoked. Issue a new one with 'kb admin users token rotate %s'.\n", args[0], args[0])
	return nil
}

func tokenPath(id string) string {
	return "/api/v1/admin/users/" + url.PathEscape(id) + "/token"
}

// clientAndUserID resolves an email to the id the user routes are keyed by.
func clientAndUserID(email string) (*ControlPlaneClient, string, error) {
	client, err := adminClient()
	if err != nil {
		return nil, "", err
	}
	users, err := client.ListUsers()
	if err != nil {
		return nil, "", fmt.Errorf("failed to list users: %w", err)
	}
	for _, u := range users {
		if strings.EqualFold(u.Email, email) {
			return client, u.ID, nil
		}
	}
	return nil, "", &failure{kindUsage, fmt.Sprintf("no user with email %q: run 'kb admin users list' to see the users", email)}
}

// printNewToken shows a token once, with what an AI agent or CI job needs to use it.
func printNewToken(token, expiresAt string) {
	fmt.Printf("\n  %s\n\n", token)
	fmt.Println("Store it now: it cannot be retrieved again. An AI agent or CI job signs in with:")
	fmt.Printf("  KBRIDGE_URL=%s\n  KBRIDGE_TOKEN=%s\n\n", currentURL(), token)
	fmt.Printf("The token expires at %s.\n", formatTime(expiresAt, timeLayout))
}

const (
	dayLayout  = "2006-01-02"
	timeLayout = "2006-01-02 15:04 UTC"
)

// formatTime shows an RFC3339 time in UTC; text that is not one is shown as it is.
func formatTime(s, layout string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.UTC().Format(layout)
}

// signInLabel is how a user signs in, for the SIGN-IN column.
func signInLabel(u UserInfo) string {
	if u.SignIn != "token" {
		return "password"
	}
	label := "token"
	switch {
	case u.TokenRevoked:
		label += " (revoked)"
	case u.TokenExpiresAt != "":
		label += " (expires " + formatTime(u.TokenExpiresAt, dayLayout) + ")"
	}
	if u.RetiringTokenEndsAt != "" {
		label += ", old token ends " + formatTime(u.RetiringTokenEndsAt, timeLayout)
	}
	return label
}
