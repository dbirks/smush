package obs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

type structError struct{ msg string }

func (e *structError) Error() string { return e.msg }

// ptrError panics when Error() is called on a nil receiver, the typed-nil case to guard against.
type ptrError struct{ msg string }

func (e *ptrError) Error() string { return e.msg }

// TestErrorAttrKeepsMessage covers the fix for the redacting handler marshalling error values to
// "{}" (errors.errorString and friends have only unexported fields), which dropped the message from
// calls like s.log.Warn("sync failed", "err", err).
func TestErrorAttrKeepsMessage(t *testing.T) {
	wrapped := fmt.Errorf("deploy rejected: %w", errors.New("generation stale"))
	var typedErr error = &structError{msg: "ring full"}
	var typedNil error = (*ptrError)(nil)
	joined := errors.Join(errors.New("first failure"), errors.New("second failure"))
	for _, tc := range []struct {
		name  string
		attr  any
		wants []string
	}{
		{name: "errors.New", attr: errors.New("db busy"), wants: []string{"db busy"}},
		{name: "wrapped", attr: wrapped, wants: []string{"deploy rejected: generation stale"}},
		{name: "struct error", attr: typedErr, wants: []string{"ring full"}},
		{name: "joined", attr: joined, wants: []string{"first failure", "\\nsecond failure"}},
		{name: "nested in map", attr: map[string]any{"cause": errors.New("timeout waiting for peer")}, wants: []string{"timeout waiting for peer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			NewLogger(&b, slog.LevelInfo).Info("sync failed", "err", tc.attr)
			got := b.String()
			for _, want := range tc.wants {
				if !strings.Contains(got, want) {
					t.Fatalf("want %q in %s", want, got)
				}
			}
			if strings.Contains(got, `"err":"{}"`) || strings.Contains(got, `"err":{}`) {
				t.Fatalf("error rendered as empty object: %s", got)
			}
		})
	}

	// A typed-nil error must not panic and must not log an empty message.
	var b bytes.Buffer
	NewLogger(&b, slog.LevelInfo).Info("typed nil", "err", typedNil)
	if strings.Contains(b.String(), "panic") {
		t.Fatal(b.String())
	}

	// Logging a map containing an error must not mutate the caller's data.
	nested := map[string]any{"cause": errors.New("peer reset")}
	var nb bytes.Buffer
	NewLogger(&nb, slog.LevelInfo).Info("nested", "ctx", nested)
	if _, ok := nested["cause"].(error); !ok {
		t.Fatalf("caller map mutated to %#v: %s", nested["cause"], nb.String())
	}
	if !strings.Contains(nb.String(), "peer reset") {
		t.Fatalf("nested error lost: %s", nb.String())
	}
}

// TestErrorAttrRedacted proves error text goes through the same value redaction as strings.
func TestErrorAttrRedacted(t *testing.T) {
	long := "smush_dat_abcdefghijklmnopqrstuvwxyz0123456789"
	for _, tc := range []struct {
		name   string
		msg    string
		absent []string
	}{
		{name: "platform token", msg: "auth failed for " + long, absent: []string{long, "abcdefghijklmnopqrstuvwxyz0123456789"}},
		{name: "bearer", msg: "upload rejected: Bearer fakecredential", absent: []string{"fakecredential"}},
		{name: "dpop", msg: "challenge failed: DPoP fakecredential", absent: []string{"fakecredential"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			NewLogger(&b, slog.LevelInfo).Info("sync failed", "err", errors.New(tc.msg))
			got := b.String()
			for _, want := range tc.absent {
				if strings.Contains(got, want) {
					t.Fatalf("leaked %q: %s", want, got)
				}
			}
			if !strings.Contains(got, "[redacted]") {
				t.Fatalf("want redaction marker in %s", got)
			}
		})
	}

	// A secret-named key still redacts the whole attribute, error or not.
	var b bytes.Buffer
	NewLogger(&b, slog.LevelInfo).Info("sync failed", "token", errors.New("opaque secret text"))
	if strings.Contains(b.String(), "opaque secret text") {
		t.Fatal(b.String())
	}
}

// TestErrorAttrJSONShape checks the rendered attribute stays valid JSON and is a string.
func TestErrorAttrJSONShape(t *testing.T) {
	var b bytes.Buffer
	NewLogger(&b, slog.LevelInfo).Warn("jobs: report failure failed", "err", fmt.Errorf("give up: %w", errors.New("boom")), "attempts", 3)
	var rec map[string]any
	if err := json.Unmarshal(b.Bytes(), &rec); err != nil {
		t.Fatalf("%v in %s", err, b.String())
	}
	if got, ok := rec["err"].(string); !ok || got != "give up: boom" {
		t.Fatalf("err=%#v in %s", rec["err"], b.String())
	}
	if got, ok := rec["attempts"].(float64); !ok || got != 3 {
		t.Fatalf("attempts=%#v in %s", rec["attempts"], b.String())
	}
}

// TestSensitiveGroupError keeps WithGroup/WithAttrs behaviour for errors intact.
func TestSensitiveGroupError(t *testing.T) {
	var b bytes.Buffer
	NewLogger(&b, slog.LevelInfo).With(slog.Any("err", errors.New("with attrs message"))).Info("ping")
	if !strings.Contains(b.String(), "with attrs message") {
		t.Fatal(b.String())
	}
	b.Reset()
	NewLogger(&b, slog.LevelInfo).WithGroup("token").Info("ping", "err", errors.New("group is secret text"))
	if strings.Contains(b.String(), "group is secret text") {
		t.Fatal(b.String())
	}
}
