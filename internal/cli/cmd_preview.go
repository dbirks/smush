package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

func init() { Register(addPreview) }
func addPreview(root *cobra.Command, app *App) {
	group := &cobra.Command{Use: "preview", Short: "Manage preview sessions"}
	var profile string
	var generation int
	var headless bool
	start := &cobra.Command{Use: "start APP_ID", Args: cobra.ExactArgs(1), Short: "Create a preview session", RunE: func(cmd *cobra.Command, args []string) error {
		if headless || (!cmd.Flags().Changed("headless") && os.Getenv("DISPLAY") == "") {
			return httpx.Errorf(httpx.CodeUnavailable, "headless preview driver is unavailable; open the console page in a browser")
		}
		client, err := app.Client()
		if err != nil {
			return err
		}
		var session struct {
			ID         string `json:"id"`
			ConsoleURL string `json:"consoleUrl"`
			AppID      string `json:"appId"`
			Generation int    `json:"generation"`
			Profile    string `json:"profile"`
			ExpiresAt  string `json:"expiresAt"`
		}
		err = client.Do(cmd.Context(), "POST", "/preview/sessions", map[string]any{"appId": args[0], "generation": generation, "profile": profile}, &session)
		if err != nil {
			return err
		}
		app.Print(session, func(w io.Writer) { fmt.Fprintf(w, "%s\n%s\n", session.ID, session.ConsoleURL) })
		return nil
	}}
	start.Flags().StringVar(&profile, "profile", "watch", "Preview profile: watch, iphone, android")
	start.Flags().IntVar(&generation, "generation", 0, "Generation (default latest)")
	start.Flags().BoolVar(&headless, "headless", false, "Open a headless preview")
	stop := &cobra.Command{Use: "stop SESSION", Args: cobra.ExactArgs(1), Short: "Close a preview session", RunE: func(cmd *cobra.Command, args []string) error {
		if strings.ContainsAny(args[0], "/\\?#") {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid session ID")
		}
		c, e := app.Client()
		if e != nil {
			return e
		}
		var result any
		e = c.Do(cmd.Context(), "POST", "/preview/sessions/"+args[0]+"/close", map[string]any{}, &result)
		if e != nil {
			return e
		}
		app.Print(result, func(w io.Writer) { fmt.Fprintln(w, "Preview closed") })
		return nil
	}}
	group.AddCommand(start, stop)
	root.AddCommand(group)
}
