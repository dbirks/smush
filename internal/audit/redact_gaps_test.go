package audit

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// Regression tests for the three redaction gaps found by tests-audit-redact:
//  1. a bare JWT (eyJ….….…) stored under a non-secret key — blobRe rejected the dots;
//  2. smush_dat_ / smush_drt_ (any smush_<word>_) token mentioned inside prose —
//     only the literal "smush_adm_" was substring-matched;
//  3. a standard-base64 blob whose '+' or '/' characters fell outside blobRe's class.
//
// Everything here is synthetic: the prefixes are assembled at runtime so the repository
// secret scanner never sees a literal-looking credential in source, and the bodies are
// repeats of obvious fake material at production length (43 base64url chars).

var (
	gapAccessPrefix  = "smush_" + "dat" + "_" // devices.AccessPrefix
	gapRefreshPrefix = "smush_" + "drt" + "_" // devices.RefreshPrefix
	gapAnyWordBody   = "smush_" + "tok" + "_" // an arbitrary platform prefix
)

// gapToken returns prefix + a 43-char fake base64url body.
func gapToken(prefix, seed string) string {
	return prefix + strings.Repeat(seed, 10) + "Q"
}

// gapJWT returns a plausible three-segment JWT built from parts so no scanner trips on it.
func gapJWT() string {
	header := "eyJhbGciOi" + strings.Repeat("A", 24)
	payload := "eyJzdWIiOi" + strings.Repeat("B", 28)
	signature := strings.Repeat("c", 20) + "9" + strings.Repeat("D", 22)
	return strings.Join([]string{header, payload, signature}, ".")
}

// gapStdB64 builds a standard (padded) base64 blob that necessarily contains '+' and '/'.
func gapStdB64(t *testing.T, n int) string {
	t.Helper()
	s := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xFB, 0xFF}, n))
	if !strings.ContainsAny(s, "+/") {
		t.Fatalf("fixture %q has no standard-base64 punctuation", s)
	}
	if len(s) < 32 {
		t.Fatalf("fixture %q is shorter than the blob rule threshold", s)
	}
	return s
}

// TestGapBareJWTUnderInnocentKey closes gap 1: a JWT is a credential whatever the key
// around it is called, and the dots must not save it from the blob rule.
func TestGapBareJWTUnderInnocentKey(t *testing.T) {
	jwt := gapJWT()
	for _, key := range []string{"details", "value", "note", "hint"} {
		if got := Redact(map[string]any{key: jwt})[key]; got != RedactedValue {
			t.Fatalf("Redact(%s = <jwt>) = %#v, want %q", key, got, RedactedValue)
		}
	}
	// A JWT pasted into a sentence is just as leaked as a bare one.
	for _, prose := range []string{
		"refresh rejected: " + jwt,
		"id_token=" + jwt + " sent to upstream",
	} {
		if got := Redact(map[string]any{"details": prose})["details"]; got != RedactedValue {
			t.Fatalf("Redact(<prose containing jwt>) = %#v, want %q", got, RedactedValue)
		}
	}
	// The stored row must not contain any segment of it.
	ctx := actorCtx(httpx.ActorAdmin, "adm-gap", "req-gap-jwt")
	l, db, _ := newLog(t)
	if err := l.Record(ctx, Event{ActorKind: string(httpx.ActorAdmin), Action: "vault.gap",
		Target: "app.example", Outcome: OK, Context: map[string]any{"hint": jwt}}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	raw := rawContext(t, db)
	for _, frag := range []string{"eyJhbGciOi", strings.Repeat("B", 28), strings.Repeat("D", 22)} {
		if strings.Contains(raw, frag) {
			t.Fatalf("stored context leaks JWT fragment %q: %s", frag, raw)
		}
	}
	if !strings.Contains(raw, RedactedValue) {
		t.Fatalf("stored context not redacted: %s", raw)
	}
}

// TestGapPlatformTokenInProse closes gap 2: every smush_<word>_ token shape is a
// credential, not only the admin prefix, and a substring match inside free text counts.
func TestGapPlatformTokenInProse(t *testing.T) {
	tokens := map[string]string{
		"device access":  gapToken(gapAccessPrefix, "Kf39"),
		"device refresh": gapToken(gapRefreshPrefix, "7zQm"),
		"other prefix":   gapToken(gapAnyWordBody, "a1B2"),
	}
	for name, tok := range tokens {
		if got := redactString(tok); got != RedactedValue {
			t.Fatalf("redactString(bare %s token) = %q, want %q", name, got, RedactedValue)
		}
		for _, prose := range []string{
			"rotated " + tok + " during enrolment",
			"upstream echoed Authorization: Bearer " + tok,
			"ledger says " + tok + ", please discard",
		} {
			if got := redactString(prose); got != RedactedValue {
				t.Fatalf("redactString(prose with %s token) = %q, want %q", name, got, RedactedValue)
			}
			if got := Redact(map[string]any{"details": prose})["details"]; got != RedactedValue {
				t.Fatalf("Redact(prose with %s token) = %#v, want %q", name, got, RedactedValue)
			}
		}
	}
}

// TestGapStandardBase64Blob closes gap 3: standard base64 (with '+' and '/') is as much
// an opaque blob as base64url, padded or not.
func TestGapStandardBase64Blob(t *testing.T) {
	for _, s := range []string{
		gapStdB64(t, 12),              // 32 chars, unpadded
		gapStdB64(t, 13),              // 36 chars, "==" padded
		strings.Repeat("A", 31) + "+", // 32 chars, trailing '+'
		strings.Repeat("Q", 33) + "/", // 34 chars, trailing '/'
	} {
		if got := redactString(s); got != RedactedValue {
			t.Fatalf("redactString(standard base64 %q…) = %q, want %q", s[:16], got, RedactedValue)
		}
		if got := Redact(map[string]any{"details": s})["details"]; got != RedactedValue {
			t.Fatalf("Redact(standard base64) = %#v, want %q", got, RedactedValue)
		}
	}
}

// TestGapSchemeWordInProseIsRedactedInAnyCase pins the RR31-002 side of the trade-off: an
// audit context value that mentions a scheme word, in any case, is credential-shaped, so prose
// like a lowercase "bearer" mid-value is blanked rather than stored verbatim as it was while
// credentialShapeRe insisted on the exact `Bearer`/`DPoP` spelling. internal/obs, the Android host
// and the Apple hosts all redacted this already; audit was the outlier.
func TestGapSchemeWordInProseIsRedactedInAnyCase(t *testing.T) {
	for _, s := range []string{
		"retry-after bearer 20, queued for the next window", // the scheme word in prose
		"Retry-After: 20; bearer 20 queued again",
		"rotated dpop for app.example",
	} {
		if got := redactString(s); got != RedactedValue {
			t.Fatalf("redactString(%q) = %q, want %q", s, got, RedactedValue)
		}
		if got := Redact(map[string]any{"details": s})["details"]; got != RedactedValue {
			t.Fatalf("Redact(details=%q) = %#v, want %q", s, got, RedactedValue)
		}
	}
}

// TestGapNegativeBenignTextUntouched pins the other side of the widened rules: ordinary
// sentences and object digests stay readable, so the audit log remains usable.
func TestGapNegativeBenignTextUntouched(t *testing.T) {
	for _, s := range []string{
		"deployed to 3 devices",
		"sha256:" + strings.Repeat("ab", 32),
		"sha256:" + strings.Repeat("0", 64),
		"app.example/deployments/12",
		"203.0.113.9",
		"rotation scheduled, nothing to report",
		strings.Repeat("Q", 32), // long run of letters only: plausible prose
	} {
		if got := redactString(s); got != s {
			t.Fatalf("redactString(%q) = %q, want it untouched", s, got)
		}
		m := Redact(map[string]any{"details": s})
		if m["details"] != s {
			t.Fatalf("Redact(details=%q) = %#v, want it untouched", s, m["details"])
		}
	}
	// A whole context of benign values survives the round trip.
	ctx := context.Background()
	l, db, _ := newLog(t)
	benign := map[string]any{
		"appId":        "app.example",
		"manifestHash": "sha256:" + strings.Repeat("0", 64),
		"note":         "deployed to 3 devices",
		"clientIp":     "203.0.113.9",
	}
	if err := l.Record(ctx, Event{ActorKind: "admin", ActorID: "adm-gap", Action: "app.deploy",
		Target: "app.example", Outcome: OK, Context: benign}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	raw := rawContext(t, db)
	for _, want := range []string{"app.example", "sha256:" + strings.Repeat("0", 64), "deployed to 3 devices", "203.0.113.9"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("benign value %q missing from stored context: %s", want, raw)
		}
	}
}
