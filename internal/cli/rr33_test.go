package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// RR33-010: the element table renders a missing field as the empty string (never Go's <nil>), and a
// present-but-non-string field through %v so a host that violates the string-only ui-tree contract
// is visible rather than silently blanked.

func rr33RelayLines(t *testing.T, elements ...any) string {
	t.Helper()
	var buf bytes.Buffer
	printRelay(&App{Out: &buf}, map[string]any{"elements": elements})
	return buf.String()
}

func TestRR33PrintRelayFieldRendering(t *testing.T) {
	out := rr33RelayLines(t,
		map[string]any{"ref": "@1", "role": "button", "label": "Run"},
		map[string]any{"ref": "@9", "role": "switch"},
		map[string]any{"label": "hi"},
		map[string]any{"ref": "@3", "role": "slider", "label": true},
		map[string]any{"ref": 7, "role": "text", "label": float64(3)},
		map[string]any{"ref": "@5", "role": "list", "label": []any{"a", "b"}},
		map[string]any{"ref": "@6", "role": "text", "label": nil},
		"junk",
	)
	for _, want := range []string{
		"@1 button \"Run\"\n",
		"@9 switch \"\"\n",     // absent label
		"  \"hi\"\n",           // absent ref and role
		"@3 slider \"true\"\n", // non-string label stays visible
		"7 text \"3\"\n",       // non-string ref prints through %v
		"@5 list \"[a b]\"\n",  // non-scalar label prints via %v
		"@6 text \"\"\n",       // an explicit null reads as no label
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "junk") {
		t.Errorf("non-object element printed: %q", out)
	}
	for _, bad := range []string{"<nil>", "%!"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
}

// The JSON mode of the relay output is untouched by the text rendering fix.
func TestRR33PrintRelayJSONModeUnchanged(t *testing.T) {
	var buf bytes.Buffer
	app := &App{Out: &buf, JSON: true}
	result := map[string]any{"elements": []any{map[string]any{"ref": "@1", "role": "button"}}}
	printRelay(app, result)
	if !strings.Contains(buf.String(), `"ref":"@1"`) || strings.Contains(buf.String(), `switch`) {
		t.Fatalf("json output = %q", buf.String())
	}
}

// RR33-014: previewRepo shares sdkkit's walk-up instead of re-implementing it, and keeps its own
// requirement that the checkout carries the preview driver.
func TestRR33PreviewRepoUsesTheSharedWalk(t *testing.T) {
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const smushMod = "module github.com/dbirks/smush\n"

	t.Run("a nested start directory finds the ancestor checkout", func(t *testing.T) {
		root := t.TempDir()
		write(filepath.Join(root, "go.mod"), smushMod)
		write(filepath.Join(root, "scripts", "preview-driver.mjs"), "")
		nested := filepath.Join(root, "internal", "cli")
		if err := os.MkdirAll(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SMUSH_REPO", nested)
		got, err := previewRepo()
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Clean(root); got != want {
			t.Fatalf("repo = %q, want %q", got, want)
		}
	})

	t.Run("the current directory is a checkout", func(t *testing.T) {
		root := t.TempDir()
		write(filepath.Join(root, "go.mod"), smushMod)
		write(filepath.Join(root, "scripts", "preview-driver.mjs"), "")
		t.Setenv("SMUSH_REPO", "")
		t.Chdir(root)
		got, err := previewRepo()
		if err != nil || got != filepath.Clean(root) {
			t.Fatalf("repo = %q, %v", got, err)
		}
	})

	t.Run("a checkout without the driver keeps walking up", func(t *testing.T) {
		// The inner tree is a Smush checkout but has no driver (a vendored or partial copy); the
		// outer one has both, so the outer one wins rather than the walk stopping at the first
		// go.mod it likes.
		outer := t.TempDir()
		write(filepath.Join(outer, "go.mod"), smushMod)
		write(filepath.Join(outer, "scripts", "preview-driver.mjs"), "")
		inner := filepath.Join(outer, "vendor", "smush")
		write(filepath.Join(inner, "go.mod"), smushMod)
		t.Setenv("SMUSH_REPO", inner)
		got, err := previewRepo()
		if err != nil {
			t.Fatalf("previewRepo: %v", err)
		}
		if want := filepath.Clean(outer); got != want {
			t.Fatalf("repo = %q, want the outer checkout %q", got, want)
		}
	})

	t.Run("a driver or a smush module alone is not enough", func(t *testing.T) {
		root := t.TempDir()
		write(filepath.Join(root, "scripts", "preview-driver.mjs"), "")
		t.Setenv("SMUSH_REPO", root)
		_, err := previewRepo()
		wantProblemCode(t, err, httpx.CodeUnavailable)

		other := t.TempDir()
		write(filepath.Join(other, "go.mod"), "module github.com/dbirks/smush-fork\n")
		write(filepath.Join(other, "scripts", "preview-driver.mjs"), "")
		t.Setenv("SMUSH_REPO", other)
		_, err = previewRepo()
		wantProblemCode(t, err, httpx.CodeUnavailable)
	})

	t.Run("a smush checkout with no driver anywhere is refused", func(t *testing.T) {
		root := t.TempDir()
		write(filepath.Join(root, "go.mod"), smushMod)
		t.Setenv("SMUSH_REPO", root)
		_, err := previewRepo()
		wantProblemCode(t, err, httpx.CodeUnavailable)
	})
}
