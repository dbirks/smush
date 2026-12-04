package obs

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// Separators used by the F-1 cases below, written as escapes so the source stays plain ASCII.
const (
	nbsp        = "\u00A0" // no-break space
	ogham       = "\u1680" // ogham space mark
	enQuad      = "\u2000" // en quad, lowest of the U+2000-U+200A run
	ideographic = "\u3000" // ideographic space
	thin        = "\u2009" // thin space
	medMath     = "\u205F" // medium mathematical space
	zwsp        = "\u200B" // zero width space: not whitespace in any engine
	nl          = "\u0085" // next line: an ICU `\s` member
	lineSep     = "\u2028" // line separator: another
	paraSep     = "\u2029" // paragraph separator: the third one
)

// TestSecretValueUnicodeSeparators is the server half of F-1 in
// docs/research/sanitizer-regex-portability.md: Apple's ICU `\s` matches Unicode spaces while Go's RE2
// `\s` and `java.util.regex` `\s` are ASCII-only, so `Bearer`+U+00A0+`secret` was redacted on Apple and
// left visible here and on Android. secretValue and HostBridge.kt SECRET_SCHEME now spell the
// separator class out the same way: the scalars ICU counts as `\s`, i.e. ASCII whitespace plus U+0085,
// U+00A0, U+1680, U+2000-U+200A, U+2028, U+2029, U+202F, U+205F and U+3000. U+0085, U+2028 and
// U+2029 joined the class with RR31-001: leaving them out aligned Go with Android but never with
// Apple, which redacts them through `\s++`, so a guest `console.log("Bearer\u2028"+token)` used to
// round-trip the token through the Android debug ring and these logs.
func TestSecretValueUnicodeSeparators(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"ascii space", "Bearer fakefakefakefake x", "[redacted] x"},
		{"nbsp after Bearer", "Bearer" + nbsp + "secretmaterial x", "[redacted] x"},
		{"nbsp after DPoP", "DPoP" + nbsp + "secretmaterial x", "[redacted] x"},
		{"ideographic space", "DPoP" + ideographic + "secretmaterial x", "[redacted] x"},
		{"ogham space", "Bearer" + ogham + "secretmaterial x", "[redacted] x"},
		{"en quad with a lowercase scheme", "bearer" + enQuad + "secretmaterial x", "[redacted] x"},
		{"thin space", "DPoP" + thin + "secretmaterial x", "[redacted] x"},
		{"medium mathematical space", "Bearer" + medMath + "secretmaterial x", "[redacted] x"},
		{"vertical tab", "Bearer\x0Bsecretmaterial x", "[redacted] x"},
		{"tab", "Bearer\tsecretmaterial x", "[redacted] x"},
		{"next line U+0085", "Bearer" + nl + "secretmaterial x", "[redacted] x"},
		{"line separator U+2028", "Bearer" + lineSep + "secretmaterial x", "[redacted] x"},
		{"paragraph separator U+2029", "DPoP" + paraSep + "secretmaterial x", "[redacted] x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := redact(tc.input); got != tc.want {
				t.Errorf("redact(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, sep string }{
		// Deliberately outside the class: U+200B is not whitespace in any engine, so it stays
		// visible on every platform. U+0085/U+2028/U+2029 used to be listed here as "given up to
		// keep all three platforms answering the same way"; that premise was wrong - Apple never
		// gave them up, because its `\s++` is Unicode White_Space - so RR31-001 moved all three
		// into the class and Go, Android and Apple now do answer the same way.
		{"zero width space", zwsp},
	} {
		t.Run("outside the class: "+tc.name, func(t *testing.T) {
			in := "Bearer" + tc.sep + "secretmaterial x"
			if got := redact(in); got != in {
				t.Errorf("redact(%q) = %q, want it left visible", in, got)
			}
		})
	}
	// The value half is the complement of the same class, so redaction stops at the next separator just
	// as it does on Apple: the tail survives, and it carries no secret material.
	t.Run("value stops at a separator", func(t *testing.T) {
		in := "Bearer abc" + nbsp + "def trailing part"
		want := "[redacted]" + nbsp + "def trailing part"
		if got := redact(in); got != want {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	})
}

// TestUnicodeSeparatorCredentialRedactedThroughTheLogger drives the same vector through the real path,
// so the line that reaches the writer is already redacted.
func TestUnicodeSeparatorCredentialRedactedThroughTheLogger(t *testing.T) {
	var b bytes.Buffer
	NewLogger(&b, slog.LevelInfo).Info("sync Bearer" + nbsp + "secretmaterial rejected")
	if strings.Contains(b.String(), "secretmaterial") {
		t.Fatalf("leaked a Unicode-separated credential: %s", b.String())
	}
	if !strings.Contains(b.String(), "[redacted]") {
		t.Fatalf("want the redaction marker in %s", b.String())
	}
}

// TestUnicodeSeparatorRunsStayBounded keeps the RR29-001 linearity promise for the widened classes: a
// 256K-separator run is scanned in linear time (worst case a quadratic engine would take minutes
// here) and rewritten at most to the marker. The 2 s ceiling leaves room for -race instrumentation.
func TestUnicodeSeparatorRunsStayBounded(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		// Nothing but separators behind the scheme word, so nothing is a credential.
		{"Bearer" + strings.Repeat(nbsp, 256*1024), "Bearer" + strings.Repeat(nbsp, 256*1024)},
		{"DPoP" + strings.Repeat(ideographic, 256*1024) + "x", "[redacted]"},
		{"DPoP" + strings.Repeat(thin, 256*1024) + "x", "[redacted]"},
		// U+2028 is a class member since RR31-001, so this run is separators plus a value and
		// redacts; one linear pass either way.
		{"Bearer" + strings.Repeat(lineSep, 256*1024) + "x", "[redacted]"},
		{"Bearer" + strings.Repeat(nl, 256*1024), "Bearer" + strings.Repeat(nl, 256*1024)},
	} {
		start := time.Now()
		if got := redact(tc.input); got != tc.want {
			t.Fatalf("unexpected rewrite of %d bytes: %s", len(tc.input), head(got))
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("redact took %s over %d bytes", elapsed, len(tc.input))
		}
	}
}

func head(s string) string {
	r := []rune(s)
	if len(r) > 80 {
		return string(r[:80]) + "..."
	}
	return s
}
