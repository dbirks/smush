package cli

import (
	"fmt"
	"github.com/dbirks/smush/internal/doctor"
	"github.com/spf13/cobra"
	"io"
)

func addDoctor(root *cobra.Command, app *App) {
	var dev, deep bool
	run := func(network bool) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			checks := doctor.Run(cmd.Context(), doctor.Options{Home: app.Home, Server: app.Server, Network: network, Dev: dev, Deep: deep})
			app.Print(checks, func(w io.Writer) {
				for _, c := range checks {
					fmt.Fprintf(w, "%s: %s: %s\n", c.Status, c.Title, c.Detail)
					if c.Remedy != "" {
						fmt.Fprintf(w, "  %s\n", c.Remedy)
					}
				}
			})
			return nil
		}
	}
	cmd := &cobra.Command{Use: "doctor", Short: "Check instance health", Long: "Inspect local environment, database, server health, and optional tools.", Example: "  smush doctor --json", Args: cobra.NoArgs, RunE: run(false)}
	cmd.PersistentFlags().BoolVar(&dev, "dev", false, "Check development prerequisites")
	cmd.PersistentFlags().BoolVar(&deep, "deep", false, "Run a full database integrity check")
	cmd.AddCommand(&cobra.Command{Use: "network", Short: "Check network configuration", Long: "Inspect network interfaces, DNS, server reachability, and health.", Example: "  smush doctor network --json", Args: cobra.NoArgs, RunE: run(true)})
	root.AddCommand(cmd)
}
