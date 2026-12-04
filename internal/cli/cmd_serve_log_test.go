package cli

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"regexp"
	"strings"
	"testing"
)

// serveBootstrapToken is an obviously fake token of the real shape (auth.TokenPrefix + 32 random
// bytes base64url), used only to prove how the operator banner treats the value.
const serveBootstrapToken = "smush_adm_FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE"

// decodeServeLogLines parses the JSON records one serve log write produced, one object per line.
func decodeServeLogLines(t *testing.T, b []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("serve log line is not a JSON object (%v): %s", err, line)
		}
		out = append(out, rec)
	}
	return out
}

// TestServeLoggerRedactsCredentialAttrs covers docs/reviews/e2e-login-fix-review.md M-02: `smush
// serve` must log through the redacting obs handler, so a record carrying request credentials
// cannot leak them into the stderr log (which CI uploads on failure runs).
func TestServeLoggerRedactsCredentialAttrs(t *testing.T) {
	var b bytes.Buffer
	serveLogger(&b, slog.LevelInfo).Info("http request",
		"method", "POST",
		"cookie", "smush_session=deadbeefdeadbeef",
		"authorization", "Bearer fake.bearer.value",
		"csrfToken", "fake-csrf-token",
		"headers", map[string]string{"Cookie": "smush_session=deadbeefdeadbeef"},
	)

	got := b.String()
	for _, leak := range []string{"deadbeefdeadbeef", "fake.bearer.value", "fake-csrf-token"} {
		if strings.Contains(got, leak) {
			t.Errorf("serve log leaked %q: %s", leak, got)
		}
	}

	lines := decodeServeLogLines(t, b.Bytes())
	if len(lines) != 1 {
		t.Fatalf("want 1 log record, got %d in %s", len(lines), got)
	}
	rec := lines[0]
	if rec["level"] != "INFO" || rec["msg"] != "http request" {
		t.Errorf("serve log format changed: level=%v msg=%v in %s", rec["level"], rec["msg"], got)
	}
	if _, ok := rec["time"]; !ok {
		t.Errorf("serve log record has no time field: %s", got)
	}
	for _, key := range []string{"cookie", "authorization", "csrfToken"} {
		if rec[key] != "[redacted]" {
			t.Errorf("attr %s = %v, want [redacted] (%s)", key, rec[key], got)
		}
	}
	// Benign attrs must survive: scripts/e2e-preview.sh reads previewListen from the
	// "server listening" record and docs/AGENT-WORKFLOW.md documents the JSON shape.
	if rec["method"] != "POST" {
		t.Errorf("attr method = %v, want POST", rec["method"])
	}
	serveLogger(&b, slog.LevelInfo).Info("server listening",
		"listen", "127.0.0.1:9314", "previewListen", "127.0.0.1:9315", "tls", false, "serverId", "01a23c02")
	listening := decodeServeLogLines(t, b.Bytes())[1]
	for key, want := range map[string]any{
		"msg": "server listening", "listen": "127.0.0.1:9314", "previewListen": "127.0.0.1:9315",
		"tls": false, "serverId": "01a23c02",
	} {
		if listening[key] != want {
			t.Errorf("%s = %v, want %v (consumer scripts/e2e-preview.sh reads this record)", key, listening[key], want)
		}
	}
}

// TestServeBootstrapTokenIsNotLogged checks the operator banner still prints the real token. The
// obs redactor masks the auth.TokenPrefix value pattern, so the token must never travel through the
// logger; it is a plain stderr write that scripts/e2e-preview.sh and docs/AGENT-WORKFLOW.md parse
// with `sed -n 's/^Token: //p'`.
func TestServeBootstrapTokenIsNotLogged(t *testing.T) {
	var banner bytes.Buffer
	printBootstrapToken(&banner, serveBootstrapToken)
	got := banner.String()
	for _, want := range []string{
		"First run: redeem this one-time token within 15 minutes:\n",
		"  smush login --bootstrap   (paste token)\n",
		"Token: " + serveBootstrapToken + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("bootstrap banner missing %q, got %q", want, got)
		}
	}
	// Same extraction the e2e script and the workflow doc use.
	tokenLine := regexp.MustCompile(`(?m)^Token: (.*)$`).FindStringSubmatch(got)
	if len(tokenLine) != 2 || tokenLine[1] != serveBootstrapToken {
		t.Errorf("bootstrap token not recoverable from the banner: %q", got)
	}

	// Contrast: the same value through the serve logger is masked, which is why the banner is not a
	// log record and why a redactor on that path would break `smush login --bootstrap`.
	var logged bytes.Buffer
	serveLogger(&logged, slog.LevelInfo).Info("first run: token "+serveBootstrapToken,
		"token", serveBootstrapToken)
	if strings.Contains(logged.String(), serveBootstrapToken) {
		t.Errorf("serve logger leaked the bootstrap token: %s", logged.String())
	}
}
