package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// statusCmd represents the status command
var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show current connection status",
	Long: `Show current connection status including:
  - ControlPlane service URL
  - Selected cluster
  - Connection state`,
	RunE: runStatus,
}

func init() {
	rootCmd.AddCommand(statusCmd)
}

func runStatus(cmd *cobra.Command, args []string) error {
	controlPlaneURL := currentURL()
	selected := currentCluster()

	fmt.Println("kbridge Status")
	fmt.Println("-----------")

	// ControlPlane service status
	if controlPlaneURL == "" {
		fmt.Println("ControlPlane:  (not configured)")
	} else {
		fmt.Printf("ControlPlane:  %s\n", controlPlaneURL)

		// Check connection
		client := newAuthenticatedClient(controlPlaneURL)
		if err := client.CheckHealth(); err != nil {
			fmt.Println("Status:   Disconnected")
		} else {
			fmt.Println("Status:   Connected")
		}
	}

	// Current cluster
	if selected == "" {
		fmt.Println("Cluster:  (none selected)")
	} else {
		fmt.Printf("Cluster:  %s\n", selected)

		// If we have control plane URL, fetch cluster status
		if controlPlaneURL != "" {
			client := newAuthenticatedClient(controlPlaneURL)
			cluster, err := client.GetCluster(selected)
			if err != nil {
				fmt.Printf("          (cluster not found: %v)\n", err)
			} else {
				fmt.Printf("          Status: %s\n", cluster.Status)
			}
		}
	}

	return nil
}
