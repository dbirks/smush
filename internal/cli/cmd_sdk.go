package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/dbirks/smush/internal/sdkkit"
	"github.com/spf13/cobra"
)

func init() { Register(addSDK) }

func addSDK(root *cobra.Command, app *App) {
	sdkCmd := &cobra.Command{
		Use:   "sdk",
		Short: "Pack, install, and inspect the local Smush SDK",
		Example: "  smush sdk pack --output ./sdk-kit\n" +
			"  smush sdk install --project ./my-app\n" +
			"  smush sdk describe voice.dictate --target watchos --json",
	}

	packCmd := &cobra.Command{
		Use:   "pack",
		Short: "Build and pack the @smush/* SDK kit into a directory (source checkout only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			outputDir, _ := cmd.Flags().GetString("output")
			res, err := sdkkit.Pack(cmd.Context(), sdkkit.PackOptions{OutputDir: outputDir})
			if err != nil {
				return err
			}
			app.Print(res, func(w io.Writer) {
				fmt.Fprintf(w, "packed SDK kit %s (%d packages) into %s\n", res.KitVersion, len(res.Packages), res.OutputDir)
				for _, p := range res.Packages {
					fmt.Fprintf(w, "  %-18s %-8s %s\n", p.Name, p.Version, p.File)
				}
			})
			return nil
		},
	}
	packCmd.Flags().String("output", "", "Output directory for the packed SDK kit")

	var installProject, installKit string
	var installForce bool
	installCmd := &cobra.Command{
		Use:   "install",
		Short: "Install a local SDK kit into a project's vendor/smush-sdk directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := sdkkit.Install(sdkkit.InstallOptions{
				ProjectDir: installProject,
				KitDir:     installKit,
				Home:       app.Home,
				Force:      installForce,
			})
			if err != nil {
				return err
			}
			app.Print(res, func(w io.Writer) {
				fmt.Fprintf(w, "installed SDK kit %s into %s\n", res.KitVersion, res.VendorDir)
				for _, r := range res.RewrittenDeps {
					fmt.Fprintf(w, "  updated %s\n", r)
				}
			})
			return nil
		},
	}
	installCmd.Flags().StringVar(&installProject, "project", "", "Project directory containing package.json")
	installCmd.Flags().StringVar(&installKit, "kit", "", "SDK kit directory (default: $SMUSH_SDK_KIT or cache)")
	installCmd.Flags().BoolVar(&installForce, "force", false, "Allow downgrading an already-installed kit version")

	var target string
	describeCmd := &cobra.Command{
		Use:   "describe [method]",
		Short: "Print the embedded capability catalog, optionally filtered by method or target",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var method string
			if len(args) == 1 {
				method = args[0]
			}
			res, err := sdkkit.Describe(sdkkit.DescribeOptions{Method: method, Target: target})
			if err != nil {
				return err
			}
			if res.Method != nil {
				m := res.Method
				app.Print(m, func(w io.Writer) {
					grant := "none"
					if m.Grant != nil {
						grant = *m.Grant
					}
					fmt.Fprintf(w, "%s (v%d)\n", m.ID, m.Version)
					fmt.Fprintf(w, "  grant:       %s\n", grant)
					fmt.Fprintf(w, "  targets:     %s\n", strings.Join(m.Targets, ", "))
					fmt.Fprintf(w, "  location:    %s\n", m.Location)
					fmt.Fprintf(w, "  interaction: %s\n", m.Interaction)
					fmt.Fprintf(w, "  offline:     %s\n", m.Offline)
					fmt.Fprintf(w, "  timeoutMs:   %d\n", m.TimeoutMs)
					fmt.Fprintf(w, "  errors:      %s\n", strings.Join(m.Errors, ", "))
					fmt.Fprintf(w, "  description: %s\n", m.Description)
				})
				return nil
			}
			payload := map[string]any{
				"capabilities": res.Capabilities,
				"count":        len(res.Capabilities),
			}
			if res.Target != "" {
				payload["target"] = res.Target
			}
			app.Print(payload, func(w io.Writer) {
				if len(res.Capabilities) == 0 {
					fmt.Fprintln(w, "no capabilities matched")
					return
				}
				for _, c := range res.Capabilities {
					id, _ := c["id"].(string)
					offline, _ := c["offline"].(string)
					desc, _ := c["description"].(string)
					grant := "-"
					if g, ok := c["grant"].(*string); ok && g != nil {
						grant = *g
					} else if g, ok := c["grant"].(string); ok && g != "" {
						grant = g
					}
					fmt.Fprintf(w, "%-26s grant=%-18s offline=%-11s %s\n", id, grant, offline, desc)
				}
			})
			return nil
		},
	}
	describeCmd.Flags().StringVar(&target, "target", "", "Filter by target (watchos|ios|android|preview)")

	sdkCmd.AddCommand(packCmd, installCmd, describeCmd)
	root.AddCommand(sdkCmd)
}
