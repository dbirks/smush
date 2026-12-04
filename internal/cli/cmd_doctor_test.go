package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/doctor"
	"github.com/dbirks/smush/internal/web"
)

// runDoctorCLI executes the real command tree the way main does and returns the process exit
// code together with stdout and stderr.
func runDoctorCLI(t *testing.T, app *App, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	app.Out = &out
	app.Err = &errOut
	if app.input == nil {
		app.input = strings.NewReader("")
	}
	root := newRoot(app)
	root.SetArgs(args)
	return app.run(root), out.String(), errOut.String()
}

// pinAssets replaces the embedded-console probe for one test.
func pinAssets(t *testing.T, present bool) {
	t.Helper()
	old := assetsProbe
	assetsProbe = func() bool { return present }
	t.Cleanup(func() { assetsProbe = old })
}

// healthz returns a server that answers the health probe the way `smush serve` does.
func healthz(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("doctor probed %s, not /healthz", r.URL.Path)
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// closedPort is a loopback origin nothing listens on: the health check fails without leaving the
// machine and without any real network.
func closedPort(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	return url
}

// TestDoctorWiresTheEmbeddedAssetsCheck pins M1-R-012's other half: the CLI must run the
// embedded-console check with internal/web's own probe, the predicate the server itself uses.
func TestDoctorWiresTheEmbeddedAssetsCheck(t *testing.T) {
	opts := doctorOptions(&App{Home: "/tmp/does-not-matter", Server: "http://127.0.0.1:1"}, false, false, false)
	if opts.Assets == nil {
		t.Fatal("the doctor command must pass an embedded-assets probe")
	}
	if got, want := opts.Assets(), web.HasDistAssets(); got != want {
		t.Fatalf("assets probe = %v, internal/web says %v", got, want)
	}
	// The check has to reach the report, not just the options.
	pinAssets(t, true)
	code, out, _ := runDoctorCLI(t, &App{}, "doctor", "--json", "--home", t.TempDir(), "--server", closedPort(t))
	checks := doctorChecksFromJSON(t, out)
	var assets *doctor.Check
	for i, c := range checks {
		if c.ID == "assets" {
			assets = &checks[i]
		}
	}
	if assets == nil {
		t.Fatalf("no assets check in %s", out)
	}
	if assets.Status != doctor.StatusOK {
		t.Fatalf("assets check = %+v", *assets)
	}
	if code != exitCode(doctorFailure(checks)) {
		t.Fatalf("exit code = %d, want the code of the failed checks", code)
	}
}

// TestDoctorFailingCheckExitsSeven is the M1-R-012 exit-code half: an unreachable server is a
// failed check, so the command must exit non-zero and keep the report.
func TestDoctorFailingCheckExitsSeven(t *testing.T) {
	pinAssets(t, true)
	code, out, errOut := runDoctorCLI(t, &App{}, "doctor", "--home", t.TempDir(), "--server", closedPort(t))
	if code != 7 {
		t.Fatalf("exit code = %d, want 7 (UNAVAILABLE); stdout %s stderr %s", code, out, errOut)
	}
	if !strings.Contains(out, "fail: Server health") {
		t.Fatalf("human report missing the failing check: %q", out)
	}
	if !strings.Contains(errOut, "doctor check(s) failed: health") {
		t.Fatalf("stderr = %q", errOut)
	}
	if usageError(doctorFailure([]doctor.Check{{ID: "health", Status: doctor.StatusFail}}), true) {
		t.Fatal("a failed health check is not a usage error")
	}
}

// TestDoctorFailingCheckJSONIsOneDocument asserts the JSON contract on a failing run: exactly one
// schema-versioned document that still carries every check (CLI-01).
func TestDoctorFailingCheckJSONIsOneDocument(t *testing.T) {
	pinAssets(t, true)
	code, out, _ := runDoctorCLI(t, &App{}, "doctor", "--json", "--home", t.TempDir(), "--server", closedPort(t))
	if code != 7 {
		t.Fatalf("exit code = %d, want 7; stdout %s", code, out)
	}
	var envelope struct {
		Schema string `json:"schema"`
		OK     bool   `json:"ok"`
		Error  *struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(out)))
	if err := dec.Decode(&envelope); err != nil {
		t.Fatalf("stdout is not one JSON document: %v (%q)", err, out)
	}
	if left := strings.TrimSpace(out[dec.InputOffset():]); left != "" {
		t.Fatalf("trailing output after the envelope: %q", left)
	}
	if envelope.Schema != "smush.cli/v1" || envelope.OK || envelope.Error == nil {
		t.Fatalf("envelope = %+v", envelope)
	}
	if envelope.Error.Code != "UNAVAILABLE" {
		t.Fatalf("code = %q", envelope.Error.Code)
	}
	checks := doctorChecksFromJSON(t, out)
	if len(checks) < 9 {
		t.Fatalf("only %d checks reported", len(checks))
	}
	if failed, _ := envelope.Error.Details["failed"].([]any); len(failed) != 1 || failed[0] != "health" {
		t.Fatalf("failed list = %v", envelope.Error.Details["failed"])
	}
}

// TestDoctorPassingChecksExitZero: warns and skips stay success.
func TestDoctorPassingChecksExitZero(t *testing.T) {
	pinAssets(t, true)
	code, out, errOut := runDoctorCLI(t, &App{}, "doctor", "--home", t.TempDir(), "--server", healthz(t).URL)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout %s stderr %s", code, out, errOut)
	}
	if !strings.Contains(out, "ok: Embedded console assets") {
		t.Fatalf("report = %q", out)
	}
}

// TestDoctorFailureClassification pins the status vocabulary that decides the exit code.
func TestDoctorFailureClassification(t *testing.T) {
	if p := doctorFailure([]doctor.Check{
		{ID: "version", Status: doctor.StatusWarn},
		{ID: "oci", Status: doctor.StatusSkip},
		{ID: "assets", Status: doctor.StatusOK},
	}); p != nil {
		t.Fatalf("warn and skip must not fail the run: %+v", *p)
	}
	p := doctorFailure([]doctor.Check{{ID: "db", Status: doctor.StatusFail}, {ID: "health", Status: doctor.StatusFail}})
	if p == nil || p.Code != "UNAVAILABLE" {
		t.Fatalf("problem = %+v", p)
	}
	if p.Message != "2 doctor check(s) failed: db, health" {
		t.Fatalf("message = %q", p.Message)
	}
	if got := exitCode(p); got != 7 {
		t.Fatalf("exit code = %d, want 7", got)
	}
}

// doctorChecksFromJSON pulls the reported checks back out of a --json document, whether the run
// succeeded (data) or failed (error.details.checks).
func doctorChecksFromJSON(t *testing.T, out string) []doctor.Check {
	t.Helper()
	var envelope struct {
		Data  []doctor.Check `json:"data"`
		Error struct {
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Data) > 0 {
		return envelope.Data
	}
	raw, err := json.Marshal(envelope.Error.Details["checks"])
	if err != nil {
		t.Fatal(err)
	}
	var checks []doctor.Check
	if err := json.Unmarshal(raw, &checks); err != nil {
		t.Fatalf("error.details.checks is not a check array: %v (%s)", err, raw)
	}
	return checks
}
