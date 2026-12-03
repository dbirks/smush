package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/dbirks/smush/internal/skills"
	"github.com/spf13/cobra"
)

func init() { Register(addSkills) }

type skillFlags struct {
	agent    string
	scope    string
	project  string
	home     string
	dryRun   bool
	force    bool
	userHome string
}

func addSkills(root *cobra.Command, app *App) {
	cmd := &cobra.Command{Use: "skills", Short: "List and install the bundled agent skills",
		Example: "  smush skills list --json\n  smush skills install --agent claude-code --scope project --dry-run"}

	f := &skillFlags{}

	list := &cobra.Command{Use: "list", Short: "List embedded skills (versioned with the CLI)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			all, err := skills.List()
			if err != nil {
				return err
			}
			app.Print(map[string]any{"skills": all, "agents": skills.Agents(), "scopes": skills.Scopes()}, func(w io.Writer) {
				for _, s := range all {
					fmt.Fprintf(w, "%s %s\n", s.Name, s.Version)
					fmt.Fprintf(w, "  %s\n", s.Description)
					for _, file := range s.Files {
						fmt.Fprintf(w, "  %8d  %s\n", file.Size, file.Path)
					}
				}
			})
			return nil
		}}

	install := &cobra.Command{Use: "install [skill]", Short: "Install skills into an agent's skills directory",
		Long: "Copy embedded skills into the directory the selected agent reads " +
			"(claude-code: .claude/skills, codex and generic: .agents/skills; see internal/skills/README.md). " +
			"--dry-run prints the planned files without writing. Files we do not own are never overwritten, even with --force. " +
			"Shell profiles are never touched.",
		Example: "  smush skills install --agent claude-code --scope project --dry-run --json\n" +
			"  smush skills install --agent codex --scope user --force",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := skills.Options{Agent: f.agent, Scope: f.scope, Project: f.project, Home: f.userHome, DryRun: f.dryRun, Force: f.force}
			if len(args) == 1 {
				opts.Skill = args[0]
			}
			res, err := skills.Install(opts)
			if err != nil {
				return err
			}
			app.Print(res, func(w io.Writer) {
				for _, r := range res {
					mode := "installed"
					if r.DryRun {
						mode = "planned"
					}
					fmt.Fprintf(w, "%s %s %s in %s\n", mode, r.Skill, r.Version, r.Dir)
					for _, p := range r.Planned {
						fmt.Fprintf(w, "  %-10s %s\n", p.Action, p.Path)
					}
					if !r.DryRun {
						fmt.Fprintf(w, "  %s\n", skills.MarkerName)
					}
				}
			})
			return nil
		}}

	uninstall := &cobra.Command{Use: "uninstall [skill]", Short: "Remove installed skill files we own and did not change",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := skills.Options{Agent: f.agent, Scope: f.scope, Project: f.project, Home: f.userHome}
			if len(args) == 1 {
				opts.Skill = args[0]
			}
			res, err := skills.Uninstall(opts)
			if err != nil {
				return err
			}
			app.Print(res, func(w io.Writer) {
				if len(res) == 0 {
					fmt.Fprintln(w, "nothing to remove: no .smush-skill.json marker found")
					return
				}
				for _, r := range res {
					fmt.Fprintf(w, "%s: removed %d file(s) from %s\n", r.Skill, len(r.Removed), r.Dir)
					for _, k := range r.Kept {
						fmt.Fprintf(w, "  kept (modified or symlink): %s\n", k)
					}
				}
			})
			return nil
		}}

	for _, c := range []*cobra.Command{install, uninstall} {
		c.Flags().StringVar(&f.agent, "agent", "", "Target agent: "+strings.Join(skills.Agents(), " | "))
		c.Flags().StringVar(&f.scope, "scope", "", "Install scope: "+strings.Join(skills.Scopes(), " | "))
		c.Flags().StringVar(&f.project, "project", "", "Project directory for --scope project (default: cwd)")
		c.Flags().StringVar(&f.userHome, "user-home", "", "Home directory for --scope user (default: $HOME)")
	}
	install.Flags().BoolVar(&f.dryRun, "dry-run", false, "Print the plan without writing anything")
	install.Flags().BoolVar(&f.force, "force", false, "Replace skill files you modified (never replaces files we do not own)")

	cmd.AddCommand(list, install, uninstall)
	root.AddCommand(cmd)
}
