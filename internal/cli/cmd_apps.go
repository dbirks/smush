package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

func init() { Register(addApps) }

func addApps(root *cobra.Command, app *App) {
	group := &cobra.Command{Use: "apps", Short: "Manage apps"}
	group.AddCommand(&cobra.Command{Use: "list", Short: "List apps", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := app.Client()
		if err != nil {
			return err
		}
		var result struct {
			Items []struct {
				ID    string `json:"id"`
				AppID string `json:"appId"`
				Name  string `json:"name"`
			} `json:"items"`
		}
		if err = c.Do(cmd.Context(), "GET", "/apps", nil, &result); err != nil {
			return err
		}
		app.Print(result, func(w io.Writer) {
			for _, a := range result.Items {
				fmt.Fprintf(w, "%s\t%s\t%s\n", a.ID, a.AppID, a.Name)
			}
		})
		return nil
	}})
	group.AddCommand(&cobra.Command{Use: "create APP_ID NAME", Short: "Register an app", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		c, err := app.Client()
		if err != nil {
			return err
		}
		var result map[string]any
		if err = c.Do(cmd.Context(), "POST", "/apps", map[string]any{"appId": args[0], "name": args[1]}, &result); err != nil {
			return err
		}
		app.Print(result, func(w io.Writer) { fmt.Fprintln(w, result["id"]) })
		return nil
	}})
	root.AddCommand(group)
}
