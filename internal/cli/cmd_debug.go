package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

func init() { Register(addDebug) }
func addDebug(root *cobra.Command, app *App) {
	group := &cobra.Command{Use: "debug", Short: "Manage device debug sessions"}
	var appID, device string
	var ttl time.Duration
	start := &cobra.Command{Use: "start", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if appID == "" || device == "" || ttl < time.Second || ttl > time.Hour || ttl%time.Second != 0 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "app, device and a whole-second TTL up to one hour are required")
		}
		c, e := app.Client()
		if e != nil {
			return e
		}
		var result map[string]any
		if e = c.Do(cmd.Context(), "POST", "/debug/sessions", map[string]any{"appId": appID, "deviceId": device, "ttlSeconds": int(ttl.Seconds())}, &result); e != nil {
			return e
		}
		app.Print(result, func(w io.Writer) { fmt.Fprintln(w, result["id"]) })
		return nil
	}}
	start.Flags().StringVar(&appID, "app", "", "App ID")
	start.Flags().StringVar(&device, "device", "", "Device ID")
	start.Flags().DurationVar(&ttl, "ttl", 15*time.Minute, "Session lifetime")
	stop := &cobra.Command{Use: "stop SESSION", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if strings.ContainsAny(args[0], "/\\?#") {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid session ID")
		}
		c, e := app.Client()
		if e != nil {
			return e
		}
		var result any
		if e = c.Do(cmd.Context(), "POST", "/debug/sessions/"+args[0]+"/close", map[string]any{}, &result); e != nil {
			return e
		}
		app.Print(result, func(w io.Writer) { fmt.Fprintln(w, "Debug session closed") })
		return nil
	}}
	group.AddCommand(start, stop)
	root.AddCommand(group)
}
