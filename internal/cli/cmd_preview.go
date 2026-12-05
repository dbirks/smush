package cli

import (
	"context"
	"fmt"
	"github.com/dbirks/smush/internal/config"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/sdkkit"
	"github.com/spf13/cobra"
)

func init() { Register(addPreview) }
func addPreview(root *cobra.Command, app *App) {
	group := &cobra.Command{Use: "preview", Short: "Manage preview sessions"}
	var profile string
	var generation int
	var headless bool
	start := &cobra.Command{Use: "start APP_ID", Args: cobra.ExactArgs(1), Short: "Create a preview session", RunE: func(cmd *cobra.Command, args []string) error {
		useDriver := headless || (!cmd.Flags().Changed("headless") && os.Getenv("DISPLAY") == "")
		var nodePath, repo string
		if useDriver {
			var err error
			nodePath, err = exec.LookPath("node")
			if err != nil {
				return httpx.Errorf(httpx.CodeUnavailable, "node is required for headless preview; install Node and Playwright or use --headless=false")
			}
			repo, err = previewRepo()
			if err != nil {
				return err
			}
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
		appID, err := resolvePreviewApp(cmd.Context(), client, args[0])
		if err != nil {
			return err
		}
		err = client.Do(cmd.Context(), "POST", "/preview/sessions", map[string]any{"appId": appID, "generation": generation, "profile": profile}, &session)
		if err != nil {
			return err
		}
		if useDriver {
			var token struct {
				Token string `json:"token"`
			}
			err = client.Do(cmd.Context(), "POST", "/preview/sessions/"+session.ID+"/driver-token", map[string]any{}, &token)
			if err == nil {
				err = launchPreviewDriver(app.Home, nodePath, repo, client.BaseURL, session.ID, token.Token)
			}
			if err != nil {
				var ignored any
				_ = client.Do(cmd.Context(), "POST", "/preview/sessions/"+session.ID+"/close", map[string]any{}, &ignored)
				return err
			}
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
		stopPreviewDriver(app.Home, args[0])
		app.Print(result, func(w io.Writer) { fmt.Fprintln(w, "Preview closed") })
		return nil
	}}
	group.AddCommand(start, stop)
	root.AddCommand(group)
}

// previewRepo locates the checkout to run the preview driver from. The walk itself is sdkkit's
// (FindSmushRepo: the nearest ancestor whose go.mod names the Smush module); preview adds the one
// requirement only it has, the driver script, and keeps walking when a checkout lacks it. SMUSH_REPO
// picks the directory to start from; the walk-up still applies to it.
func previewRepo() (string, error) {
	dir := os.Getenv("SMUSH_REPO")
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	for {
		root, ok := sdkkit.FindSmushRepo(dir)
		if !ok {
			break
		}
		if _, e := os.Stat(filepath.Join(root, "scripts", "preview-driver.mjs")); e == nil {
			return root, nil
		}
		parent := filepath.Dir(root)
		if parent == root {
			break
		}
		dir = parent
	}
	return "", httpx.Errorf(httpx.CodeUnavailable, "Smush repository not found; set SMUSH_REPO to the repository path")
}
func previewPIDFile(home, id string) (string, error) {
	p, err := config.ResolvePaths(home)
	if err != nil {
		return "", err
	}
	return filepath.Join(p.Cache, "preview", id+".pid"), nil
}

// previewDriverCommand builds the driver child. The one-time session token is not
// an argument (M8-002): it is written to a pipe whose write end is closed before the
// child starts, so no other local user can read it out of /proc or `ps`. The
// returned closer releases the parent's read end once the child has been started.
func previewDriverCommand(node, repo, origin, id, pidfile, token string) (*exec.Cmd, func(), error) {
	cmd := exec.Command(node, filepath.Join(repo, "scripts", "preview-driver.mjs"), origin, id, pidfile)
	cmd.Dir = repo
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, func() {}, err
	}
	closeAll := func() { pr.Close(); pw.Close() }
	if _, err := pw.Write([]byte(token + "\n")); err != nil {
		closeAll()
		return nil, func() {}, err
	}
	if err := pw.Close(); err != nil {
		pr.Close()
		return nil, func() {}, err
	}
	cmd.Stdin = pr
	return cmd, func() { pr.Close() }, nil
}

func launchPreviewDriver(home, node, repo, origin, id, token string) error {
	pidfile, err := previewPIDFile(home, id)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(pidfile), 0700); err != nil {
		return err
	}
	cmd, closeStdin, err := previewDriverCommand(node, repo, origin, id, pidfile, token)
	if err != nil {
		return httpx.Errorf(httpx.CodeUnavailable, "cannot start preview driver: %v", err)
	}
	detachProcess(cmd)
	if err = cmd.Start(); err != nil {
		closeStdin()
		return httpx.Errorf(httpx.CodeUnavailable, "cannot start preview driver: %v", err)
	}
	closeStdin()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err = <-done:
			return httpx.Errorf(httpx.CodeUnavailable, "preview driver exited: %v; install Playwright and its Chromium browser", err)
		case <-timer.C:
			_ = cmd.Process.Kill()
			return httpx.Errorf(httpx.CodeUnavailable, "preview driver did not start; check Playwright and Chromium installation")
		case <-tick.C:
			if data, e := os.ReadFile(pidfile); e == nil && strings.TrimSpace(string(data)) == strconv.Itoa(cmd.Process.Pid) {
				return nil
			}
		}
	}
}
func stopPreviewDriver(home, id string) {
	file, err := previewPIDFile(home, id)
	if err != nil {
		return
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err == nil && pid > 1 {
		if p, e := os.FindProcess(pid); e == nil {
			_ = p.Signal(syscall.SIGTERM)
		}
	}
	_ = os.Remove(file)
}

func resolvePreviewApp(ctx context.Context, client *Client, id string) (string, error) {
	if !strings.Contains(id, ".") {
		return id, nil
	}
	var page struct {
		Items []struct {
			ID    string `json:"id"`
			AppID string `json:"appId"`
		} `json:"items"`
		NextCursor *string `json:"nextCursor"`
	}
	path := "/apps"
	for {
		if err := client.Do(ctx, "GET", path, nil, &page); err != nil {
			return "", err
		}
		for _, item := range page.Items {
			if item.AppID == id {
				return item.ID, nil
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		path = "/apps?cursor=" + url.QueryEscape(*page.NextCursor)
	}
	return "", httpx.Errorf(httpx.CodeNotFound, "app %s not found", id)
}
