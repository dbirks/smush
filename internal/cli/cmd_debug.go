package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"os"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

// debugCommandKinds mirrors the server allowlist in internal/debugsess (Service.command).
// A kind outside it is refused locally, so a typo never opens a session-scoped POST.
var debugCommandKinds = []string{"snapshot", "tap", "input", "scroll", "wait", "screenshot", "inspect", "logs"}

// debugPollInterval is the gap between command-status polls. It is a variable so tests
// can shrink it; the total wait is bounded by --wait.
var debugPollInterval = 500 * time.Millisecond

// pngMagic is the fixed PNG signature every screenshot payload must start with.
var pngMagic = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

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
		if e := checkDebugID("session", args[0]); e != nil {
			return e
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
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, e := app.Client()
		if e != nil {
			return e
		}
		var page debugSessionList
		if e = c.Do(cmd.Context(), "GET", "/debug/sessions", nil, &page); e != nil {
			return e
		}
		app.Print(page, func(w io.Writer) {
			for _, s := range page.Items {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.ID, s.AppID, s.DeviceID, s.ExpiresAt, s.Status)
			}
		})
		return nil
	}}
	var argsJSON, output string
	var wait time.Duration
	command := &cobra.Command{Use: "command SESSION KIND", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		sid, kind := args[0], args[1]
		if e := checkDebugID("session", sid); e != nil {
			return e
		}
		if !debugKindAllowed(kind) {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid command kind %q; expected one of %s", kind, strings.Join(debugCommandKinds, "|"))
		}
		if wait < time.Millisecond || wait > 10*time.Minute {
			return httpx.Errorf(httpx.CodeInvalidArgument, "--wait must be between 1ms and 10m")
		}
		if output != "" && kind != "screenshot" {
			return httpx.Errorf(httpx.CodeInvalidArgument, "--output is only valid for the screenshot command")
		}
		payloadArgs := json.RawMessage("{}")
		if argsJSON != "" {
			var obj map[string]any
			if e := json.Unmarshal([]byte(argsJSON), &obj); e != nil || obj == nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "--args-json must be a JSON object")
			}
			b, e := json.Marshal(obj)
			if e != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "--args-json must be a JSON object: %v", e)
			}
			payloadArgs = b
		}
		c, e := app.Client()
		if e != nil {
			return e
		}
		ctx := cmd.Context()
		var posted struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if e = c.Do(ctx, "POST", "/debug/sessions/"+sid+"/commands", map[string]any{"kind": kind, "args": payloadArgs}, &posted); e != nil {
			return e
		}
		if e := checkDebugID("command", posted.ID); e != nil {
			return e
		}
		path := "/debug/sessions/" + sid + "/commands/" + posted.ID
		deadline := time.Now().Add(wait)
		for {
			var result map[string]any
			if e = c.Do(ctx, "GET", path, nil, &result); e != nil {
				return e
			}
			status, _ := result["status"].(string)
			if status == "done" || status == "failed" {
				return printDebugCommand(app, kind, output, result)
			}
			left := time.Until(deadline)
			if left <= 0 {
				return httpx.Errorf(httpx.CodeTimeout, "command %s did not finish within %s (last status %q)", posted.ID, wait, status)
			}
			d := debugPollInterval
			if d > left {
				d = left
			}
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				return httpx.Errorf(httpx.CodeTimeout, "waiting for command %s cancelled: %v", posted.ID, ctx.Err())
			case <-t.C:
			}
		}
	}}
	command.Flags().StringVar(&argsJSON, "args-json", "", "Command arguments as a JSON object")
	command.Flags().DurationVar(&wait, "wait", 30*time.Second, "Maximum time to wait for the device result")
	command.Flags().StringVar(&output, "output", "", "Write the screenshot PNG to this file")
	group.AddCommand(start, stop, list, command)
	root.AddCommand(group)
}

// checkDebugID rejects the path/URL metacharacters in an id used in a request path, the
// same guard `debug stop` has always applied.
func checkDebugID(kind, id string) error {
	if id == "" || strings.ContainsAny(id, "/\\?#") {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid %s ID", kind)
	}
	return nil
}

func debugKindAllowed(kind string) bool {
	for _, k := range debugCommandKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// debugSessionList is the GET /debug/sessions payload.
type debugSessionList struct {
	Items []debugSessionRow `json:"items"`
}

type debugSessionRow struct {
	ID        string `json:"id"`
	AppID     string `json:"appId"`
	DeviceID  string `json:"deviceId"`
	Status    string `json:"status"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
}

// printDebugCommand renders a finished device command. A failed command is returned as the
// device's own problem; a screenshot with --output is written to disk and its base64 blob is
// never echoed in text mode.
func printDebugCommand(app *App, kind, output string, result map[string]any) error {
	status, _ := result["status"].(string)
	if status == "failed" {
		return debugCommandFailure(result["error"])
	}
	var saved string
	if kind == "screenshot" && output != "" {
		e, err := writeDebugScreenshot(output, result["result"])
		if err != nil {
			return err
		}
		saved = e
	}
	app.Print(result, func(w io.Writer) {
		if saved != "" {
			fmt.Fprintln(w, saved)
		}
		b, _ := json.Marshal(debugResultView(result))
		fmt.Fprintln(w, string(b))
	})
	return nil
}

// writeDebugScreenshot decodes the base64 PNG a screenshot command returned, checks that it
// really is a PNG before touching the filesystem, and writes it with owner-only permissions.
func writeDebugScreenshot(path string, v any) (string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", httpx.Errorf(httpx.CodeInternal, "screenshot result is not an object")
	}
	encoded, ok := m["png"].(string)
	if !ok {
		return "", httpx.Errorf(httpx.CodeInternal, "screenshot result has no png")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInternal, "screenshot png is not valid base64: %v", err)
	}
	if !bytes.HasPrefix(data, pngMagic) {
		return "", httpx.Errorf(httpx.CodeInternal, "screenshot result is not a PNG")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInternal, "cannot read screenshot PNG header: %v", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		return "", err
	}
	return fmt.Sprintf("screenshot %s %d bytes %dx%d", path, len(data), cfg.Width, cfg.Height), nil
}

// debugResultView is the human view of a command result: the whole envelope, with a screenshot's
// base64 payload replaced by its size so terminal output stays readable.
func debugResultView(result map[string]any) map[string]any {
	view := make(map[string]any, len(result))
	for k, v := range result {
		view[k] = v
	}
	if m, ok := view["result"].(map[string]any); ok {
		if enc, ok := m["png"].(string); ok {
			inner := make(map[string]any, len(m))
			for k, v := range m {
				inner[k] = v
			}
			inner["png"] = fmt.Sprintf("<%d byte base64 PNG, use --output FILE.png>", len(enc))
			view["result"] = inner
		}
	}
	return view
}

// debugCommandFailure turns the device's error payload back into a problem.
func debugCommandFailure(v any) error {
	if v != nil {
		if b, err := json.Marshal(v); err == nil {
			var p httpx.Problem
			if json.Unmarshal(b, &p) == nil && p.Code != "" && p.Message != "" {
				return &p
			}
			var m map[string]any
			if json.Unmarshal(b, &m) == nil {
				if msg, ok := m["message"].(string); ok && strings.TrimSpace(msg) != "" {
					return httpx.Errorf(httpx.CodeInternal, "device command failed: %s", msg)
				}
			}
			return httpx.Errorf(httpx.CodeInternal, "device command failed: %s", string(b))
		}
	}
	return httpx.Errorf(httpx.CodeInternal, "device command failed")
}
