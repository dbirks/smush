package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

func init() { Register(addUI) }
func addUI(root *cobra.Command, app *App) {
	ui := &cobra.Command{Use: "ui", Short: "Control a preview session"}
	for _, name := range []string{"snapshot", "tap", "input", "scroll", "wait", "inspect", "logs", "screenshot"} {
		name := name
		var session, direction string
		var timeout int
		c := &cobra.Command{Use: name, Short: name + " in a preview", RunE: func(cmd *cobra.Command, args []string) error {
			if session == "" {
				return httpx.Errorf(httpx.CodeInvalidArgument, "--session is required")
			}
			payload := map[string]any{}
			switch name {
			case "tap", "inspect":
				if len(args) != 1 {
					return httpx.Errorf(httpx.CodeInvalidArgument, "%s requires a ref", name)
				}
				payload["ref"] = args[0]
			case "input":
				if len(args) != 2 {
					return httpx.Errorf(httpx.CodeInvalidArgument, "input requires a ref and text")
				}
				payload["ref"] = args[0]
				payload["text"] = args[1]
			case "scroll":
				if len(args) != 1 {
					return httpx.Errorf(httpx.CodeInvalidArgument, "scroll requires a ref")
				}
				payload["ref"] = args[0]
				payload["direction"] = direction
			case "wait":
				if len(args) != 1 {
					return httpx.Errorf(httpx.CodeInvalidArgument, "wait requires text")
				}
				payload["text"] = args[0]
			default:
				if len(args) != 0 {
					return httpx.Errorf(httpx.CodeInvalidArgument, "unexpected arguments")
				}
			}
			if timeout > 0 {
				payload["timeoutMs"] = timeout
			}
			result, err := relayCommand(cmd, app, session, name, payload)
			if err != nil {
				return err
			}
			if name == "screenshot" {
				output, _ := cmd.Flags().GetString("output")
				if output == "" {
					return httpx.Errorf(httpx.CodeInvalidArgument, "--output is required")
				}
				m, ok := result.(map[string]any)
				if !ok {
					return httpx.Errorf(httpx.CodeInternal, "invalid screenshot response")
				}
				encoded, ok := m["png"].(string)
				if !ok {
					return httpx.Errorf(httpx.CodeInternal, "missing screenshot PNG")
				}
				data, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil {
					return err
				}
				if err = writeOwnerOnly(output, data); err != nil {
					return err
				}
				app.Print(map[string]any{"output": output}, func(w io.Writer) { fmt.Fprintln(w, output) })
				return nil
			}
			printRelay(app, result)
			return nil
		}}
		c.Flags().StringVar(&session, "session", "", "Preview session ID")
		c.Flags().IntVar(&timeout, "timeout-ms", 0, "Maximum relay wait in milliseconds")
		if name == "screenshot" {
			c.Flags().String("output", "", "Output PNG file")
		}
		if name == "scroll" {
			c.Flags().StringVar(&direction, "direction", "down", "Scroll direction")
		}
		ui.AddCommand(c)
	}
	root.AddCommand(ui)
	runtimeCmd := root.Commands()
	var group *cobra.Command
	for _, c := range runtimeCmd {
		if c.Name() == "runtime" {
			group = c
			break
		}
	}
	if group == nil {
		group = &cobra.Command{Use: "runtime", Short: "Preview runtime tools"}
		root.AddCommand(group)
	}
	var session, file string
	eval := &cobra.Command{Use: "eval", Short: "Evaluate code in a preview sandbox", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if session == "" || file == "" {
			return httpx.Errorf(httpx.CodeInvalidArgument, "--session and --file are required")
		}
		b, e := os.ReadFile(file)
		if e != nil {
			return e
		}
		if len(b) > 65536 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "code exceeds 64 KiB")
		}
		result, e := relayCommand(cmd, app, session, "eval", map[string]any{"code": string(b)})
		if e != nil {
			return e
		}
		printRelay(app, result)
		return nil
	}}
	eval.Flags().StringVar(&session, "session", "", "Preview session ID")
	eval.Flags().StringVar(&file, "file", "", "JavaScript file")
	group.AddCommand(eval)
}
func relayCommand(cmd *cobra.Command, app *App, session, name string, args map[string]any) (any, error) {
	if strings.ContainsAny(session, "/\\?#") {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid session ID")
	}
	c, e := app.Client()
	if e != nil {
		return nil, e
	}
	c.HTTP = &http.Client{Timeout: 35 * time.Second}
	var reply struct {
		Status string         `json:"status"`
		Result any            `json:"result"`
		Error  *httpx.Problem `json:"error"`
	}
	e = c.Do(cmd.Context(), "POST", "/preview/sessions/"+session+"/commands", map[string]any{"command": name, "args": args}, &reply)
	if e != nil {
		return nil, e
	}
	if reply.Status == "failed" {
		if reply.Error == nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "preview command failed")
		}
		if reply.Error.Code == httpx.CodeStaleRevision {
			reply.Error.Message = "take a new snapshot"
		}
		return nil, reply.Error
	}
	return reply.Result, nil
}

// relayText renders one ui-tree field for the element table. Text is string-only
// (protocol/schemas/ui-tree.v1.json), so a missing field prints as the empty string rather than
// Go's <nil>, while a present-but-non-string value prints through %v and is quoted: that keeps the
// host's protocol violation visible instead of hiding it behind the same empty label a real
// "no label" produces.
func relayText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

func printRelay(app *App, result any) {
	app.Print(result, func(w io.Writer) {
		if m, ok := result.(map[string]any); ok {
			if elements, ok := m["elements"].([]any); ok {
				for _, v := range elements {
					if e, ok := v.(map[string]any); ok {
						fmt.Fprintf(w, "%s %s %q\n", relayText(e["ref"]), relayText(e["role"]), relayText(e["label"]))
					}
				}
				return
			}
		}
		b, _ := json.Marshal(result)
		fmt.Fprintln(w, string(b))
	})
}
