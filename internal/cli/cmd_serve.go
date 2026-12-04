package cli

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"github.com/dbirks/smush/internal/api"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/obs"
	"github.com/dbirks/smush/internal/version"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

func init() {
	Register(addServe)
}

func addServe(root *cobra.Command, app *App) {
	var (
		listen          string
		previewListen   string
		tlsCert         string
		tlsKey          string
		dataDir         string
		devInsecureHTTP bool
		noOpen          bool
	)

	serveCmd := &cobra.Command{
		Use:     "serve",
		Short:   "Start the Smush server",
		Long:    "Start the Smush HTTP(S) control server, isolated preview origin, and job runner.",
		Example: "  smush serve --listen 127.0.0.1:8080 --no-open",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			home := dataDir
			if home == "" {
				home = app.Home
			}
			paths, err := config.ResolvePaths(home)
			if err != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "%s", err)
			}
			cfg, err := config.LoadServer(paths)
			if err != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "%s", err)
			}

			flags := cmd.Flags()
			if flags.Changed("listen") {
				cfg.Listen = listen
				if !flags.Changed("preview-listen") {
					derived, err := config.DefaultPreviewListen(cfg.Listen)
					if err != nil {
						return httpx.Errorf(httpx.CodeInvalidArgument, "%s", err)
					}
					cfg.PreviewListen = derived
				}
			}
			if flags.Changed("preview-listen") {
				cfg.PreviewListen = previewListen
			}
			if flags.Changed("tls-cert") {
				cfg.TLSCert = tlsCert
			}
			if flags.Changed("tls-key") {
				cfg.TLSKey = tlsKey
			}
			if flags.Changed("dev-insecure-http") {
				cfg.DevInsecureHTTP = devInsecureHTTP
			}

			if err := cfg.Validate(); err != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "%s", err)
			}

			if cfg.DevInsecureHTTP {
				fmt.Fprint(app.Err, ""+
					"========================================================================\n"+
					"WARNING: --dev-insecure-http is enabled!\n"+
					"Plain HTTP is exposed without TLS. Do NOT use real secrets, device\n"+
					"enrollment, or production data in this mode (S-04).\n"+
					"========================================================================\n")
			}

			var lvl slog.Level
			if err := lvl.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
				lvl = slog.LevelInfo
			}
			logger := serveLogger(app.Err, lvl)
			// Masked INTERNAL errors are logged through the redacting handler (api-error-leaks).
			httpx.SetLogger(logger)

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			srv, err := api.New(ctx, api.Options{
				Paths:   paths,
				Server:  cfg,
				Log:     logger,
				Version: version.Info(),
			})
			if err != nil {
				if errors.Is(err, config.ErrLocked) {
					return httpx.Errorf(httpx.CodeConflict, "%s", err)
				}
				return err
			}
			defer func() { _ = srv.Close() }()

			tok, created, err := srv.Bootstrap(ctx)
			if err != nil {
				return err
			}
			if created && (isLoopbackListen(cfg.Listen) || isOutTTY(app.Out)) {
				printBootstrapToken(app.Err, tok)
			}

			dashURL := dashboardURLForServer(cfg)
			fmt.Fprintf(app.Out, "Dashboard: %s\n", dashURL)
			if !noOpen {
				if err := openBrowserIfAvailable(dashURL); err != nil {
					fmt.Fprintf(app.Err, "warning: %v\n", err)
				}
			}

			return srv.Run(ctx)
		},
	}

	serveCmd.Flags().StringVar(&listen, "listen", config.DefaultListen, "Admin listen address (host:port)")
	serveCmd.Flags().StringVar(&previewListen, "preview-listen", "", "Preview origin listen address (host:port)")
	serveCmd.Flags().StringVar(&tlsCert, "tls-cert", "", "Path to TLS certificate PEM file")
	serveCmd.Flags().StringVar(&tlsKey, "tls-key", "", "Path to TLS private key PEM file")
	serveCmd.Flags().StringVar(&dataDir, "data-dir", "", "Override Smush home directory (config, data, cache)")
	serveCmd.Flags().BoolVar(&devInsecureHTTP, "dev-insecure-http", false, "Allow non-loopback plain HTTP (development only)")
	serveCmd.Flags().BoolVar(&noOpen, "no-open", false, "Do not open the dashboard URL in a browser")
	root.AddCommand(serveCmd)

	var dashNoOpen bool
	dashCmd := &cobra.Command{
		Use:     "dashboard",
		Short:   "Print or open the Smush dashboard URL",
		Long:    "Print the local Smush web console URL and optionally open it in a browser.",
		Example: "  smush dashboard --no-open",
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			dashURL := strings.TrimRight(app.Server, "/")
			if dashURL == "" {
				dashURL = "http://" + config.DefaultListen
			}
			// Reject anything that is not a plain http(s) URL before it reaches the browser
			// opener or the user's clipboard (M1-R-012): `smush dashboard --server file:///etc/passwd`
			// must be a usage error, not an xdg-open invocation.
			if err := validateBrowserURL(dashURL); err != nil {
				return err
			}
			app.Print(map[string]any{"url": dashURL}, func(w io.Writer) {
				fmt.Fprintln(w, dashURL)
			})
			if !dashNoOpen {
				return openBrowserIfAvailable(dashURL)
			}
			return nil
		},
	}
	dashCmd.Flags().BoolVar(&dashNoOpen, "no-open", false, "Do not open the URL in a browser")
	root.AddCommand(dashCmd)
}

// serveLogger builds the logger `smush serve` writes to stderr. It is the redacting obs handler
// (M9-002, docs/reviews/e2e-login-fix-review.md M-02), not a plain JSON handler: request and panic
// records may carry cookie, authorization or CSRF values, and the operator bootstrap token is never
// logged (it is printed outside the logging pipeline by printBootstrapToken). obs.NewLogger keeps
// the JSON line format that docs/AGENT-WORKFLOW.md and scripts/e2e-preview.sh parse.
func serveLogger(w io.Writer, level slog.Level) *slog.Logger {
	return obs.NewLogger(w, level)
}

// printBootstrapToken prints the one-time bootstrap token for the operator. It is deliberately a
// plain write to stderr, outside the logging pipeline, so nothing masks the value the operator has
// to paste into `smush login --bootstrap` (scripts/e2e-preview.sh greps the exact "Token: " line).
func printBootstrapToken(w io.Writer, tok string) {
	fmt.Fprintf(w,
		"First run: redeem this one-time token within 15 minutes:\n"+
			"  smush login --bootstrap   (paste token)\n"+
			"Token: %s\n", tok)
}

func isOutTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && isatty.IsTerminal(f.Fd())
}

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func dashboardURLForServer(cfg config.Server) string {
	if cfg.PublicURL != "" {
		return strings.TrimRight(cfg.PublicURL, "/")
	}
	scheme := "http"
	if cfg.TLSCert != "" {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return scheme + "://" + cfg.Listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	u := url.URL{Scheme: scheme, Host: net.JoinHostPort(host, port)}
	return u.String()
}

func canOpenBrowser() bool {
	switch runtime.GOOS {
	case "darwin", "windows":
		return true
	default:
		return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
	}
}

// validateBrowserURL accepts only a plain http(s) URL with a host, no credentials and no
// whitespace or control characters, and never an option-looking string: the value is passed as an
// argument to xdg-open / open / rundll32 (M1-R-012).
func validateBrowserURL(targetURL string) error {
	if strings.TrimSpace(targetURL) != targetURL || targetURL == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "not a browser URL: %q", redactURL(targetURL))
	}
	if strings.HasPrefix(targetURL, "-") {
		return httpx.Errorf(httpx.CodeInvalidArgument, "not a browser URL: %q starts with a dash", redactURL(targetURL))
	}
	for _, r := range targetURL {
		if r <= 0x20 || r == 0x7f {
			return httpx.Errorf(httpx.CodeInvalidArgument, "not a browser URL: %q contains whitespace or control characters",
				redactURL(targetURL))
		}
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "not a browser URL: %q: %v", redactURL(targetURL), err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "not a browser URL: %q must be http or https", redactURL(targetURL))
	}
	if u.Host == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "not a browser URL: %q has no host", redactURL(targetURL))
	}
	if u.User != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "not a browser URL: %q must not contain credentials", redactURL(targetURL))
	}
	return nil
}

// redactURL bounds how much of an untrusted URL is echoed back in an error.
func redactURL(s string) string {
	if len(s) <= 120 {
		return s
	}
	return s[:117] + "..."
}

// openBrowserIfAvailable opens targetURL in the desktop browser when this environment has one. It
// never opens anything it cannot describe as an http(s) URL, and a failure to launch is not fatal.
func openBrowserIfAvailable(targetURL string) error {
	if err := validateBrowserURL(targetURL); err != nil {
		return err
	}
	if !canOpenBrowser() {
		return nil
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", targetURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	_ = cmd.Start()
	return nil
}
