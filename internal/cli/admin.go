package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"golang.org/x/term"
)

// adminCmd is the parent for administrative commands.
var adminCmd = &cobra.Command{
	Use:   "admin",
	Short: "Administrative commands",
	Long:  `Administrative commands for managing users (requires the admin role).`,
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
)

var adminUsersCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Create a new user",
	Long:  `Create a new user. If --password is omitted, you will be prompted for it.`,
	RunE:  runAdminUsersCreate,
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
	adminTokensCreateCmd.Flags().IntVar(&tokenExpiresDays, "expires-in-days", 0, "optional expiry in days (0 = no expiry)")
	adminTokensCreateCmd.MarkFlagRequired("cluster")
	adminTokensListCmd.Flags().StringVar(&tokenCluster, "cluster", "", "filter by cluster name")

	adminUsersCreateCmd.Flags().StringVar(&createUserEmail, "email", "", "user email (required)")
	adminUsersCreateCmd.Flags().StringVar(&createUserName, "name", "", "user display name (required)")
	adminUsersCreateCmd.Flags().StringVar(&createUserPassword, "password", "", "user password (prompted if omitted)")
	adminUsersCreateCmd.MarkFlagRequired("email")
	adminUsersCreateCmd.MarkFlagRequired("name")

	adminAuditCmd.Flags().StringVar(&auditUser, "user", "", "filter by user email")
	adminAuditCmd.Flags().StringVar(&auditCluster, "cluster", "", "filter by cluster name")
	adminAuditCmd.Flags().StringVar(&auditStatus, "status", "", "filter by status (success/failed/denied/timeout/canceled)")
	adminAuditCmd.Flags().IntVar(&auditLimit, "limit", 50, "maximum number of entries to show")
}

func adminClient() (*ControlPlaneClient, error) {
	controlPlaneURL := viper.GetString(ConfigKeyControlPlaneURL)
	if controlPlaneURL == "" {
		return nil, errNoControlPlaneURL()
	}
	return newAuthenticatedClient(controlPlaneURL), nil
}

func runAdminUsersList(cmd *cobra.Command, args []string) error {
	client, err := adminClient()
	if err != nil {
		return err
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
	fmt.Fprintln(w, "EMAIL\tNAME\tACTIVE\tADMIN\tID")
	for _, u := range users {
		fmt.Fprintf(w, "%s\t%s\t%t\t%t\t%s\n", u.Email, u.Name, u.IsActive, u.IsAdmin, u.ID)
	}
	return w.Flush()
}

func runAdminUsersCreate(cmd *cobra.Command, args []string) error {
	client, err := adminClient()
	if err != nil {
		return err
	}

	password := createUserPassword
	if password == "" {
		password, err = promptPassword("Password: ")
		if err != nil {
			return err
		}
	}
	if strings.TrimSpace(password) == "" {
		return fmt.Errorf("password must not be empty")
	}

	user, err := client.CreateUser(createUserEmail, createUserName, password)
	if err != nil {
		return fmt.Errorf("failed to create user: %w", err)
	}
	fmt.Printf("Created user %q (%s).\n", user.Email, user.ID)
	return nil
}

func runAdminAudit(cmd *cobra.Command, args []string) error {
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
	client, err := adminClient()
	if err != nil {
		return err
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

// promptPassword reads a password from the terminal without echoing it.
func promptPassword(prompt string) (string, error) {
	fmt.Print(prompt)
	if term.IsTerminal(int(syscall.Stdin)) {
		b, err := term.ReadPassword(int(syscall.Stdin))
		fmt.Println()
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
	row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s",
		l.CreatedAt, l.UserEmail, l.ClusterName, l.Status, exit, l.Command)
	if withReason {
		reason := l.Reason
		if reason == "" {
			reason = "-"
		}
		row += "\t" + reason
	}
	return row
}
