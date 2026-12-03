package cli

import (
	"fmt"
	"github.com/dbirks/smush/internal/version"
	"github.com/spf13/cobra"
	"io"
)

func addVersion(root *cobra.Command, app *App) {
	root.AddCommand(&cobra.Command{Use: "version", Short: "Show version information", Long: "Show CLI and protocol version information.", Example: "  smush version --json", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		app.Print(version.Info(), func(w io.Writer) { fmt.Fprintln(w, version.Version) })
		return nil
	}})
}
