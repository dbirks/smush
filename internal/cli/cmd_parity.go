package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"

	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

func init() { Register(addParity) }

func printData(app *App, data any) {
	app.Print(data, func(w io.Writer) { b, _ := json.MarshalIndent(data, "", "  "); fmt.Fprintln(w, string(b)) })
}
func requestData(cmd *cobra.Command, app *App, method, path string, body any) error {
	c, err := app.Client()
	if err != nil {
		return err
	}
	var result any
	if err = c.Do(cmd.Context(), method, path, body, &result); err != nil {
		return err
	}
	printData(app, result)
	return nil
}
func addParity(root *cobra.Command, app *App) {
	var devDir string
	dev := &cobra.Command{Use: "dev", Short: "Build, upload and start a preview", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		p, err := build.LoadProject(devDir)
		if err != nil {
			return err
		}
		var output bytes.Buffer
		oldOut, oldJSON := app.Out, app.JSON
		app.Out, app.JSON = &output, true
		defer func() { app.Out, app.JSON = oldOut, oldJSON }()
		deploy, _, _ := root.Find([]string{"deploy"})
		if err = deploy.RunE(deploy, []string{devDir}); err != nil {
			return err
		}
		var deployed struct {
			Data any `json:"data"`
		}
		if err = json.Unmarshal(output.Bytes(), &deployed); err != nil {
			return err
		}
		output.Reset()
		preview, _, _ := root.Find([]string{"preview", "start"})
		if err = preview.RunE(preview, []string{p.Manifest.ID}); err != nil {
			return err
		}
		var session struct {
			Data any `json:"data"`
		}
		if err = json.Unmarshal(output.Bytes(), &session); err != nil {
			return err
		}
		app.Out, app.JSON = oldOut, oldJSON
		printData(app, map[string]any{"deploy": deployed.Data, "preview": session.Data})
		return nil
	}}
	dev.Flags().StringVar(&devDir, "project", ".", "Project directory")
	root.AddCommand(dev)
	var project string
	var buildTarget string
	var buildMinify bool
	buildCmd := &cobra.Command{Use: "build", Short: "Build a project",
		Long: "Build a project bundle with esbuild. Local builds stay unminified by default so stack traces " +
			"read well; `smush deploy` always minifies. The build is size-checked against the target budget " +
			"(2 MiB for watchos, 10 MiB for ios, android and preview) and warns once it passes 50 % of that limit.",
		Example: "  smush build --project .\n  smush build --minify --target watchos",
		Args:    cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := build.LoadProject(project)
			if err != nil {
				return err
			}
			result, err := build.Bundle(cmd.Context(), p, build.Options{Target: buildTarget, Minify: buildMinify})
			if err != nil {
				return err
			}
			reportBuild(app, result)
			output, err := cmd.Flags().GetString("output")
			if err != nil {
				return err
			}
			if output == "" {
				output = filepath.Join(p.Dir, ".smush", "build", "bundle.js")
			}
			manifestPath := filepath.Join(filepath.Dir(output), "manifest.json")
			if filepath.Clean(output) == filepath.Clean(manifestPath) {
				return fmt.Errorf("bundle output cannot be manifest.json")
			}
			runtime := p.Manifest.MinimumRuntime
			if runtime == "" {
				runtime = "1.0.0"
			}
			storage := 0
			if p.Manifest.Storage != nil {
				storage = p.Manifest.Storage.SchemaVersion
			}
			draft := map[string]any{"appId": p.Manifest.ID, "displayName": p.Manifest.Name, "runtimeRange": ">=" + runtime, "sdkVersion": "1.0.0", "targets": p.Manifest.Targets, "entryKind": p.Manifest.EntryKind, "requestedCapabilities": p.Manifest.Capabilities, "storageSchemaVersion": storage}
			if len(p.ConfigSchema) != 0 {
				draft["configSchema"] = p.ConfigSchema
			}
			if p.Manifest.Backend != nil {
				draft["backend"] = map[string]string{"kind": p.Manifest.Backend.Kind, "image": p.Manifest.Backend.Image}
			}
			manifest, err := json.MarshalIndent(draft, "", "  ")
			if err != nil {
				return err
			}
			if err = os.MkdirAll(filepath.Dir(output), 0755); err != nil {
				return err
			}
			if err = os.WriteFile(output, result.Bundle, 0644); err != nil {
				return err
			}
			if err = os.WriteFile(manifestPath, append(manifest, '\n'), 0644); err != nil {
				return err
			}
			printData(app, map[string]any{"appId": p.Manifest.ID, "bytes": result.Bytes, "size": result.Size, "inputs": result.Inputs, "warnings": result.Warnings, "bundlePath": output, "manifestPath": manifestPath})
			return nil
		}}
	buildCmd.Flags().StringVar(&project, "project", ".", "Project directory")
	buildCmd.Flags().BoolVar(&buildMinify, "minify", false, "Minify the bundle (the release path `smush deploy` always does)")
	buildCmd.Flags().StringVar(&buildTarget, "target", "preview", "Size budget to build against: watchos|ios|android|preview")
	root.AddCommand(buildCmd)
	apps, _, _ := root.Find([]string{"apps"})
	if apps != nil && apps.Name() == "apps" {
		var dir string
		validate := &cobra.Command{Use: "validate", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			p, e := build.LoadProject(dir)
			if e != nil {
				return e
			}
			printData(app, map[string]any{"appId": p.Manifest.ID, "valid": true})
			return nil
		}}
		validate.Flags().StringVar(&dir, "project", ".", "Project directory")
		apps.AddCommand(validate, &cobra.Command{Use: "inspect APP_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
			return requestData(cmd, app, "GET", "/apps/"+url.PathEscape(a[0]), nil)
		}})
	}
	devices := &cobra.Command{Use: "devices", Short: "Manage devices"}
	devices.AddCommand(&cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return requestData(cmd, app, "GET", "/devices", nil) }})
	var confirm bool
	revoke := &cobra.Command{Use: "revoke ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		if !confirm {
			return httpx.Errorf(httpx.CodeInvalidArgument, "pass --confirm to revoke a device")
		}
		return requestData(cmd, app, "POST", "/devices/"+url.PathEscape(a[0])+"/revoke", map[string]any{"confirm": true})
	}}
	revoke.Flags().BoolVar(&confirm, "confirm", false, "Confirm revocation")
	devices.AddCommand(revoke, &cobra.Command{Use: "capabilities ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		return requestData(cmd, app, "GET", "/devices/"+url.PathEscape(a[0])+"/capabilities", nil)
	}})
	root.AddCommand(devices)
	root.AddCommand(&cobra.Command{Use: "pair PHRASE", Short: "Approve a device pairing phrase", Example: "  smush pair 'example phrase'", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		return requestData(cmd, app, "POST", "/admin/enrollments/approve-phrase", map[string]string{"phrase": a[0]})
	}})
	cfg := &cobra.Command{Use: "config", Short: "Manage app configuration"}
	for _, op := range []string{"schema", "get", "set"} {
		op := op
		var device, file string
		var dry bool
		c := &cobra.Command{Use: op + " APP_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
			path := "/apps/" + url.PathEscape(a[0]) + "/config"
			if op == "schema" {
				path += "/schema"
			}
			q := url.Values{}
			if device != "" {
				q.Set("deviceId", device)
			}
			if dry {
				q.Set("dryRun", "1")
			}
			if len(q) > 0 {
				path += "?" + q.Encode()
			}
			if op != "set" {
				return requestData(cmd, app, "GET", path, nil)
			}
			if file == "" {
				return httpx.Errorf(httpx.CodeInvalidArgument, "--file is required")
			}
			b, e := os.ReadFile(file)
			if e != nil {
				return e
			}
			var values map[string]any
			if e = json.Unmarshal(b, &values); e != nil || values == nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "file must contain a JSON object")
			}
			return requestData(cmd, app, "POST", path, map[string]any{"values": values})
		}}
		c.Flags().StringVar(&device, "device", "", "Device ID")
		if op == "set" {
			c.Flags().StringVar(&file, "file", "", "JSON values file")
			c.Flags().BoolVar(&dry, "dry-run", false, "Validate without saving")
		}
		cfg.AddCommand(c)
	}
	root.AddCommand(cfg)
	deps := &cobra.Command{Use: "deps", Short: "Manage project dependencies", Example: "  smush deps install --project ."}
	var dir string
	var locked bool
	install := &cobra.Command{Use: "install", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		r, e := build.InstallDeps(cmd.Context(), dir, build.DepsOptions{Locked: locked})
		if e != nil {
			return e
		}
		printData(app, r)
		return nil
	}}
	install.Flags().StringVar(&dir, "project", ".", "Project directory")
	install.Flags().BoolVar(&locked, "locked", false, "Use frozen lockfile")
	deps.AddCommand(install)
	root.AddCommand(deps)
}
