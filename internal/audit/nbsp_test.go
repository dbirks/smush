package audit

import (
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// Separators used by the cases below, written as escapes so the source stays plain ASCII.
const (
	nbsp        = "\u00A0" // no-break space
	ogham       = "\u1680" // ogham space mark
	enQuad      = "\u2000" // en quad, lowest of the U+2000-U+200A run
	ideographic = "\u3000" // ideographic space
	thin        = "\u2009" // thin space
	medMath     = "\u205F" // medium mathematical space
	zwsp        = "\u200B" // zero width space: not whitespace in any engine
	nl          = "\u0085" // next line: an ICU `\s` member the portable class drops
)

// TestCredentialShapeUnicodeSeparators is the audit half of F-1 in
// docs/research/sanitizer-regex-portability.md: Apple's ICU `\s` matches Unicode spaces while
// Go's RE2 `\s` is ASCII-only, so `Bearer`+U+00A0+`secret` was redacted on Apple and left
// readable in an audit row. credentialShapeRe now spells the separator class out exactly like
// internal/obs secretValue and clients/android HostBridge.kt SECRET_SCHEME: ASCII whitespace plus
// U+00A0, U+1680, U+2000-U+200A, U+202F, U+205F and U+3000, with that class negated for the value.
func TestCredentialShapeUnicodeSeparators(t *testing.T) {
	const material = "secretmaterial"
	for _, tc := range []struct{ name, input string }{
		{"ascii space", "Bearer " + material},
		{"nbsp after Bearer", "Bearer" + nbsp + material},
		{"nbsp after DPoP", "DPoP" + nbsp + material},
		{"ideographic space after DPoP", "DPoP" + ideographic + material},
		{"ideographic space after Bearer", "Bearer" + ideographic + material},
		{"ogham space", "Bearer" + ogham + material},
		{"en quad", "DPoP" + enQuad + material},
		{"thin space", "DPoP" + thin + material},
		{"medium mathematical space", "Bearer" + medMath + material},
		{"vertical tab", "Bearer\x0B" + material},
		{"tab", "Bearer\t" + material},
		{"mention inside prose", "rotated DPoP" + nbsp + material + " during enrolment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Redact(map[string]any{"details": tc.input})["details"]; got != RedactedValue {
				t.Errorf("Redact(%q)[details] = %q, want %q", tc.input, got, RedactedValue)
			}
		})
	}
	for _, tc := range []struct{ name, input string }{
		// The scheme word stays case-sensitive in this regex, mirroring redact_test.go's
		// "retry-after bearer …" pin: only the separator set widened.
		{"lowercase scheme in prose", "retry-after bearer " + material},
		{"lowercase scheme with nbsp", "bearer" + nbsp + material},
		// Separators deliberately outside the class: U+200B is not whitespace anywhere, and
		// U+0085 is given up to keep all three platforms answering the same way.
		{"zero width space", "Bearer" + zwsp + material},
		{"next line", "Bearer" + nl + material},
		// The value half is the negation of the class, so separators alone are not a credential.
		{"separators only after the scheme", "Bearer" + nbsp + ideographic},
		{"benign prose", "deployed to 3 devices"},
	} {
		t.Run("left visible: "+tc.name, func(t *testing.T) {
			if got := Redact(map[string]any{"details": tc.input})["details"]; got != tc.input {
				t.Errorf("Redact(%q)[details] = %q, want it left visible", tc.input, got)
			}
		})
	}
}

// TestUnicodeSeparatorCredentialRedactedThroughRecord drives the U+00A0 vector through the real
// write path, so the context JSON that lands in audit_events is already redacted.
func TestUnicodeSeparatorCredentialRedactedThroughRecord(t *testing.T) {
	db := testutil.DB(t)
	l := New(db, nil)
	ctx := actorCtx(httpx.ActorAdmin, "adm-nbsp", "req-nbsp-1")
	const secret = "Bearer" + nbsp + "secretmaterial"
	if err := l.Record(ctx, Event{
		ActorKind: string(httpx.ActorAdmin), ActorID: "adm-nbsp",
		Action: "vault.nbsp", Target: "app.example", Outcome: OK,
		Context: map[string]any{"note": "checked in", "auth": secret},
	}); err != nil {
		t.Fatal(err)
	}
	stored := rawContext(t, db)
	if strings.Contains(stored, "secretmaterial") {
		t.Fatalf("stored audit context leaks a Unicode-separated credential: %s", stored)
	}
	if !strings.Contains(stored, RedactedValue) {
		t.Fatalf("want the redaction marker in %s", stored)
	}
	if !strings.Contains(stored, "checked in") {
		t.Fatalf("stored audit context lost the benign value: %s", stored)
	}
}

// TestUnicodeSeparatorRunsStayBounded keeps the linearity promise for the widened classes: a
// 256K-separator run is scanned quickly and at most rewritten to the marker.
func TestUnicodeSeparatorRunsStayBounded(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		// Nothing but separators behind the scheme word, so nothing is a credential.
		{"Bearer" + strings.Repeat(nbsp, 256*1024), "Bearer" + strings.Repeat(nbsp, 256*1024)},
		{"DPoP" + strings.Repeat(ideographic, 256*1024) + "x", RedactedValue},
		{"DPoP" + strings.Repeat(thin, 256*1024) + "x", RedactedValue},
		{"Bearer" + strings.Repeat(nl, 256*1024) + "x", "Bearer" + strings.Repeat(nl, 256*1024) + "x"},
	} {
		s, ok := Redact(map[string]any{"details": tc.input})["details"].(string)
		if !ok || s != tc.want {
			// never print the value: the visible cases are 786 KB separator runs
			t.Fatalf("unexpected rewrite of a %d byte value (got %d bytes, string=%v)", len(tc.input), len(s), ok)
		}
	}
}
