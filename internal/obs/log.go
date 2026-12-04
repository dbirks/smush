// Package obs supplies redacted logging, app log storage and metrics.
package obs

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"regexp"

	"github.com/dbirks/smush/internal/httpx"
)

var secretKey = regexp.MustCompile(`(?i)(token|secret|password|authorization|cookie|dpop|key|prompt|audio)`)

// sepClass is the Bearer/DPoP separator class, spelled out as a character class body: the
// scalars ICU counts as `\s` (the engine family behind the Apple hosts' NSRegularExpression),
// which is ASCII whitespace plus U+0085, U+00A0, U+1680, U+2000-U+200A, U+2028, U+2029, U+202F,
// U+205F and U+3000. Go's and Java's `\s` are ASCII-only, so the class is written literally to
// make `Bearer`+a Unicode space+`token` redact the same way on all three platforms (F-1 of
// docs/research/sanitizer-regex-portability.md, RR31-001). Keep byte-identical with
// internal/audit sepClass and clients/android HostBridge.kt SECRET_SCHEME.
const sepClass = `\t\n\x0B\f\r \x{0085}\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}`

// secretValue matches credential-shaped substrings in log output. The smush_* prefixes are the
// platform's own tokens: smush_adm_ (internal/auth.TokenPrefix), smush_dat_ and smush_drt_
// (internal/devices.AccessPrefix / RefreshPrefix); each body is 43 base64url chars, so the {16,}
// repetition separates real tokens from prose that merely names a prefix. The value half of the
// scheme alternative is sepClass negated, so a run of separators alone never counts as a
// credential. Keep in sync with the CI filter in scripts/verify.sh.
var secretValue = regexp.MustCompile(`(?i)(smush_[a-z]+_[A-Za-z0-9_-]{16,}|(?:Bearer|DPoP)[` + sepClass + `]+[^` + sepClass + `]+)`)

func redact(s string) string { return secretValue.ReplaceAllString(s, "[redacted]") }

// errorText renders an error as its message. Typed-nil errors (a non-nil interface holding a nil
// pointer) can panic in Error(); they report not-an-error so the caller falls back to JSON.
func errorText(v any) (text string, ok bool) {
	err, isErr := v.(error)
	if !isErr || err == nil {
		return "", false
	}
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	return err.Error(), true
}

// normErrors replaces error values nested in maps/slices with their message before JSON marshalling,
// which would otherwise emit "{}" for error types with only unexported fields. Containers are copied
// rather than mutated so the caller's data (and any concurrent reader) is untouched.
func normErrors(v any, depth int) any {
	if text, ok := errorText(v); ok {
		return text
	}
	if depth > 8 {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, ev := range x {
			out[k] = normErrors(ev, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, ev := range x {
			out[i] = normErrors(ev, depth+1)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, ev := range x {
			out[i] = normErrors(ev, depth+1)
		}
		return out
	}
	return v
}

func clean(a slog.Attr) slog.Attr {
	if secretKey.MatchString(a.Key) {
		return slog.String(a.Key, "[redacted]")
	}
	a.Value = a.Value.Resolve()
	if text, ok := errorText(a.Value.Any()); ok {
		return slog.String(a.Key, redact(text))
	}
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(redact(a.Value.String()))
	case slog.KindGroup:
		g := a.Value.Group()
		for i := range g {
			g[i] = clean(g[i])
		}
		a.Value = slog.GroupValue(g...)
	case slog.KindAny:
		b, e := json.Marshal(normErrors(a.Value.Any(), 0))
		if e != nil {
			a.Value = slog.StringValue("[redacted]")
			break
		}
		var v any
		if json.Unmarshal(b, &v) != nil {
			a.Value = slog.StringValue("[redacted]")
			break
		}
		a.Value = slog.AnyValue(cleanAny(v))
	}
	return a
}
func cleanAny(v any) any {
	switch x := v.(type) {
	case string:
		return redact(x)
	case map[string]any:
		for k, v := range x {
			if secretKey.MatchString(k) {
				x[k] = "[redacted]"
			} else {
				x[k] = cleanAny(v)
			}
		}
	case []any:
		for i := range x {
			x[i] = cleanAny(x[i])
		}
	}
	return v
}

type handler struct {
	h         slog.Handler
	sensitive bool
}

func (h handler) Enabled(ctx context.Context, l slog.Level) bool { return h.h.Enabled(ctx, l) }
func (h handler) Handle(ctx context.Context, r slog.Record) error {
	nr := slog.NewRecord(r.Time, r.Level, redact(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if h.sensitive {
			a = slog.String(a.Key, "[redacted]")
		} else {
			a = clean(a)
		}
		nr.AddAttrs(a)
		return true
	})
	return h.h.Handle(ctx, nr)
}
func (h handler) WithAttrs(as []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(as))
	for i, a := range as {
		if h.sensitive {
			out[i] = slog.String(a.Key, "[redacted]")
		} else {
			out[i] = clean(a)
		}
	}
	return handler{h: h.h.WithAttrs(out), sensitive: h.sensitive}
}
func (h handler) WithGroup(name string) slog.Handler {
	return handler{h: h.h.WithGroup(name), sensitive: h.sensitive || secretKey.MatchString(name)}
}
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(handler{h: slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})})
}

type idsKey struct{}

func WithIDs(ctx context.Context, attrs ...slog.Attr) context.Context {
	old, _ := ctx.Value(idsKey{}).([]slog.Attr)
	all := append([]slog.Attr(nil), old...)
	all = append(all, attrs...)
	return context.WithValue(ctx, idsKey{}, all)
}
func Logger(ctx context.Context) *slog.Logger {
	l := slog.Default()
	if id := httpx.RequestID(ctx); id != "" {
		l = l.With("requestId", id)
	}
	attrs, _ := ctx.Value(idsKey{}).([]slog.Attr)
	args := make([]any, len(attrs))
	for i, a := range attrs {
		args[i] = a
	}
	return l.With(args...)
}
