package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

type App struct {
	Out, Err             io.Writer
	JSON, NonInteractive bool
	Server, Home         string
	Client               func() (*Client, error)
	input                io.Reader
}

func newRoot(app *App) *cobra.Command {
	root := &cobra.Command{Use: "smush", Short: "Manage your Smush instance", Long: "Manage a self-hosted Smush instance and its applications.", Example: "  smush version --json", SilenceUsage: true, SilenceErrors: true}
	root.SetOut(app.Out)
	root.SetErr(app.Err)
	root.SetIn(app.input)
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
			app.Server = cfg.PublicURL
			if app.Server == "" {
				app.Server = "http://" + cfg.Listen
			}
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
	wrapArgs(root)
	return root
}

func wrapArgs(cmd *cobra.Command) {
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
		wrapArgs(child)
	}
}

func Execute() int {
	app := &App{Out: os.Stdout, Err: os.Stderr, input: os.Stdin, NonInteractive: !isatty.IsTerminal(os.Stdin.Fd())}
	root := newRoot(app)
	err := root.Execute()
	if err == nil {
		return 0
	}
	// Cobra's argument and command errors are usage errors; command errors should use Problem.
	var ee *ExitError
	if !asExit(err, &ee) && problemFrom(err) == nil && strings.HasPrefix(err.Error(), "unknown command ") {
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
