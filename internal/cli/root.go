package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/version"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

type App struct {
	Out, Err             io.Writer
	JSON, NonInteractive bool
	Server, Home         string
	Client               func() (*Client, error)
	input                io.Reader

	// ran records that a command body started, so Execute can tell a Cobra usage error
	// (unknown command/flag, missing required flag, bad argument count) from a command
	// failure. CLI-01 requires every usage error to exit 2 (M1-R-012).
	ran bool
}

func newRoot(app *App) *cobra.Command {
	root := &cobra.Command{Use: "smush", Short: "Manage your Smush instance", Long: "Manage a self-hosted Smush instance and its applications.", Example: "  smush version --json", SilenceUsage: true, SilenceErrors: true}
	root.SetOut(app.Out)
	root.SetErr(app.Err)
	root.SetIn(app.input)
	// Cobra only registers --version when Version is non-empty. The template mirrors the human
	// output of `smush version` (CLI-01: the flag and the subcommand must agree); --json is not
	// consulted because Cobra short-circuits the flag before PersistentPreRunE runs.
	root.Version = version.Version
	root.SetVersionTemplate("{{.Version}}\n")
	root.PersistentFlags().BoolVar(&app.JSON, "json", false, "Output JSON")
	root.PersistentFlags().StringVar(&app.Server, "server", os.Getenv("SMUSH_SERVER"), "Server URL")
	root.PersistentFlags().BoolVar(&app.NonInteractive, "non-interactive", app.NonInteractive, "Disable prompts")
	root.PersistentFlags().StringVar(&app.Home, "home", os.Getenv("SMUSH_HOME"), "Smush home directory")
	root.PersistentFlags().String("output", "", "Output file")
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if app.Server == "" {
			p, err := config.ResolvePaths(app.Home)
			if err != nil {
				return err
			}
			cfg, err := config.LoadServer(p)
			if err != nil {
				return err
			}
			app.Server = dashboardURLForServer(cfg)
		}
		return nil
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &ExitError{Problem: httpx.Errorf(httpx.CodeInvalidArgument, "%s", err), Usage: true}
	})
	app.Client = func() (*Client, error) {
		token, err := resolveToken(app.Home)
		if err != nil {
			return nil, err
		}
		return &Client{BaseURL: app.Server, Token: token}, nil
	}
	addVersion(root, app)
	addDoctor(root, app)
	addLogin(root, app)
	for _, f := range registry {
		f(root, app)
	}
	wrapArgs(root, app)
	return root
}

// wrapArgs walks the command tree once every command is registered: it turns argument
// validator failures into usage ExitErrors (exit 2) and records that a command body ran, so
// Execute can classify the remaining Cobra usage errors (M1-R-012).
func wrapArgs(cmd *cobra.Command, app *App) {
	if cmd.RunE != nil {
		original := cmd.RunE
		cmd.RunE = func(c *cobra.Command, args []string) error {
			app.ran = true
			return original(c, args)
		}
	} else if cmd.Run != nil {
		original := cmd.Run
		cmd.Run = func(c *cobra.Command, args []string) {
			app.ran = true
			original(c, args)
		}
	}
	if cmd.Args != nil {
		original := cmd.Args
		cmd.Args = func(c *cobra.Command, args []string) error {
			if err := original(c, args); err != nil {
				return &ExitError{Problem: httpx.Errorf(httpx.CodeInvalidArgument, "%s", err), Usage: true}
			}
			return nil
		}
	}
	for _, child := range cmd.Commands() {
		wrapArgs(child, app)
	}
}

func Execute() int {
	app := &App{Out: os.Stdout, Err: os.Stderr, input: os.Stdin, NonInteractive: !isatty.IsTerminal(os.Stdin.Fd())}
	return app.run(newRoot(app))
}

// run executes the command tree and maps the outcome to a process exit code. Anything Cobra
// rejected before a command body ran is a usage error and exits 2 (CLI-01, M1-R-012); command
// failures report their own Problem.
func (app *App) run(root *cobra.Command) int {
	err := root.Execute()
	if err == nil {
		return 0
	}
	if usageError(err, app.ran) && problemFrom(err) == nil {
		err = &ExitError{Problem: httpx.Errorf(httpx.CodeInvalidArgument, "%s", err), Usage: true}
	}
	app.printError(err)
	return exitCode(err)
}

func (app *App) Confirm(flagValue bool, what string) error {
	if flagValue {
		return nil
	}
	if app.NonInteractive {
		return &ExitError{Problem: httpx.Errorf(httpx.CodeInvalidArgument, "pass --confirm to %s", what), Usage: true}
	}
	fmt.Fprintf(app.Err, "%s? [y/N] ", what)
	line, err := bufio.NewReader(app.input).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(line), "y") || strings.EqualFold(strings.TrimSpace(line), "yes") {
		return nil
	}
	return httpx.Errorf(httpx.CodeDenied, "confirmation declined")
}
