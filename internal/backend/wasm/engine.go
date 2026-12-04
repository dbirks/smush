package wasm

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
)

// Engine pin: the embedded server module is verified before any guest starts.
const (
	// engineName is the engine identifier used in logs and the pin test.
	engineName = "quickjs-ng"

	// engineDepModule is the Go binding used to execute the module.
	engineDepModule = "github.com/fastschema/qjs"

	// engineDepVersionPinned is the qjs version in go.mod; only a fallback
	// for identifying the module file when build info is unavailable.
	engineDepVersionPinned = "v0.0.6"

	// engineModuleFile is the historical upstream module filename.
	engineModuleFile = "qjs.wasm"

	// enginePinnedVersion is the engine version embedded by this package.
	enginePinnedVersion = "0.18.0"

	// enginePinnedSHA256 is sha256 of the embedded qjs.wasm of that version.
	enginePinnedSHA256 = "1504d309cb472ea0c3f99a9ef12865b7537d85b4afc920a864fef14db44fc426"

	// enginePinHint is the action required whenever the pin assertions fail.
	enginePinHint = "backend QuickJS engine changed: update " +
		"docs/research/qjs-wasm-upgrade.md, THREAT-MODEL and the pin together"

	// engineUserAgentScript asks the loaded engine for its own identity.
	// fastschema/qjs registers the libc `navigator` global before any guest
	// code runs and lockdown deletes it, so this must be evaluated first.
	engineUserAgentScript = `String((typeof navigator === "object" && navigator)` +
		` ? (navigator.userAgent || "") : "")`
)

// engineIdentityProbeTimeout bounds the one-off engine identification at load. It includes the
// first WASM compile, so it matches compileBudget: 15 s was exceeded (18 s) on a loaded host.
const engineIdentityProbeTimeout = compileBudget

// engineReport is the identity of the wasm module that was actually loaded.
type engineReport struct {
	version    string // version reported by the engine itself ("" if unknown)
	sha256hex  string // sha256 of the module bytes ("" if unreadable)
	modulePath string // where the module bytes were read from
	err        error  // why a field is missing; never fatal
}

// pinned reports whether the loaded engine matches the pin.
func (r engineReport) pinned() bool {
	return r.version == enginePinnedVersion && r.sha256hex == enginePinnedSHA256
}

// moduleFingerprint is the cached identity of the engine module bytes.
type moduleFingerprint struct {
	sha256hex string
	path      string
}

var (
	// engineModuleFingerprint caches sha256(module bytes) + path per process:
	// the bytes are static, the hash is only ever needed for reporting.
	engineModuleFingerprint = sync.OnceValues(func() (moduleFingerprint, error) {
		b, path, err := engineModuleBytes()
		if err != nil {
			return moduleFingerprint{path: path}, err
		}
		sum := sha256.Sum256(b)
		return moduleFingerprint{sha256hex: hex.EncodeToString(sum[:]), path: path}, nil
	})

	// engineOnce guards the single load-time report.
	engineOnce sync.Once
)

//go:embed qjs-0.18.0.wasm
var embeddedEngine []byte

// QuickJSWasmBytes returns a copy of the verified server engine for other hosts.
func QuickJSWasmBytes() []byte { return bytes.Clone(embeddedEngine) }

func init() {
	if sum := sha256.Sum256(embeddedEngine); hex.EncodeToString(sum[:]) != enginePinnedSHA256 {
		panic("backend QuickJS engine checksum mismatch")
	}
}

func engineModuleBytes() ([]byte, string, error) {
	return embeddedEngine, "internal/backend/wasm/qjs-0.18.0.wasm", nil
}

// engineDepVersion is the qjs version this binary was built against.
func engineDepVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, m := range bi.Deps {
			if m.Path == engineDepModule && m.Version != "" && m.Version != "(devel)" {
				return m.Version
			}
		}
	}
	return engineDepVersionPinned
}

// engineVersionFromBytes reports whether the module bytes carry the expected
// engine version string (the `strings | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$'`
// check of docs/research/qjs-wasm-upgrade.md §1): the module embeds the
// "quickjs-ng/%s" navigator format plus the version literal.
func engineVersionFromBytes(b []byte, version string) bool {
	return bytes.Contains(b, []byte(engineName+"/")) && bytes.Contains(b, []byte(version))
}

// parseEngineUserAgent extracts the version from a "quickjs-ng/0.10.1" style
// navigator.userAgent; it returns "" when the string carries no version.
func parseEngineUserAgent(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return ""
	}
	if i := strings.Index(ua, engineName+"/"); i >= 0 {
		return strings.TrimSpace(ua[i+len(engineName)+1:])
	}
	rest := strings.TrimSpace(strings.Trim(ua, "/"))
	if i := strings.LastIndex(rest, "/"); i >= 0 {
		return strings.TrimSpace(rest[i+1:])
	}
	return rest
}

// probeEngineVersion instantiates one throwaway guest and asks the engine for
// its own version, before lockdown removes the `navigator` global. The probe
// guest is separate from any request guest so a probe fault can never fail a
// user request (and lockdown state is irrelevant to it).
func probeEngineVersion(cfg guestConfig) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), engineIdentityProbeTimeout)
	defer cancel()
	cfg.log = nil
	cfg.out = io.Discard
	g, err := newGuestUnreported(ctx, cfg)
	if err != nil {
		return "", err
	}
	defer g.close()
	v, err := g.eval("engine-version", engineUserAgentScript)
	if err != nil {
		return "", err
	}
	defer g.freeSafe(v)
	if !v.IsString() {
		return "", fmt.Errorf("engine version probe returned %s, want string", v.Type())
	}
	return parseEngineUserAgent(v.String()), nil
}

// engineIdentity resolves the loaded engine's identity. Every field is
// best-effort: missing values are reported, never fatal.
func engineIdentity(cfg guestConfig) engineReport {
	r := engineReport{}
	fp, hashErr := engineModuleFingerprint()
	r.sha256hex, r.modulePath = fp.sha256hex, fp.path
	r.version, r.err = probeEngineVersion(cfg)
	if hashErr != nil && r.err == nil {
		r.err = hashErr
	}
	return r
}

// engineIdentityReport turns an engineReport into the log record to emit: the
// pinned case is a single info line, anything else is a warning carrying the
// pin hint so the operator sees exactly what to update.
func engineIdentityReport(r engineReport) (slog.Level, string, []any) {
	attrs := []any{"engine", engineName, "version", r.version, "sha256", r.sha256hex}
	switch {
	case r.err != nil || r.sha256hex == "" || r.version == "":
		return slog.LevelWarn, enginePinHint + ": engine identity incomplete",
			append(attrs, "module", r.modulePath, "error", errString(r.err))
	case !r.pinned():
		return slog.LevelWarn, enginePinHint,
			append(attrs, "module", r.modulePath,
				"pinned_version", enginePinnedVersion, "pinned_sha256", enginePinnedSHA256)
	default:
		return slog.LevelInfo, "backend QuickJS engine loaded",
			append(attrs, "module", r.modulePath, "pinned", true)
	}
}

// reportEngine logs the verified engine identity on first load.
func reportEngine(log *slog.Logger, cfg guestConfig) {
	if log == nil {
		log = slog.Default()
	}
	engineOnce.Do(func() {
		level, msg, attrs := engineIdentityReport(engineIdentity(cfg))
		log.Log(context.Background(), level, msg, attrs...)
	})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
