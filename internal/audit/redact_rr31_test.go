package audit

import (
	"strings"
	"testing"
)

// Regression tests for docs/reviews/rereview-31.md RR31-002..005. Synthetic fixtures only.

// TestSecretKeyTokens is the RR31-005 table: a secret word counts when it is a whole key token
// (camelCase, snake_case, kebab-case, dotted or glued together with another word), never when it
// is merely a substring of a longer word. The old substring rule blanked the value of `keyboard`,
// `monkey` and `codepage`, which hid identifiers a reader needs; it must keep redacting every
// spelling the platform actually uses for credentials.
func TestSecretKeyTokens(t *testing.T) {
	secret := []string{
		"token", "Token", "TOKENS", "tokens", "apiKey", "api_key", "API_KEY",
		"privateKey", "private_key", "PrivateKey", "clientSecret", "secret", "secrets", "securityToken",
		"password", "authorization", "Authorization", "cookie", "sessionCookie", "cookies",
		"dpop", "DPoP", "dpopNonce", "dpop_proof", "x-dpop-nonce", "dpopKey",
		"key", "keys", "keyId", "key_id", "signing_keys", "access_token", "refresh_token", "csrf_token",
		"max_tokens", "tokenType", "token_hash", "phrase", "code", "authCode", "device_code_hash",
		"pin_code", "audio", "audioUrl", "prompt", "promptText", "bearerToken",
	}
	visible := []string{
		"keyboard", "Keyboard", "keyboardLayout", "monkey", "monkeys", "MonkeyKing", "codepage", "codepages",
		"decode", "decoder", "punycode", "string_decoder", "tokenise", "tokenizer", "keysight",
		"keyword", "keywords", "passphrase", "passphraseless", "audiobook", "promptness", "secretariat",
		"apikeyless", "sessionRotationPolicy", "policyName",
		"appId", "sessionId", "deviceId", "requestId", "note", "region", "outcome",
	}
	for _, key := range secret {
		if !isSecretKey(key) {
			t.Errorf("isSecretKey(%q) = false, want the value redacted", key)
		}
		if got := Redact(map[string]any{key: "benign"})[key]; got != RedactedValue {
			t.Errorf("Redact(%q=benign) = %v, want %q", key, got, RedactedValue)
		}
	}
	for _, key := range visible {
		if isSecretKey(key) {
			t.Errorf("isSecretKey(%q) = true, want the key treated as an ordinary name", key)
			continue
		}
		if got := Redact(map[string]any{key: "keep me"})[key]; got != "keep me" {
			t.Errorf("Redact(%q=keep me) = %v, want the value kept", key, got)
		}
	}
}

// TestSchemeCaseInsensitive is RR31-002: audit context values judge the Bearer/DPoP scheme in any
// case, like internal/obs, the Android host and the Apple hosts. "retry-after bearer x" used to be
// stored verbatim because only the anchored bearerRe was case-insensitive.
func TestSchemeCaseInsensitive(t *testing.T) {
	const material = "secretmaterial"
	for _, scheme := range []string{"Bearer", "bearer", "BEARER", "BeArEr", "DPoP", "dpop", "DPOP", "DPop"} {
		for _, form := range []string{scheme + " " + material, "retry-after " + scheme + " " + material} {
			if got := redactString(form); got != RedactedValue {
				t.Errorf("redactString(%q) = %q, want %q", form, got, RedactedValue)
			}
		}
	}
	// A scheme word that is not separated from what follows is not a scheme: prose keeps reading.
	for _, s := range []string{"Bearerx " + material, "bearerly " + material, "Bearer", "dpop"} {
		if got := redactString(s); got != s {
			t.Errorf("redactString(%q) = %q, want it untouched", s, got)
		}
	}
}

// TestJWTShapes is RR31-003: the Go JWT rule matches the Apple/Kotlin shape, so a two-segment JWS
// and a dotless `eyJ` run of 16+ characters (a header cut by a bounding window) redact too.
func TestJWTShapes(t *testing.T) {
	// Fake fixtures, assembled at run time so the source never holds a literal token that
	// the push-time secret scanner (gitleaks `jwt` rule) would flag.
	hdr := "eyJ" + "hbGciOiJIUzI1NiJ9"        // {"alg":"HS256"}
	pay := "eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0" // {"sub":"1234567890"}
	redactWant := []string{
		hdr + "." + pay,                             // two-segment JWS
		hdr + "." + pay + ".c2lnbmF0dXJlYmxh",       // three segments
		"eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9", // dotless header
		"token " + hdr + "." + pay + " in transit",  // embedded in prose
		"eyJ" + strings.Repeat("a", 13),             // the 16-char floor
	}
	for _, s := range redactWant {
		if got := redactString(s); got != RedactedValue {
			t.Errorf("redactString(%q) = %q, want %q", s, got, RedactedValue)
		}
		if got := Redact(map[string]any{"details": s})["details"]; got != RedactedValue {
			t.Errorf("Redact(details=%q) = %v, want %q", s, got, RedactedValue)
		}
	}
	for _, s := range []string{
		"eyJ",                        // just the magic prefix
		"eyJhbGci",                   // 8 chars: below the dotless floor
		"eyJab.cd",                   // header and payload below the length floors
		"eyJ.abcdefg",                // nothing before the dot
		"deployed eyJ-less releases", // prose that mentions the prefix
	} {
		if got := redactString(s); got != s {
			t.Errorf("redactString(%q) = %q, want it untouched", s, got)
		}
	}
}

// TestLettersOnlyBlobIsRedacted is RR31-004: the base64 blob rule no longer lets a 32+ character
// run of pure letters through just because it holds no digit and none of `-_=+/`. Single-case runs
// stay visible: that is what a long word or identifier looks like, and a random base64 run of that
// length is mixed case with probability 1 - 2^-31.
func TestLettersOnlyBlobIsRedacted(t *testing.T) {
	mixed := []string{
		"abcdefghijklmnopqrstuvwxyzABCDEFGHIJ", // the review's 40-letter probe
		"abcdefghijklmnopqrstuvwxyzABCDEF",     // exactly at the 32-char floor
		strings.Repeat("aB", 16),               // alternating
	}
	for _, s := range mixed {
		if len(s) < 32 {
			t.Fatalf("fixture %q is shorter than the blob rule", s)
		}
		if got := redactString(s); got != RedactedValue {
			t.Errorf("redactString(letters-only %d-char run) = %q, want %q", len(s), got, RedactedValue)
		}
		if got := Redact(map[string]any{"details": s})["details"]; got != RedactedValue {
			t.Errorf("Redact(details=blob) = %v, want %q", got, RedactedValue)
		}
	}
	for _, s := range []string{
		strings.Repeat("Q", 32), strings.Repeat("k", 40), strings.Repeat("z", 64),
		strings.Repeat("A", 32) + "==", // padding is a separator for the class, keep it redacted below
	} {
		if s == strings.Repeat("A", 32)+"==" {
			if got := redactString(s); got != RedactedValue {
				t.Errorf("redactString(%q…) = %q, want the padded blob redacted", s[:16], got)
			}
			continue
		}
		if got := redactString(s); got != s {
			t.Errorf("redactString(single-case run %q…) = %q, want it untouched", s[:16], got)
		}
	}
	// The canonical-UUID exemption is untouched by the new letter rule: UUIDs carry digits and
	// dashes, and stay readable whatever the hex case.
	for _, u := range []string{uuidV7Sample, strings.ToUpper(uuidV4Sample)} {
		if got := redactString(u); got != u {
			t.Errorf("redactString(uuid %q) = %q, want it kept", u, got)
		}
	}
}
