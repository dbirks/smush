package cli

import (
	"fmt"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

func addLogin(root *cobra.Command, app *App) {
	previousPreRun := root.PersistentPreRunE
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if app.Server == "" {
			p, err := config.ResolvePaths(app.Home)
			if err != nil {
				return err
			}
			b, err := os.ReadFile(filepath.Join(p.Config, "server-url"))
			if err == nil {
				app.Server = strings.TrimSpace(string(b))
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		return previousPreRun(cmd, args)
	}
	var stdin, bootstrap bool
	var label string
	cmd := &cobra.Command{Use: "login", Short: "Authenticate the CLI", Long: "Verify and store an admin token, or redeem a local bootstrap token.", Example: "  smush login --server http://127.0.0.1:8080 --token-stdin", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if stdin == bootstrap {
			return httpx.Errorf(httpx.CodeInvalidArgument, "specify exactly one of --token-stdin or --bootstrap")
		}
		u, err := url.Parse(app.Server)
		if err != nil || u.Hostname() == "" {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid server URL")
		}
		// M8-001: login always puts a credential on the wire (an admin token, or a
		// bootstrap token in the request body), so the URL policy runs first.
		if err := checkServerURL(u); err != nil {
			return err
		}
		if bootstrap {
			host := u.Hostname()
			ip := net.ParseIP(host)
			if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
				return httpx.Errorf(httpx.CodeForbidden, "bootstrap requires a local server")
			}
		}
		b, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 1<<20))
		if err != nil {
			return err
		}
		token := strings.TrimSpace(string(b))
		if token == "" {
			return httpx.Errorf(httpx.CodeInvalidArgument, "token is empty")
		}
		c := &Client{BaseURL: app.Server, Token: token}
		if bootstrap {
			var result struct {
				Token string `json:"token"`
			}
			c.Token = ""
			if err := c.Do(cmd.Context(), "POST", "/auth/bootstrap", map[string]string{"token": token, "label": label}, &result); err != nil {
				return err
			}
			token = result.Token
			if token == "" {
				return httpx.Errorf(httpx.CodeInternal, "server returned an empty token")
			}
		} else {
			if err := c.Do(cmd.Context(), "GET", "/auth/me", nil, nil); err != nil {
				return err
			}
		}
		p, err := config.ResolvePaths(app.Home)
		if err != nil {
			return err
		}
		if err = os.MkdirAll(p.Config, 0700); err != nil {
			return err
		}
		f, err := os.CreateTemp(p.Config, ".admin-token-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		if err = f.Chmod(0600); err == nil {
			_, err = f.WriteString(token + "\n")
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if err = os.Rename(f.Name(), filepath.Join(p.Config, "admin-token")); err != nil {
			return err
		}
		sf, err := os.CreateTemp(p.Config, ".server-url-*")
		if err != nil {
			return err
		}
		defer os.Remove(sf.Name())
		if err = sf.Chmod(0600); err == nil {
			_, err = sf.WriteString(app.Server + "\n")
		}
		if closeErr := sf.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if err = os.Rename(sf.Name(), filepath.Join(p.Config, "server-url")); err != nil {
			return err
		}
		app.Print(map[string]any{"server": app.Server}, func(w io.Writer) { fmt.Fprintln(w, "Login successful") })
		return nil
	}}
	cmd.Flags().BoolVar(&stdin, "token-stdin", false, "Read an admin token from stdin")
	cmd.Flags().BoolVar(&bootstrap, "bootstrap", false, "Redeem a local bootstrap token from stdin")
	cmd.Flags().StringVar(&label, "label", "CLI", "Token label")
	root.AddCommand(cmd)
}
