package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/scaffold"
	"github.com/spf13/cobra"
)

func init() { Register(addInit) }

func addInit(root *cobra.Command, app *App) {
	var template, appID, name string
	var force, list bool
	cmd := &cobra.Command{
		Use:   "init <directory>",
		Short: "Create a new app project from a starter template",
		Long: "Copy an embedded starter template (EX-01) into a new directory, rewrite smush.toml and " +
			"package.json for the new project, and replace workspace:* SDK dependencies with file: placeholders. " +
			"Nothing in the new project is executed. Existing files are never overwritten.",
		Example: "  smush init ./counter --template counter --app-id com.example.counter --json\n" +
			"  smush init --list",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if list {
				if len(args) > 0 {
					return httpx.Errorf(httpx.CodeInvalidArgument, "--list does not take a directory")
				}
				return printTemplates(app)
			}
			if len(args) != 1 {
				return &ExitError{Problem: httpx.Errorf(httpx.CodeInvalidArgument, "smush init needs a target directory"), Usage: true}
			}
			if template == "" {
				return httpx.Errorf(httpx.CodeInvalidArgument, "--template is required (see smush init --list)")
			}
			res, err := scaffold.Init(scaffold.Options{
				Dir: args[0], Template: template, AppID: appID, Name: name, Force: force,
			})
			if err != nil {
				return err
			}
			app.Print(res, func(w io.Writer) {
				fmt.Fprintf(w, "created %s from template %s\n", res.Dir, res.Template)
				fmt.Fprintf(w, "  id:    %s\n  name:  %s\n  files: %d\n", res.AppID, res.Name, len(res.Files))
				for _, f := range res.Files {
					fmt.Fprintf(w, "    %s\n", f)
				}
				for _, s := range res.NextSteps {
					fmt.Fprintf(w, "next: %s\n", s)
				}
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&template, "template", "", "Template name (see smush init --list)")
	cmd.Flags().BoolVar(&list, "list", false, "List embedded templates and exit")
	cmd.Flags().StringVar(&appID, "app-id", "", "App id written to smush.toml (default local.<directory>)")
	cmd.Flags().StringVar(&name, "name", "", "Display name written to smush.toml (default: directory name)")
	cmd.Flags().BoolVar(&force, "force", false, "Copy into an existing directory (existing files are still never overwritten)")
	root.AddCommand(cmd)
}

func printTemplates(app *App) error {
	tmpls, err := scaffold.List()
	if err != nil {
		return err
	}
	app.Print(map[string]any{"templates": tmpls}, func(w io.Writer) {
		if len(tmpls) == 0 {
			fmt.Fprintln(w, "no templates are embedded; run scripts/sync-templates.sh after adding examples/<name>")
			return
		}
		for _, t := range tmpls {
			fmt.Fprintf(w, "%-16s %3d files  %s\n", t.Name, t.Files, strings.TrimSpace(t.Description))
		}
	})
	return nil
}
