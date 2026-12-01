package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

var whoamiCmd = &cobra.Command{
	Use:   "whoami",
	Short: "Show who you are signed in as and what you may do",
	Long: `Show the account kb is signed in as: how it signs in, its roles, and the
clusters and namespaces those roles allow. Works for a password login and for
an AI agent or CI job using KBRIDGE_TOKEN.`,
	Args: cobra.NoArgs,
	RunE: runWhoami,
}

func init() {
	rootCmd.AddCommand(whoamiCmd)
	addOutputFlag(whoamiCmd)
}

type whoami struct {
	Email          string   `json:"email"`
	Name           string   `json:"name"`
	SignIn         string   `json:"sign_in"`
	Roles          []string `json:"roles"`
	DefaultRole    bool     `json:"default_role"`
	TokenExpiresAt string   `json:"token_expires_at"`
	Access         []struct {
		Cluster    string   `json:"cluster"`
		Namespaces []string `json:"namespaces"`
		Level      string   `json:"level"`
	} `json:"access"`
}

func runWhoami(cmd *cobra.Command, args []string) error {
	asJSON, err := wantJSON(cmd)
	if err != nil {
		return err
	}
	client, err := adminClient()
	if err != nil {
		return err
	}
	if currentToken() == "" {
		return notSignedIn("not signed in: run 'kb login', or set KBRIDGE_TOKEN")
	}
	body, err := client.do(http.MethodGet, "/api/v1/me", nil, http.StatusOK)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(json.RawMessage(body))
	}
	var me whoami
	if err := json.Unmarshal(body, &me); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	printWhoami(me)
	return nil
}

func printWhoami(me whoami) {
	fmt.Printf("%s (%s)\n", me.Email, me.Name)
	if me.SignIn == "token" && me.TokenExpiresAt != "" {
		fmt.Printf("Signs in with: token (expires %s)\n", formatTime(me.TokenExpiresAt, timeLayout))
	} else {
		fmt.Printf("Signs in with: %s\n", me.SignIn)
	}
	if len(me.Roles) > 0 {
		fmt.Printf("Roles: %s", strings.Join(me.Roles, ", "))
		if me.DefaultRole {
			fmt.Print(" (default role)")
		}
		fmt.Println()
	}
	for _, a := range me.Access {
		fmt.Printf("Access: cluster %s, namespaces %s, %s\n", a.Cluster, strings.Join(a.Namespaces, ","), a.Level)
	}
}
