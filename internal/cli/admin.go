package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// adminCmd is the parent for administrative commands.
var adminCmd = &cobra.Command{
	Use:   "admin",
	Short: "Administrative commands",
	Long:  `Administrative commands for users, tokens, audit and RBAC. Only the kbridge admin account (auth.admin_email, signed in with its password) can run them.`,
}

var adminUsersCmd = &cobra.Command{
	Use:   "users",
	Short: "Manage users",
}

var adminUsersListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List all users",
	RunE:    runAdminUsersList,
}

var (
	createUserEmail    string
	createUserName     string
	createUserPassword string
	createUserToken    bool
	createUserDays     int
)

var adminUsersCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Create a new user",
	Long: `Create a new user. If --password is omitted, you will be prompted for it.

With --token the user has no password and signs in with a token, which is
printed once. Use it for an AI agent or a CI job.`,
	RunE: runAdminUsersCreate,
}

var adminTokensCmd = &cobra.Command{
	Use:     "connector-tokens",
	Aliases: []string{"connector-token", "tokens"},
	Short:   "Manage connector registration tokens",
}

var (
	tokenCluster     string
	tokenDescription string
	tokenExpiresDays int
)

var adminTokensCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Generate a connector token for a cluster",
	Long:  `Generate a connector token bound to a cluster. The token is printed once and cannot be retrieved again.`,
	RunE:  runAdminTokensCreate,
}

var adminTokensListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List connector tokens",
	RunE:    runAdminTokensList,
}

var adminTokensRevokeCmd = &cobra.Command{
	Use:   "revoke <id>",
	Short: "Revoke a connector token by ID",
	Args:  cobra.ExactArgs(1),
	RunE:  runAdminTokensRevoke,
}

var (
	auditUser    string
	auditCluster string
	auditStatus  string
	auditLimit   int
)

var adminAuditCmd = &cobra.Command{
	Use:   "audit",
	Short: "View command audit logs",
	Long:  `View the audit log of kubectl commands, optionally filtered by user, cluster, or status.`,
	RunE:  runAdminAudit,
}

func init() {
	rootCmd.AddCommand(adminCmd)
	adminCmd.AddCommand(adminUsersCmd)
	adminUsersCmd.AddCommand(adminUsersListCmd)
	adminUsersCmd.AddCommand(adminUsersCreateCmd)
	adminCmd.AddCommand(adminAuditCmd)

	adminCmd.AddCommand(adminTokensCmd)
	adminTokensCmd.AddCommand(adminTokensCreateCmd)
	adminTokensCmd.AddCommand(adminTokensListCmd)
	adminTokensCmd.AddCommand(adminTokensRevokeCmd)
	adminTokensCreateCmd.Flags().StringVar(&tokenCluster, "cluster", "", "cluster the token is bound to (required)")
	adminTokensCreateCmd.Flags().StringVar(&tokenDescription, "description", "", "optional description")
	adminTokensCreateCmd.Flags().IntVar(&tokenExpiresDays, "expires-in-days", 0, "optional expiry in days, 1-3650 (0 = no expiry)")
	adminTokensCreateCmd.MarkFlagRequired("cluster")
	adminTokensListCmd.Flags().StringVar(&tokenCluster, "cluster", "", "filter by cluster name")

	adminUsersCreateCmd.Flags().StringVar(&createUserEmail, "email", "", "user email (required)")
	adminUsersCreateCmd.Flags().StringVar(&createUserName, "name", "", "user display name (required)")
	adminUsersCreateCmd.Flags().StringVar(&createUserPassword, "password", "", "user password (prompted if omitted)")
	adminUsersCreateCmd.Flags().BoolVar(&createUserToken, "token", false, "create a user that signs in with a token, not a password (for an AI agent or CI job)")
	adminUsersCreateCmd.Flags().IntVar(&createUserDays, "expires-in-days", 0, "with --token: days until the token expires (1-365, default 30)")
	for _, c := range []*cobra.Command{adminUsersListCmd, adminUsersCreateCmd, adminTokensListCmd, adminAuditCmd} {
		addOutputFlag(c)
	}
	adminUsersCreateCmd.MarkFlagRequired("email")
	adminUsersCreateCmd.MarkFlagRequired("name")

	adminAuditCmd.Flags().StringVar(&auditUser, "user", "", "filter by user email")
	adminAuditCmd.Flags().StringVar(&auditCluster, "cluster", "", "filter by cluster name")
	adminAuditCmd.Flags().StringVar(&auditStatus, "status", "", "filter by status (success/failed/denied/refused/timeout/canceled)")
	adminAuditCmd.Flags().IntVar(&auditLimit, "limit", 50, "maximum number of entries to show")
}

func adminClient() (*ControlPlaneClient, error) {
	controlPlaneURL, err := requireURL()
	if err != nil {
		return nil, err
	}
	return newAuthenticatedClient(controlPlaneURL), nil
}

func runAdminUsersList(cmd *cobra.Command, args []string) error {
	asJSON, err := wantJSON(cmd)
	if err != nil {
		return err
	}
	client, err := adminClient()
	if err != nil {
		return err
	}
	if asJSON {
		return printAPI(client, "/api/v1/admin/users")
	}
	users, err := client.ListUsers()
	if err != nil {
		return fmt.Errorf("failed to list users: %w", err)
	}
	if len(users) == 0 {
		fmt.Println("No users found.")
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "EMAIL\tNAME\tACTIVE\tADMIN\tSIGN-IN\tID")
	for _, u := range users {
		fmt.Fprintf(w, "%s\t%s\t%t\t%t\t%s\t%s\n", u.Email, u.Name, u.IsActive, u.IsAdmin, signInLabel(u), u.ID)
	}
	return w.Flush()
}

func runAdminUsersCreate(cmd *cobra.Command, args []string) error {
	asJSON, err := wantJSON(cmd)
	if err != nil {
		return err
	}
	payload, err := createUserPayload(cmd)
	if err != nil {
		return err
	}
	client, err := adminClient()
	if err != nil {
		return err
	}
	body, err := client.CreateUser(payload)
	if err != nil {
		return fmt.Errorf("failed to create user: %w", err)
	}
	if asJSON {
		return printJSON(json.RawMessage(body))
	}
	var user struct {
		UserInfo
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &user); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	fmt.Printf("Created user %q (%s).\n", user.Email, user.ID)
	if createUserToken {
		printNewToken(user.Token, user.TokenExpiresAt)
		fmt.Println("Cluster access starts within a minute of creating the user.")
	}
	return nil
}

// createUserPayload is the request body for the flags given: a token user has
// no password, any other user needs one.
func createUserPayload(cmd *cobra.Command) (map[string]any, error) {
	payload := map[string]any{"email": createUserEmail, "name": createUserName}
	daysSet := cmd.Flags().Changed("expires-in-days")
	if err := checkTokenDays(daysSet, createUserDays); err != nil {
		return nil, err
	}
	if daysSet && !createUserToken {
		return nil, &failure{kindUsage, "--expires-in-days applies only with --token: a password does not expire"}
	}
	if createUserToken {
		if createUserPassword != "" {
			return nil, &failure{kindUsage, "--token and --password cannot be used together: a token user has no password"}
		}
		payload["token"] = true
		if createUserDays != 0 { // the server refuses a negative one
			payload["expires_in_days"] = createUserDays
		}
		return payload, nil
	}
	password := createUserPassword
	if password == "" {
		var err error
		if password, err = promptPassword("Password: "); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(password) == "" {
		return nil, &failure{kindUsage, "no password given: pass --password <password>, or --token for a user that signs in with a token, such as an AI agent"}
	}
	payload["password"] = password
	return payload, nil
}

func runAdminAudit(cmd *cobra.Command, args []string) error {
	asJSON, err := wantJSON(cmd)
	if err != nil {
		return err
	}
	if auditLimit < 1 {
		return &failure{kindUsage, fmt.Sprintf("--limit %d is not allowed: give 1 or more (the control plane shows at most 200)", auditLimit)}
	}
	client, err := adminClient()
	if err != nil {
		return err
	}

	filters := map[string]string{
		"user":     auditUser,
		"cluster":  auditCluster,
		"status":   auditStatus,
		"per_page": strconv.Itoa(auditLimit),
	}
	if asJSON {
		return printAPI(client, queryPath("/api/v1/admin/audit", filters))
	}
	logs, total, err := client.ListAuditLogs(filters)
	if err != nil {
		return fmt.Errorf("failed to fetch audit logs: %w", err)
	}
	if len(logs) == 0 {
		fmt.Println("No audit logs found.")
		return nil
	}

	// The REASON column appears only when some entry carries one, so output is
	// unchanged for deployments that use no require-reason guardrails.
	withReason := anyHasReason(logs)
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, auditHeader(withReason))
	for _, l := range logs {
		fmt.Fprintln(w, auditRow(l, withReason))
	}
	w.Flush()
	fmt.Printf("\nShowing %d of %d entries.\n", len(logs), total)
	return nil
}

func runAdminTokensCreate(cmd *cobra.Command, args []string) error {
	client, err := adminClient()
	if err != nil {
		return err
	}
	tok, err := client.CreateConnectorToken(tokenCluster, tokenDescription, tokenExpiresDays)
	if err != nil {
		return fmt.Errorf("failed to create connector token: %w", err)
	}
	fmt.Printf("Connector token for cluster %q created.\n\n", tok.ClusterName)
	fmt.Printf("  %s\n\n", tok.Token)
	fmt.Println("Store it now — it cannot be retrieved again. Set it as the connector's control_plane.token (controlPlane.token in the Helm chart).")
	return nil
}

func runAdminTokensList(cmd *cobra.Command, args []string) error {
	asJSON, err := wantJSON(cmd)
	if err != nil {
		return err
	}
	client, err := adminClient()
	if err != nil {
		return err
	}
	if asJSON {
		return printAPI(client, queryPath("/api/v1/admin/connector-tokens", map[string]string{"cluster": tokenCluster}))
	}
	tokens, err := client.ListConnectorTokens(tokenCluster)
	if err != nil {
		return fmt.Errorf("failed to list connector tokens: %w", err)
	}
	if len(tokens) == 0 {
		fmt.Println("No connector tokens found.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tCLUSTER\tPREFIX\tREVOKED\tDESCRIPTION")
	for _, tok := range tokens {
		fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%s\n",
			tok.ID, tok.ClusterName, tok.TokenPrefix, tok.IsRevoked, tok.Description)
	}
	return w.Flush()
}

func runAdminTokensRevoke(cmd *cobra.Command, args []string) error {
	client, err := adminClient()
	if err != nil {
		return err
	}
	err = client.RevokeConnectorToken(args[0])
	if errors.Is(err, errTokenNotFound) {
		return err
	}
	if err != nil {
		return fmt.Errorf("failed to revoke connector token: %w", err)
	}
	fmt.Printf("Connector token %q revoked.\n", args[0])
	return nil
}

// promptPassword reads a password from the terminal without echoing it. The
// prompt goes to stderr, so stdout stays the command's output (-o json).
func promptPassword(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", fmt.Errorf("reading password: %w", err)
		}
		return string(b), nil
	}
	// Non-interactive (e.g. piped input): read a line.
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimRight(line, "\r\n"), nil
}

// anyHasReason reports whether any entry carries a justification.
func anyHasReason(logs []AuditLogInfo) bool {
	for _, l := range logs {
		if l.Reason != "" {
			return true
		}
	}
	return false
}

// auditHeader returns the tab-separated column titles.
func auditHeader(withReason bool) string {
	header := "TIME\tUSER\tCLUSTER\tSTATUS\tEXIT\tCOMMAND"
	if withReason {
		header += "\tREASON"
	}
	return header
}

// auditRow renders one entry as a tab-separated row.
func auditRow(l AuditLogInfo, withReason bool) string {
	exit := "-"
	if l.ExitCode != nil {
		exit = strconv.Itoa(int(*l.ExitCode))
	}
	row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", // other users' input: never raw to an admin's terminal
		safeCell(l.CreatedAt), safeCell(l.UserEmail), safeCell(l.ClusterName), safeCell(l.Status), exit, safeCell(l.Command))
	if withReason {
		reason := l.Reason
		if reason == "" {
			reason = "-"
		}
		row += "\t" + safeCell(reason)
	}
	return row
}

// addOutputFlag gives a read command -o json. json is the only format: it is
// the API's own response, which an AI agent or a script can parse.
func addOutputFlag(cmd *cobra.Command) {
	cmd.Flags().StringP("output", "o", "", "output format: json")
}

// wantJSON reports whether -o json was given, and refuses any other format
// before the command does any work.
func wantJSON(cmd *cobra.Command) (bool, error) {
	if cmd == nil || cmd.Flags().Lookup("output") == nil {
		return false, nil
	}
	switch v, _ := cmd.Flags().GetString("output"); v {
	case "":
		return false, nil
	case "json":
		return true, nil
	default:
		return false, &failure{kindUsage, fmt.Sprintf("unsupported output format %q: only json is supported, as in -o json", v)}
	}
}

// printJSON writes v as indented JSON to stdout and nothing else.
func printJSON(v any) error {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding json: %w", err)
	}
	fmt.Println(string(out))
	return nil
}

// printAPI prints the control plane's response to a GET as it came.
func printAPI(client *ControlPlaneClient, path string) error {
	body, err := client.do(http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return err
	}
	return printJSON(json.RawMessage(body))
}

// queryPath is path with the non-empty filters as its query string.
func queryPath(path string, filters map[string]string) string {
	q := url.Values{}
	for k, v := range filters {
		if v != "" {
			q.Set(k, v)
		}
	}
	if encoded := q.Encode(); encoded != "" {
		return path + "?" + encoded
	}
	return path
}
