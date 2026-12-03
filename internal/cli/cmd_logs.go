package cli

import (
	"fmt"
	"io"
	"net/url"
	"strconv"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/obs"
	"github.com/spf13/cobra"
)

func init() { Register(addLogs) }
func addLogs(root *cobra.Command, app *App) {
	var appID, device, level, since string
	var follow bool
	cmd := &cobra.Command{Use: "logs", Args: cobra.NoArgs, Short: "Read app logs", RunE: func(cmd *cobra.Command, _ []string) error {
		c, e := app.Client()
		if e != nil {
			return e
		}
		q := url.Values{}
		for k, v := range map[string]string{"app": appID, "device": device, "level": level, "since": since} {
			if v != "" {
				q.Set(k, v)
			}
		}
		for {
			var page httpx.Page[obs.AppLog]
			if e = c.Do(cmd.Context(), "GET", "/admin/logs?"+q.Encode(), nil, &page); e != nil {
				return e
			}
			for _, entry := range page.Items {
				if app.JSON {
					app.Stream(entry)
				} else {
					fmt.Fprintf(app.Out, "%s %s %s %s\n", entry.CreatedAt, entry.Level, entry.AppID, entry.Message)
				}
				q.Set("cursor", strconv.FormatInt(entry.ID, 10))
			}
			if page.NextCursor != nil {
				q.Set("cursor", *page.NextCursor)
				continue
			}
			if !follow {
				if len(page.Items) == 0 && !app.JSON {
					_, _ = io.WriteString(app.Out, "")
				}
				return nil
			}
			t := time.NewTimer(2 * time.Second)
			select {
			case <-cmd.Context().Done():
				t.Stop()
				return cmd.Context().Err()
			case <-t.C:
			}
		}
	}}
	cmd.Flags().StringVar(&appID, "app", "", "Filter app")
	cmd.Flags().StringVar(&device, "device", "", "Filter device")
	cmd.Flags().StringVar(&level, "level", "", "Filter level")
	cmd.Flags().StringVar(&since, "since", "", "Filter since RFC3339 time")
	cmd.Flags().BoolVar(&follow, "follow", false, "Follow new entries")
	root.AddCommand(cmd)
}
