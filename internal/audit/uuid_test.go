package audit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Audit records must keep canonical UUIDs: session, app and device ids in this platform
// are UUIDv7, and blobRe (dashes are in its class) used to redact them as base64 blobs,
// so e.g. a debug.start trail named only the app and the device.
//
// The exemption is narrow and these tests pin its edges: it applies to the blob rule
// only, so a UUID under a secret-named key and a UUID fused into a longer opaque string
// are still blanked. All fixtures are synthetic.

const (
	uuidV7Sample = "018f3d2c-4b1a-7e5f-9c30-2f6a1b04d8e1" // version 7, variant 9
	uuidV4Sample = "6c9f1d2e-3a4b-4c5d-8e6f-0a1b2c3d4e5f" // version 4, variant 8
)

// TestUUIDKeptUnderPlainKey is the regression itself: canonical UUIDs of any version
// survive the blob rule when the key is not secret-shaped.
func TestUUIDKeptUnderPlainKey(t *testing.T) {
	cases := map[string]string{
		"sessionId": uuidV7Sample,                  // the debug.start case
		"requestId": uuidV4Sample,                  // any version
		"appId":     strings.ToUpper(uuidV4Sample), // upper-case hex too
		"deviceId":  "018F3D2C-4B1A-7E5F-9C30-2F6A1B04D8E1",
	}
	for key, want := range cases {
		got := Redact(map[string]any{key: want})[key]
		if got != want {
			t.Errorf("Redact(%q=%q) = %v, want the UUID kept", key, want, got)
		}
	}
}

// TestUUIDStillRedactedUnderSecretKey: the key beats the value shape.
func TestUUIDStillRedactedUnderSecretKey(t *testing.T) {
	for _, key := range []string{"token", "secret", "apiKey", "password", "authorization", "code"} {
		got := Redact(map[string]any{key: uuidV7Sample})[key]
		if got != RedactedValue {
			t.Errorf("Redact(%q=<uuid>) = %v, want %q", key, got, RedactedValue)
		}
	}
	// nested under a plain key: the inner secret-shaped key still wins
	got := Redact(map[string]any{"meta": map[string]any{"token": uuidV7Sample}})["meta"]
	if b, err := json.Marshal(got); err != nil || string(b) != `{"token":"`+RedactedValue+`"}` {
		t.Errorf("nested secret-key map = %v, want token redacted", got)
	}
	hdrs := Redact(map[string]any{"headers": map[string]string{"authorization": uuidV7Sample}})["headers"]
	if m, ok := hdrs.(map[string]string); !ok || m["authorization"] != RedactedValue {
		t.Errorf("map[string]string under secret key = %v", hdrs)
	}
	// a whole map under a secret key collapses to the redaction marker
	if got := Redact(map[string]any{"token": map[string]any{"inner": uuidV7Sample}})["token"]; got != RedactedValue {
		t.Errorf("map under secret key = %v, want %q", got, RedactedValue)
	}
	// a list of ids under a plain key keeps its elements
	list := Redact(map[string]any{"sessionIds": []any{uuidV7Sample}})["sessionIds"]
	if el, ok := list.([]any); !ok || len(el) != 1 || el[0] != uuidV7Sample {
		t.Errorf("list of uuids = %v, want the uuid kept", list)
	}
	// the whole list under a secret key collapses to the marker
	if got := Redact(map[string]any{"tokens": []any{uuidV7Sample}})["tokens"]; got != RedactedValue {
		t.Errorf("list under secret key = %v, want %q", got, RedactedValue)
	}
}

// TestNonUUIDBlobsStillRedacted closes the door the exemption opens: only the exact
// canonical form is an identifier. A 32-hex digest, a UUID with a suffix, a UUID with a
// mistyped group length and a UUID inside a longer token are all still blobs.
func TestNonUUIDBlobsStillRedacted(t *testing.T) {
	digest := strings.ReplaceAll(uuidV7Sample, "-", "") // 32 hex chars, no dashes
	cases := map[string]string{
		"digest32hex":    digest,
		"uuidSuffix":     uuidV7Sample + "cafebabe",             // uuid + 8 chars, one opaque run
		"uuidPrefix":     "deadbeef" + uuidV4Sample,             // 8 chars + uuid
		"uuidWrongLen":   "018f3d2c-4b1a-7e5f-9c30-2f6a1b04d8e", // 8-4-4-4-11
		"uuidUnderscore": strings.ReplaceAll(uuidV7Sample, "-", "_"),
	}
	for name, s := range cases {
		if !blobRe.MatchString(s) {
			t.Fatalf("fixture %s = %q no longer hits the blob rule; pick a real blob", name, s)
		}
		if got := Redact(map[string]any{"note": s})["note"]; got != RedactedValue {
			t.Errorf("%s = %q kept, want %q", name, s, RedactedValue)
		}
	}
}

// TestIsCanonicalUUID pins the shape guard itself, including the near misses that must
// not create a bypass of the blob rule.
func TestIsCanonicalUUID(t *testing.T) {
	keep := []string{
		uuidV7Sample,
		uuidV4Sample,
		strings.ToUpper(uuidV7Sample),
		"00000000-0000-0000-0000-000000000000", // nil UUID is still canonical
	}
	for _, s := range keep {
		if !isCanonicalUUID(s) {
			t.Errorf("isCanonicalUUID(%q) = false, want true", s)
		}
	}
	drop := []string{
		"",
		uuidV7Sample + " ",
		" " + uuidV4Sample,
		uuidV7Sample + "cafebabe",
		"deadbeef" + uuidV4Sample,
		strings.ReplaceAll(uuidV7Sample, "-", ""),
		strings.ReplaceAll(uuidV7Sample, "-", "_"),
		"018f3d2c-4b1a-7e5f-9c30-2f6a1b04d8e",  // one digit short
		"018f3d2c4b1a-7e5f-9c30-2f6a1b04d8e1",  // misplaced dash
		"018f3d2c-4b1a-7e5f-9c30-2f6a1b04d8zz", // not hex
	}
	for _, s := range drop {
		if isCanonicalUUID(s) {
			t.Errorf("isCanonicalUUID(%q) = true, want false", s)
		}
	}
}

// TestRecordKeepsSessionUUID is the end-to-end form of the debugsess finding: what is
// written to audit_events.context must name the session, and a secret next to it must
// still be gone.
func TestRecordKeepsSessionUUID(t *testing.T) {
	l, db, _ := newLog(t)
	ctx := context.Background()
	e := Event{
		Action:    "debug.start",
		Target:    "app1",
		ActorKind: "user",
		ActorID:   "admin-1",
		Context: map[string]any{
			"sessionId": uuidV7Sample,
			"deviceId":  "dev-a",
			"token":     uuidV4Sample,
		},
	}
	if err := l.Record(ctx, e); err != nil {
		t.Fatal(err)
	}
	events, _, err := l.List(ctx, Query{Action: "debug.start"})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if got := events[0].Context["sessionId"]; got != uuidV7Sample {
		t.Errorf("sessionId = %v, want %q", got, uuidV7Sample)
	}
	if got := events[0].Context["deviceId"]; got != "dev-a" {
		t.Errorf("deviceId = %v, want dev-a", got)
	}
	if got := events[0].Context["token"]; got != RedactedValue {
		t.Errorf("token = %v, want %q", got, RedactedValue)
	}
	// and the same shape on the raw stored JSON
	var raw string
	if err := db.QueryRow(`SELECT context FROM audit_events WHERE action='debug.start'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, uuidV7Sample) || strings.Contains(raw, uuidV4Sample) {
		t.Errorf("stored context = %s", raw)
	}
}
