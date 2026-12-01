package cli

import (
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// clustersCmd represents the clusters command
var clustersCmd = &cobra.Command{
	Use:     "clusters",
	Aliases: []string{"cluster"},
	Short:   "Manage cluster connections",
	Long: `Manage cluster connections to Kubernetes clusters.

Use subcommands to list available clusters or select a cluster to use.`,
}

// clustersListCmd represents the 'clusters list' subcommand
var clustersListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List available clusters",
	Long:    `List available clusters from the control plane.`,
	RunE:    runClustersList,
}

// clustersUseCmd represents the 'clusters use' subcommand
var clustersUseCmd = &cobra.Command{
	Use:   "use <name>",
	Short: "Set the active cluster",
	Long:  `Set the active cluster for subsequent kubectl commands.`,
	Args:  cobra.ExactArgs(1),
	RunE:  runClustersUse,
}

func init() {
	rootCmd.AddCommand(clustersCmd)
	clustersCmd.AddCommand(clustersListCmd)
	clustersCmd.AddCommand(clustersUseCmd)
	addOutputFlag(clustersListCmd)
}

func runClustersList(cmd *cobra.Command, args []string) error {
	asJSON, err := wantJSON(cmd)
	if err != nil {
		return err
	}
	controlPlaneURL := currentURL()
	if controlPlaneURL == "" {
		return errNoControlPlaneURL()
	}

	client := newAuthenticatedClient(controlPlaneURL)
	if asJSON {
		return printAPI(client, "/api/v1/clusters")
	}
	clusters, err := client.ListClusters()
	if err != nil {
		return fmt.Errorf("failed to list clusters: %w", err)
	}

	if len(clusters) == 0 {
		fmt.Println("No clusters available.")
		return nil
	}

	selected := currentCluster()

	// Print clusters in table format
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "CURRENT\tNAME\tSTATUS")

	for _, c := range clusters {
		current := ""
		if c.Name == selected {
			current = "*"
		}

		fmt.Fprintf(w, "%s\t%s\t%s\n", current, c.Name, c.Status)
	}

	w.Flush()
	return nil
}

func runClustersUse(cmd *cobra.Command, args []string) error {
	clusterName := args[0]

	controlPlaneURL := currentURL()
	if controlPlaneURL == "" {
		return errNoControlPlaneURL()
	}

	// Verify cluster exists and is connected
	client := newAuthenticatedClient(controlPlaneURL)
	cluster, err := client.GetCluster(clusterName)
	if err != nil {
		return fmt.Errorf("failed to verify cluster: %w", err)
	}

	if cluster.Status != "connected" {
		fmt.Printf("Warning: cluster %q is currently %s\n", clusterName, cluster.Status)
	}

	// Save to config
	viper.Set(ConfigKeyCurrentCluster, clusterName)
	if err := saveConfig(); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	fmt.Printf("Switched to cluster %q.\n", clusterName)
	return nil
}
