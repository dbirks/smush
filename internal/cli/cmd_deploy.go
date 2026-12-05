package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/spf13/cobra"
)

func init() { Register(addDeploy) }

func addDeploy(root *cobra.Command, app *App) {
	var device string
	var all bool
	var generation int64
	var approveMigration bool
	cmd := &cobra.Command{Use: "deploy [path]", Short: "Build and deploy an app", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if device != "" && all {
			return httpx.Errorf(httpx.CodeInvalidArgument, "specify at most one of --device or --all")
		}
		path := "."
		if len(args) != 0 {
			path = args[0]
		}
		info, statErr := os.Stat(path)
		if statErr != nil || !info.IsDir() {
			if len(args) == 0 || generation <= 0 || device == "" || all {
				return httpx.Errorf(httpx.CodeInvalidArgument, "app deployment requires APP_ID --generation N --device ID")
			}
			err := requestData(cmd, app, "POST", "/apps/"+url.PathEscape(path)+"/deployments",
				deploymentBody(device, generation, approveMigration))
			if err != nil {
				migrationApprovalHelp(app, approveMigration, err)
			}
			return err
		}
		if cmd.Flags().Changed("generation") {
			return httpx.Errorf(httpx.CodeInvalidArgument, "--generation requires an app ID")
		}
		// --approve-migration approves the migration of a specific deployment.
		// A project dir with neither --device nor --all uploads a generation and
		// POSTs no deployment at all, so the flag would be a silent no-op and the
		// operator would believe an approval had been granted. Fail as a usage
		// error (exit 2) before building or uploading anything. The APP_ID form
		// already requires --device above, so it cannot reach this state.
		if approveMigration && device == "" && !all {
			return httpx.Errorf(httpx.CodeInvalidArgument,
				"--approve-migration approves a deployment, so it needs a target: add --device ID or --all")
		}
		p, err := build.LoadProject(path)
		if err != nil {
			return err
		}
		target := "preview"
		for _, t := range p.Manifest.Targets {
			if t == "watchos" {
				target = t
				break
			}
		}
		// Release path: minify by default for every target
		// (docs/research/bundle-size.md §5.1). Property mangling stays off.
		b, err := build.Bundle(cmd.Context(), p, build.Options{Target: target, Minify: true})
		if err != nil {
			return err
		}
		reportBuild(app, b)
		c, err := app.Client()
		if err != nil {
			return err
		}
		// With neither --device nor --all, deploy uploads a generation only
		// (enough for `smush preview start`) and targets no device.
		var ids []string
		if device != "" {
			ids = []string{device}
		}
		if all {
			var devices struct {
				Items []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				} `json:"items"`
			}
			if err = c.Do(cmd.Context(), "GET", "/devices", nil, &devices); err != nil {
				return err
			}
			ids = nil
			for _, d := range devices.Items {
				if d.Status == "active" {
					ids = append(ids, d.ID)
				}
			}
			if len(ids) == 0 {
				return httpx.Errorf(httpx.CodeNotFound, "no active devices")
			}
		}
		var gen struct {
			Generation int64 `json:"generation"`
		}
		if err = uploadGeneration(cmd.Context(), c, p, b.Bundle, &gen); err != nil {
			var problem *httpx.Problem
			if !errors.As(err, &problem) || problem.Code != httpx.CodeNotFound {
				return err
			}
			var registered any
			if err = c.Do(cmd.Context(), "POST", "/apps", map[string]any{"appId": p.Manifest.ID, "name": p.Manifest.Name}, &registered); err != nil {
				return err
			}
			if err = uploadGeneration(cmd.Context(), c, p, b.Bundle, &gen); err != nil {
				return err
			}
		}
		deployments := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			var dep map[string]any
			err = c.Do(cmd.Context(), "POST", "/apps/"+url.PathEscape(p.Manifest.ID)+"/deployments", deploymentBody(id, gen.Generation, approveMigration), &dep)
			if err != nil {
				migrationApprovalHelp(app, approveMigration, err)
				return fmt.Errorf("generation %d created; deployment to %s failed: %w", gen.Generation, id, err)
			}
			deployments = append(deployments, dep)
		}
		result := map[string]any{"generation": gen.Generation, "deployments": deployments, "size": b.Size}
		app.Print(result, func(w io.Writer) {
			size := fmt.Sprintf("bundle %d bytes, %d%% of the %s limit", b.Size.Bytes, b.Size.Percent, b.Size.Target)
			if len(ids) == 0 {
				fmt.Fprintf(w, "uploaded generation %d (%s; no device targeted; use --device or --all)\n", gen.Generation, size)
				return
			}
			fmt.Fprintf(w, "deployed generation %d to %d device(s) (%s)\n", gen.Generation, len(ids), size)
		})
		return nil
	}}
	cmd.Flags().Int64Var(&generation, "generation", 0, "Existing generation number")
	var statusDevice string
	status := &cobra.Command{Use: "status APP_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		path := "/apps/" + url.PathEscape(args[0]) + "/deployments"
		if statusDevice != "" {
			path += "?" + url.Values{"deviceId": []string{statusDevice}}.Encode()
		}
		return requestData(cmd, app, "GET", path, nil)
	}}
	status.Flags().StringVar(&statusDevice, "device", "", "Device ID")
	cmd.AddCommand(status)
	cmd.Flags().StringVar(&device, "device", "", "Device ID")
	cmd.Flags().BoolVar(&all, "all", false, "Deploy to all active devices")
	cmd.Flags().BoolVar(&approveMigration, "approve-migration", false,
		"Approve the storage-schema migration a deployment needs (G-02): back up the server data first; requires --device or --all")
	root.AddCommand(cmd)
}

// migrationApprovalReason is the details.reason the server attaches to the
// CONFLICT that stops a deployment lowering an app's storage schema version
// (G-02). It is a details value, not a problem code: the refusal itself is an
// ordinary conflict, which the CLI maps to exit code 6.
const migrationApprovalReason = "migration_approval_required"

// deploymentBody builds the POST /apps/{id}/deployments body. approveMigration
// is sent only when the operator gave --approve-migration, so a plain deploy
// keeps the exact request shape it always had and the server still answers the
// approval conflict.
func deploymentBody(deviceID string, generation int64, approveMigration bool) map[string]any {
	body := map[string]any{"deviceId": deviceID, "generation": generation}
	if approveMigration {
		body["approveMigration"] = true
	}
	return body
}

// migrationApprovalHelp turns the approval conflict into the operator's next
// step: the versions at stake plus the flag that grants the approval. It prints
// on stderr (so --json stdout stays the untouched error envelope), stays quiet
// when the flag was already given or the conflict is unrelated, and never
// changes the exit code — the original CONFLICT is what the caller returns.
func migrationApprovalHelp(app *App, approved bool, err error) {
	if app.JSON || approved {
		return
	}
	p := problemFrom(err)
	if p == nil || p.Code != httpx.CodeConflict || p.Details["reason"] != migrationApprovalReason {
		return
	}
	from, to := migrationSchemaVersions(p.Details)
	fmt.Fprintf(app.Err, "deployment needs your approval: it migrates app storage from schema version %s down to %s, which can lose data.\n", from, to)
	fmt.Fprintln(app.Err, "Take a backup of the server data first, then re-run the same command with --approve-migration.")
}

// migrationSchemaVersions reads details.migrations.{from,to}SchemaVersion out of
// a decoded problem; a server that omits them yields "?" rather than a blank.
func migrationSchemaVersions(details map[string]any) (string, string) {
	m, _ := details["migrations"].(map[string]any)
	return schemaVersionText(m["fromSchemaVersion"]), schemaVersionText(m["toSchemaVersion"])
}

// decimalOnly matches a JSON string that is in fact a plain decimal number, which
// is the only string form schemaVersionText will echo (RR37-003). It mirrors the web
// side's versionText in web/src/components/MigrationApproval.tsx.
var decimalOnly = regexp.MustCompile(`^\d+$`)

// schemaVersionText renders a JSON-decoded schema version without inventing one.
// Numbers are the shape the server sends; a string is accepted only when it is all
// digits, so a lying server cannot steer operator-visible text (including ANSI
// escapes) through a field that nominally holds an integer. Anything else is "?".
func schemaVersionText(v any) string {
	switch n := v.(type) {
	case float64:
		return strconv.Itoa(int(n))
	case int, int64:
		return fmt.Sprintf("%d", n)
	case json.Number:
		return n.String() // a decoded JSON number, so already numeric
	case string:
		if decimalOnly.MatchString(n) {
			return n
		}
	}
	return "?"
}

// reportBuild echoes the build warnings on stderr (so --json stdout stays
// parseable) — the size report itself is part of the command result.
func reportBuild(app *App, b *build.Result) {
	for _, w := range b.Warnings {
		loc := ""
		if w.File != "" {
			loc = w.File
			if w.Line > 0 {
				loc = fmt.Sprintf("%s:%d:%d", w.File, w.Line, w.Column)
			}
			loc += ": "
		}
		fmt.Fprintf(app.Err, "warning: %s%s\n", loc, w.Text)
	}
}

// draftBackend is the deploy draft's backend object. The job kinds declared in
// smush.toml [[backend.jobs]] are carried into the signed manifest as
// jobs: [{type, safeToRetry}] (J-01, ARCHITECTURE §12), so the server copies
// them verbatim without re-reading the project.
func draftBackend(b *build.TomlBackend) map[string]any {
	obj := map[string]any{"kind": b.Kind, "image": b.Image}
	if len(b.Jobs) > 0 {
		jobs := make([]map[string]any, 0, len(b.Jobs))
		for _, j := range b.Jobs {
			jobs = append(jobs, map[string]any{"type": j.Type, "safeToRetry": j.SafeToRetry})
		}
		obj["jobs"] = jobs
	}
	return obj
}

func uploadGeneration(ctx context.Context, c *Client, p *build.Project, bundle []byte, out any) error {
	// M8-001: apply the credential URL policy before the multipart body is built or
	// any file is read, so a cleartext remote never receives the bundle or the token.
	uploadURL := strings.TrimRight(c.BaseURL, "/") + "/api/v1/apps/" + url.PathEscape(p.Manifest.ID) + "/generations"
	if u, err := url.Parse(uploadURL); err != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid server URL: %v", err)
	} else if err := checkServerURL(u); err != nil {
		return err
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
	var backend []byte
	if p.Manifest.Backend != nil {
		draft["backend"] = draftBackend(p.Manifest.Backend)
		if p.Manifest.Backend.Entry != "" {
			// Release path too: the backend bundle is minified as well (§5.1).
			result, err := build.BundleBackend(ctx, p, build.Options{Target: "preview", Minify: true})
			if err != nil {
				return err
			}
			backend = result.Bundle
		}
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	raw, err := json.Marshal(draft)
	if err != nil {
		return err
	}
	if err = mw.WriteField("manifestDraft", string(raw)); err != nil {
		return err
	}
	part, err := mw.CreateFormFile("bundle", "entry.js")
	if err != nil {
		return err
	}
	if _, err = part.Write(bundle); err != nil {
		return err
	}
	if len(backend) > 0 {
		part, err = mw.CreateFormFile("backend", "backend.js")
		if err != nil {
			return err
		}
		if _, err = part.Write(backend); err != nil {
			return err
		}
	}
	assetsDir := p.Manifest.Assets
	if assetsDir == "" {
		assetsDir = "assets"
	}
	root := filepath.Join(p.Dir, assetsDir)
	relRoot, err := filepath.Rel(p.Dir, root)
	if err != nil || relRoot == ".." || strings.HasPrefix(relRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(assetsDir) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "assets directory must be inside the project")
	}
	if _, err = os.Lstat(root); err == nil {
		realRoot, resolveErr := filepath.EvalSymlinks(root)
		if resolveErr != nil {
			return resolveErr
		}
		if realRoot != root {
			return httpx.Errorf(httpx.CodeInvalidArgument, "asset directory symlinks are not supported")
		}
		err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return httpx.Errorf(httpx.CodeInvalidArgument, "asset symlinks are not supported")
			}
			if entry.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if filepath.Base(rel) != rel {
				return httpx.Errorf(httpx.CodeInvalidArgument, "nested asset paths are not supported by the server")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			part, err := mw.CreateFormFile("asset", rel)
			if err != nil {
				return err
			}
			_, err = part.Write(data)
			return err
		})
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	} else if p.Manifest.Assets != "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "assets directory does not exist")
	}
	if err = mw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := credentialSafeClient(c.HTTP).Do(req)
	if err != nil {
		var p *httpx.Problem
		if errors.As(err, &p) {
			return p
		}
		return httpx.Errorf(httpx.CodeUnavailable, "generation upload failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct {
			Error *httpx.Problem `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope) == nil && envelope.Error != nil {
			return envelope.Error
		}
		return httpx.Errorf(httpx.CodeInternal, "server returned HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
