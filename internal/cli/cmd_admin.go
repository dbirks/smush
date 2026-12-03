package cli

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

func init() {
	Register(addAdmin)
}

func addAdmin(root *cobra.Command, app *App) {
	adminCmd := &cobra.Command{
		Use:   "admin",
		Short: "Administer the local Smush instance",
	}

	var username string
	setPasswordCmd := &cobra.Command{
		Use:   "set-password",
		Short: "Set the administrator password",
		Long: "Set the administrator password (reads twice without echo on a TTY, or one line from stdin when non-interactive).\n" +
			"Offline maintenance: takes the instance lock first, so it refuses to run against a data directory\n" +
			"a running server owns (S-02, CLI-01, M1-R-011).",
		Example: "  smush admin set-password",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pw, err := readAdminPassword(cmd.InOrStdin(), app.Err, app.NonInteractive)
			if err != nil {
				return err
			}
			paths, err := config.ResolvePaths(app.Home)
			if err != nil {
				return err
			}

			// There is no password endpoint in the HTTP API, so the only safe order is: probe
			// for a live server (better remedy text), then take the instance lock before opening
			// the database. The lock is the authoritative guard - the probe may miss a server on
			// another origin, and a server started between the two checks is caught by the lock.
			if serverHealthy(cmd.Context(), app.Server) {
				return errServerHoldsLock(app.Server)
			}
			release, err := config.Lock(paths)
			if err != nil {
				if errors.Is(err, config.ErrLocked) {
					return errServerHoldsLock(app.Server)
				}
				return err
			}
			defer func() { _ = release() }()

			db, err := store.Open(cmd.Context(), paths.DBPath())
			if err != nil {
				return err
			}
			defer db.Close()

			svc := auth.New(db, nil)
			if err := svc.SetPassword(cmd.Context(), username, pw); err != nil {
				return err
			}
			app.Print(map[string]any{"username": username, "updated": true}, func(w io.Writer) {
				fmt.Fprintln(w, "Password updated")
			})
			return nil
		},
	}
	setPasswordCmd.Flags().StringVar(&username, "username", auth.AdminUsername, "Administrator username")
	adminCmd.AddCommand(setPasswordCmd)
	root.AddCommand(adminCmd)
}

// serverHealthy reports whether a live smush server answers GET <base>/healthz. It is only used to
// word the M1-R-011 remedy: the instance lock stays the authoritative guard, so an unreachable or
// misconfigured URL simply means "no server seen". Any HTTP status counts as an answer.
func serverHealthy(ctx context.Context, base string) bool {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		return false
	}
	c := &http.Client{Timeout: 750 * time.Millisecond}
	if u.Scheme == "https" {
		// Local instances use a self-signed certificate (S-01); this probe carries no
		// credentials and reads a public endpoint, so it does not verify the chain.
		c.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return true
}

// errServerHoldsLock is the M1-R-011 answer when the data directory is in use: offline maintenance
// must not touch a database a server is writing.
func errServerHoldsLock(server string) *httpx.Problem {
	where := server
	if where == "" {
		where = "the local server"
	}
	return httpx.Errorf(httpx.CodeUnavailable,
		"a smush server owns this data directory (%s); remedy: stop the server or use the console "+
			"(smush admin set-password is offline maintenance and holds the instance lock, see S-02)", where)
}

func readAdminPassword(in io.Reader, promptOut io.Writer, nonInteractive bool) (string, error) {
	if f, ok := in.(*os.File); ok && !nonInteractive && isatty.IsTerminal(f.Fd()) {
		r := bufio.NewReader(f)
		fmt.Fprint(promptOut, "New password: ")
		pw1, err := readLineNoEcho(f, r)
		fmt.Fprintln(promptOut)
		if err != nil {
			return "", err
		}
		fmt.Fprint(promptOut, "Confirm password: ")
		pw2, err := readLineNoEcho(f, r)
		fmt.Fprintln(promptOut)
		if err != nil {
			return "", err
		}
		if pw1 != pw2 {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "passwords do not match")
		}
		if pw1 == "" {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "password must not be empty")
		}
		return pw1, nil
	}

	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	pw := strings.TrimRight(line, "\r\n")
	if pw == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "password must not be empty")
	}
	return pw, nil
}

func readLineNoEcho(f *os.File, r *bufio.Reader) (string, error) {
	if runtime.GOOS != "windows" {
		off := exec.Command("stty", "-echo")
		off.Stdin = f
		if err := off.Run(); err == nil {
			defer func() {
				on := exec.Command("stty", "echo")
				on.Stdin = f
				_ = on.Run()
			}()
		}
	}
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
