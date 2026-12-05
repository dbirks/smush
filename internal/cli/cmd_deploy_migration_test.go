package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// G-02 on the CLI side: `smush deploy` can grant the migration approval the
// server asks for, and the refusal it gets back without that approval has to
// tell the operator which schema versions are at stake and which flag to re-run
// with — while the exit code (6, conflict) and the --json envelope stay put.

// migStub answers POST /apps/{id}/deployments (and the generation upload the
// release path does first), records every deployment body, and can be switched
// to the migration_approval_required conflict.
type migStub struct {
	mu       sync.Mutex
	bodies   []map[string]any
	conflict bool
	// conflictBody overrides the migration conflict the stub answers with.
	conflictBody string
	genBody      string
	// devicesBody answers GET /devices for the --all path; empty means the
	// single active device dev-9.
	devicesBody string
}

func (s *migStub) devices() string {
	if s.devicesBody != "" {
		return s.devicesBody
	}
	return `{"items":[{"id":"dev-9","status":"active"}]}`
}

// migrationConflictBody is the server's answer to an unapproved storage-schema
// downgrade (internal/releases/deploy.go): CONFLICT plus details.reason.
const migrationConflictBody = `{"error":{"code":"CONFLICT","message":"migration approval is required","retryable":false,` +
	`"details":{"reason":"migration_approval_required","from":3,"to":1,"migrations":{"fromSchemaVersion":5,"toSchemaVersion":3}}}}`

func (s *migStub) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/deployments"):
			data, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
			if err != nil {
				t.Errorf("read deployment body: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(data, &body); err != nil {
				t.Errorf("deployment body %s: %v", data, err)
			}
			s.mu.Lock()
			s.bodies = append(s.bodies, body)
			conflict := s.conflict
			s.mu.Unlock()
			if conflict {
				body := s.conflictBody
				if body == "" {
					body = migrationConflictBody
				}
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, body)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"dep-1","status":"queued"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/devices":
			_, _ = io.WriteString(w, s.devices())
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/generations"):
			_, _ = io.Copy(io.Discard, r.Body)
			gen := s.genBody
			if gen == "" {
				gen = `{"generation":7}`
			}
			_, _ = io.WriteString(w, gen)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func (s *migStub) last(t *testing.T) map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.bodies) == 0 {
		t.Fatal("no deployment request reached the stub")
	}
	return s.bodies[len(s.bodies)-1]
}

func (s *migStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

func (s *migStub) setConflict(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conflict = on
}

// setConflictBody installs the 409 body the stub answers with (and turns the
// conflict on).
func (s *migStub) setConflictBody(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conflict = true
	s.conflictBody = body
}

func migServer(t *testing.T, s *migStub) string {
	t.Helper()
	srv := httptest.NewServer(s.handler(t))
	t.Cleanup(srv.Close)
	return srv.URL
}

// runCLIExit runs the whole command path (App.run, not just Cobra's Execute), so
// the exit code and the --json error envelope are the ones the operator sees.
func runCLIExit(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	app := &App{Out: &out, Err: &errOut, input: strings.NewReader("")}
	root := newRoot(app)
	root.SetArgs(args)
	code := app.run(root)
	return out.String(), errOut.String(), code
}

// TestDeployApproveMigrationFlagSendsTheField covers both deploy shapes: the
// APP_ID form and the release form send approveMigration only when the operator
// passed --approve-migration.
func TestDeployApproveMigrationFlagSendsTheField(t *testing.T) {
	t.Run("APP_ID form with the flag", func(t *testing.T) {
		stub := &migStub{}
		home := t.TempDir()
		_, _ = mustRunCLI(t, "deploy", "com.example.app", "--generation", "3", "--device", "dev-1",
			"--approve-migration", "--server", migServer(t, stub), "--home", home)
		body := stub.last(t)
		if body["approveMigration"] != true {
			t.Errorf("body = %v, want approveMigration true", body)
		}
		if body["deviceId"] != "dev-1" || body["generation"] != float64(3) {
			t.Errorf("body lost the deployment target: %v", body)
		}
	})

	t.Run("APP_ID form without the flag", func(t *testing.T) {
		stub := &migStub{}
		_, _ = mustRunCLI(t, "deploy", "com.example.app", "--generation", "3", "--device", "dev-1",
			"--server", migServer(t, stub), "--home", t.TempDir())
		body := stub.last(t)
		if v, ok := body["approveMigration"]; ok && v != false {
			t.Errorf("body = %v, want approveMigration absent or false", body)
		}
	})

	t.Run("release path with the flag", func(t *testing.T) {
		dir := guestProject(t, fillerSource(2))
		stub := &migStub{}
		_, _ = mustRunCLI(t, "deploy", dir, "--device", "dev-1", "--approve-migration",
			"--server", migServer(t, stub), "--home", t.TempDir())
		body := stub.last(t)
		if body["approveMigration"] != true {
			t.Errorf("release path body = %v, want approveMigration true", body)
		}
	})

	t.Run("release path without the flag", func(t *testing.T) {
		dir := guestProject(t, fillerSource(2))
		stub := &migStub{}
		_, _ = mustRunCLI(t, "deploy", dir, "--device", "dev-1",
			"--server", migServer(t, stub), "--home", t.TempDir())
		if body := stub.last(t); body["approveMigration"] == true {
			t.Errorf("release path sent approval it never got: %v", body)
		}
	})
}

// TestDeployApproveMigrationWithoutTargetIsAUsageError: on a project dir with
// neither --device nor --all the release path posts no deployment, so the flag
// would be a silent no-op. It fails as a usage error (exit 2) instead, before
// anything is built or uploaded, and names the flags that do make it apply.
func TestDeployApproveMigrationWithoutTargetIsAUsageError(t *testing.T) {
	dir := guestProject(t, fillerSource(2))
	stub := &migStub{}
	srv := migServer(t, stub)

	_, errOut, code := runCLIExit(t, "deploy", dir, "--approve-migration",
		"--server", srv, "--home", t.TempDir())
	if code != 2 {
		t.Errorf("exit code = %d, want 2 (usage, CLI-01)", code)
	}
	if !strings.Contains(errOut, "--approve-migration") {
		t.Errorf("stderr must name the rejected flag:\n%s", errOut)
	}
	for _, want := range []string{"--device", "--all"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr must name the flag that makes it apply (%q):\n%s", want, errOut)
		}
	}
	if n := stub.count(); n != 0 {
		t.Errorf("deployment requests = %d, want 0", n)
	}

	// --json gets the same usage failure as an ordinary INVALID_ARGUMENT
	// envelope, with no partial work done.
	out, _, code := runCLIExit(t, "deploy", dir, "--approve-migration", "--json",
		"--server", srv, "--home", t.TempDir())
	if code != 2 {
		t.Errorf("--json exit code = %d, want 2", code)
	}
	var envelope struct {
		OK    bool           `json:"ok"`
		Error *httpx.Problem `json:"error"`
	}
	if jsonErr := json.Unmarshal([]byte(out), &envelope); jsonErr != nil {
		t.Fatalf("--json stdout is not the envelope: %v\n%s", jsonErr, out)
	}
	if envelope.OK || envelope.Error == nil || envelope.Error.Code != httpx.CodeInvalidArgument {
		t.Fatalf("--json envelope = %s", out)
	}
	if n := stub.count(); n != 0 {
		t.Errorf("requests after the usage failure = %d, want 0", n)
	}
}

// TestDeployApproveMigrationAcceptsEitherTarget: --all is a target too, so the
// usage check must not reject it, and the approval still reaches the server.
func TestDeployApproveMigrationAcceptsEitherTarget(t *testing.T) {
	dir := guestProject(t, fillerSource(2))
	stub := &migStub{}
	_, _ = mustRunCLI(t, "deploy", dir, "--all", "--approve-migration",
		"--server", migServer(t, stub), "--home", t.TempDir())
	if stub.count() != 1 {
		t.Fatalf("deployment requests = %d, want 1", stub.count())
	}
	if body := stub.last(t); body["approveMigration"] != true || body["deviceId"] != "dev-9" {
		t.Errorf("--all body = %v, want approveMigration true on dev-9", body)
	}
}

// TestDeployApproveMigrationAppIDFormStillRequiresDevice: the APP_ID form
// cannot post a deployment without --device either; its pre-existing usage
// message is unchanged and still exits 2.
func TestDeployApproveMigrationAppIDFormStillRequiresDevice(t *testing.T) {
	stub := &migStub{}
	_, errOut, code := runCLIExit(t, "deploy", "com.example.app", "--approve-migration",
		"--server", migServer(t, stub), "--home", t.TempDir())
	if code != 2 {
		t.Errorf("exit code = %d, want 2 (usage, CLI-01)", code)
	}
	if !strings.Contains(errOut, "app deployment requires APP_ID --generation N --device ID") {
		t.Errorf("APP_ID form changed its usage message:\n%s", errOut)
	}
	if n := stub.count(); n != 0 {
		t.Errorf("deployment requests = %d, want 0", n)
	}
}

// TestDeployMigrationConflictNamesTheRemedy: the human path explains the schema
// downgrade and the flag to re-run with, and the failure keeps exit code 6.
func TestDeployMigrationConflictNamesTheRemedy(t *testing.T) {
	stub := &migStub{}
	stub.setConflict(true)
	srv := migServer(t, stub)
	home := t.TempDir()

	_, errOut, code := runCLIExit(t, "deploy", "com.example.app", "--generation", "1", "--device", "dev-1",
		"--server", srv, "--home", home)
	if code != 6 {
		t.Errorf("exit code = %d, want 6 (conflict, CLI-01)", code)
	}
	if !strings.Contains(errOut, "migration approval is required") {
		t.Errorf("stderr lost the server's own message:\n%s", errOut)
	}
	for _, want := range []string{"schema version 5", "3", "backup", "--approve-migration"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if !strings.Contains(errOut, "approval") {
		t.Errorf("stderr must name the approval requirement:\n%s", errOut)
	}
}

// TestDeployMigrationConflictUnderJSONKeepsTheEnvelope: --json output is the
// untouched error envelope and the human hint is not printed anywhere.
func TestDeployMigrationConflictUnderJSONKeepsTheEnvelope(t *testing.T) {
	stub := &migStub{}
	stub.setConflict(true)
	srv := migServer(t, stub)

	out, errOut, code := runCLIExit(t, "deploy", "com.example.app", "--generation", "1", "--device", "dev-1",
		"--json", "--server", srv, "--home", t.TempDir())
	if code != 6 {
		t.Errorf("exit code = %d, want 6 (conflict, CLI-01)", code)
	}
	if strings.Contains(errOut, "--approve-migration") {
		t.Errorf("--json must not print the human remedy:\n%s", errOut)
	}
	var envelope struct {
		OK    bool           `json:"ok"`
		Error *httpx.Problem `json:"error"`
	}
	if jsonErr := json.Unmarshal([]byte(out), &envelope); jsonErr != nil {
		t.Fatalf("--json stdout is not the envelope: %v\n%s", jsonErr, out)
	}
	if envelope.OK || envelope.Error == nil || envelope.Error.Code != httpx.CodeConflict {
		t.Fatalf("envelope = %s", out)
	}
	if envelope.Error.Details["reason"] != "migration_approval_required" {
		t.Errorf("details lost the reason: %v", envelope.Error.Details)
	}
}

// TestDeployMigrationConflictWithFlagGivenStaysQuiet: when the operator already
// approved, the hint would be noise — the server's own message is what remains.
func TestDeployMigrationConflictWithFlagGivenStaysQuiet(t *testing.T) {
	stub := &migStub{}
	stub.setConflict(true)
	srv := migServer(t, stub)

	_, errOut, err := runCLI(t, "deploy", "com.example.app", "--generation", "1", "--device", "dev-1",
		"--approve-migration", "--server", srv, "--home", t.TempDir())
	wantProblemCode(t, err, httpx.CodeConflict)
	if body := stub.last(t); body["approveMigration"] != true {
		t.Errorf("flag given but body = %v", body)
	}
	if strings.Contains(errOut, "--approve-migration") {
		t.Errorf("hint printed although the flag was given:\n%s", errOut)
	}
}

// TestDeployMigrationConflictAfterUploadStillReports: on the release path the
// generation is uploaded before the deployment is refused, so the error must
// keep saying so and the hint must still reach the operator.
func TestDeployMigrationConflictAfterUploadStillReports(t *testing.T) {
	dir := guestProject(t, fillerSource(2))
	stub := &migStub{}
	stub.setConflict(true)
	srv := migServer(t, stub)

	_, _, err := runCLI(t, "deploy", dir, "--device", "dev-1", "--server", srv, "--home", t.TempDir())
	wantProblemCode(t, err, httpx.CodeConflict)
	if !strings.Contains(err.Error(), "generation 7 created") {
		t.Errorf("error must name the uploaded generation: %v", err)
	}
	if stub.count() != 1 {
		t.Errorf("deployment attempts = %d, want 1", stub.count())
	}
}

// TestSchemaVersionTextIsNumericOnly (RR37-003): the two schema versions the CLI
// prints into the operator's stderr come from server JSON whose fields nominally
// hold integers. Only decimal strings and numbers are rendered; anything else —
// including an ANSI-escape string a lying server could use to steer the terminal —
// renders "?", mirroring the web panel's versionText.
func TestSchemaVersionTextIsNumericOnly(t *testing.T) {
	const esc = "\x1b[2J\x1b[H\x1b[31m5\x1b[0m"

	from, to := migrationSchemaVersions(map[string]any{"migrations": map[string]any{
		"fromSchemaVersion": json.Number("5"), "toSchemaVersion": json.Number("3"),
	}})
	if from != "5" || to != "3" {
		t.Errorf("json.Number versions = %q/%q, want 5/3", from, to)
	}
	from, to = migrationSchemaVersions(map[string]any{"migrations": map[string]any{
		"fromSchemaVersion": float64(5), "toSchemaVersion": float64(3),
	}})
	if from != "5" || to != "3" {
		t.Errorf("float64 versions = %q/%q, want 5/3", from, to)
	}
	from, to = migrationSchemaVersions(map[string]any{"migrations": map[string]any{
		"fromSchemaVersion": "5", "toSchemaVersion": "3",
	}})
	if from != "5" || to != "3" {
		t.Errorf("decimal string versions = %q/%q, want 5/3", from, to)
	}
	from, to = migrationSchemaVersions(map[string]any{"migrations": map[string]any{
		"fromSchemaVersion": esc, "toSchemaVersion": "not-a-number",
	}})
	if from != "?" || to != "?" {
		t.Errorf("non-decimal strings = %q/%q, want ?/?", from, to)
	}
	for _, v := range []any{nil, true, []any{5}, map[string]any{"v": 5}, "", "3\n"} {
		if got := schemaVersionText(v); got != "?" {
			t.Errorf("schemaVersionText(%#v) = %q, want ?", v, got)
		}
	}
	if got := schemaVersionText(esc); got != "?" {
		t.Errorf("schemaVersionText(ANSI payload) = %q, want ?", got)
	}
}

// TestDeployMigrationConflictRendersQuestionMarkForForeignVersions: the hint the
// CLI prints for a hostile conflict body contains no server-supplied text at all —
// the versions are "?" and the escape bytes never reach the terminal.
func TestDeployMigrationConflictRendersQuestionMarkForForeignVersions(t *testing.T) {
	const esc = "\\u001b[2J\\u001b[31mOWNED"
	stub := &migStub{}
	stub.setConflictBody(`{"error":{"code":"CONFLICT","message":"migration approval is required","retryable":false,` +
		`"details":{"reason":"migration_approval_required","from":3,"to":1,` +
		`"migrations":{"fromSchemaVersion":"` + esc + `","toSchemaVersion":"see https://evil.example"}}}}`)
	srv := migServer(t, stub)

	_, errOut, code := runCLIExit(t, "deploy", "com.example.app", "--generation", "1", "--device", "dev-1",
		"--server", srv, "--home", t.TempDir())
	if code != 6 {
		t.Errorf("exit code = %d, want 6 (conflict, CLI-01)", code)
	}
	if strings.ContainsRune(errOut, 0x1b) {
		t.Errorf("stderr carries an escape byte:\n%q", errOut)
	}
	for _, unwanted := range []string{"OWNED", "evil.example"} {
		if strings.Contains(errOut, unwanted) {
			t.Errorf("stderr echoed server text %q:\n%q", unwanted, errOut)
		}
	}
	if !strings.Contains(errOut, "schema version ? down to ?") {
		t.Errorf("stderr must render both versions as ?:\n%s", errOut)
	}
	if !strings.Contains(errOut, "--approve-migration") {
		t.Errorf("stderr must still name the remedy:\n%s", errOut)
	}
}

// TestDeployMigrationConflictWithoutReasonIsUnchanged: an ordinary conflict gets
// no migration advice, only the server's own message.
func TestDeployMigrationConflictWithoutReasonIsUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"CONFLICT","message":"device is paired elsewhere","retryable":false}}`)
	}))
	defer srv.Close()

	_, errOut, err := runCLI(t, "deploy", "com.example.app", "--generation", "1", "--device", "dev-1",
		"--server", srv.URL, "--home", t.TempDir())
	wantProblemCode(t, err, httpx.CodeConflict)
	if strings.Contains(errOut, "--approve-migration") || strings.Contains(errOut, "schema") {
		t.Errorf("a plain conflict must not get migration advice:\n%s", errOut)
	}
}
