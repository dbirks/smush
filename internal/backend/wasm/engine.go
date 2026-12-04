package wasm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
)

// Engine pin (docs/research/qjs-wasm-upgrade.md option B).
//
// The QuickJS-NG module that executes backend bundles is not ours: it is
// embedded by github.com/fastschema/qjs and selected by the dependency
// version in go.mod, so a silent dependency bump silently changes which
// engine advisories are reachable (docs/THREAT-MODEL.md, ADR-0002). These
// constants make that coupling explicit: TestEnginePin asserts them and the
// driver logs the same identity once per process when the module is loaded.
// Changing go.mod's qjs requirement requires changing these together with the
// research doc, THREAT-MODEL and the docs/ARCHITECTURE.md §1 pin row.
const (
	// engineName is the engine identifier used in logs and the pin test.
	engineName = "quickjs-ng"

	// engineDepModule is the Go module that embeds the wasm we execute.
	engineDepModule = "github.com/fastschema/qjs"

	// engineDepVersionPinned is the qjs version in go.mod; only a fallback
	// for identifying the module file when build info is unavailable.
	engineDepVersionPinned = "v0.0.6"

	// engineModuleFile is the embedded module inside that module.
	engineModuleFile = "qjs.wasm"

	// enginePinnedVersion is the engine version the pinned dependency ships
	// (docs/research/qjs-wasm-upgrade.md §1).
	enginePinnedVersion = "0.10.1"

	// enginePinnedSHA256 is sha256 of the embedded qjs.wasm of that version.
	enginePinnedSHA256 = "88fcbeead33cca3ec8394feb0fb3eec8047ec9ac5062aba7a63799cee11989b7"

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

// engineModuleBytes reads the qjs.wasm the binding embeds. The binding exposes
// no accessor for its //go:embed bytes, so the module is located on disk from
// the build's module graph (module cache, or the main module's vendor tree).
func engineModuleBytes() ([]byte, string, error) {
	var errs []string
	for _, path := range engineModuleCandidates() {
		b, err := os.ReadFile(path)
		if err == nil && len(b) > 0 {
			return b, path, nil
		}
		if err != nil {
			errs = append(errs, path+": "+err.Error())
		}
	}
	return nil, "", fmt.Errorf("%s not found on disk (%s); %s", engineDepModule,
		strings.Join(errs, ", "), enginePinHint)
}

// engineModuleCandidates returns the plausible locations of the engine module,
// keyed by the dependency version recorded in the binary's build info so a
// bumped dependency is found and reported instead of being missed silently.
func engineModuleCandidates() []string {
	version := engineDepVersion()
	var out []string
	for _, root := range moduleCacheRoots() {
		out = append(out, filepath.Join(root, moduleEscape(engineDepModule)+"@"+version, engineModuleFile))
	}
	for _, root := range mainModuleRoots() {
		out = append(out, filepath.Join(root, "vendor", engineDepModule, engineModuleFile))
	}
	return out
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

// moduleEscape applies the go module cache's path escaping (uppercase -> "!x").
func moduleEscape(path string) string {
	if strings.IndexFunc(path, unicodeIsUpper) < 0 {
		return path
	}
	var b strings.Builder
	for _, r := range path {
		if unicodeIsUpper(r) {
			b.WriteRune('!')
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func unicodeIsUpper(r rune) bool { return r >= 'A' && r <= 'Z' }

// moduleCacheRoots lists candidate GOMODCACHE directories.
func moduleCacheRoots() []string {
	var roots []string
	add := func(p string) {
		if p != "" {
			roots = append(roots, filepath.Clean(p))
		}
	}
	add(os.Getenv("GOMODCACHE"))
	if gp := os.Getenv("GOPATH"); gp != "" {
		for _, e := range filepath.SplitList(gp) {
			add(filepath.Join(e, "pkg", "mod"))
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, "go", "pkg", "mod"))
	}
	return roots
}

// mainModuleRoots lists candidate roots of the running main module (for
// -mod=vendor builds, where the dependency's qjs.wasm lives under vendor/).
func mainModuleRoots() []string {
	var roots []string
	add := func(p string) {
		if p != "" {
			p = filepath.Clean(p)
			for _, r := range roots {
				if r == p {
					return
				}
			}
			roots = append(roots, p)
		}
	}
	if mod := os.Getenv("GOMOD"); mod != "" && filepath.Base(mod) == "go.mod" {
		add(filepath.Dir(mod))
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "gomod" && filepath.Base(s.Value) == "go.mod" {
				add(filepath.Dir(s.Value))
			}
		}
	}
	// Last resort: walk up from the working directory (tests run in the
	// package directory, so this finds the repo root).
	if cwd, err := os.Getwd(); err == nil {
		dir := cwd
		for i := 0; dir != "" && i < 12; i++ {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				add(dir)
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return roots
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

// reportEngine identifies the engine module on first load and logs it (BE-02,
// research option B). It is deliberately non-fatal in every branch: a pin
// mismatch or an unreadable module must be loud in the log, not a startup
// failure. TestEnginePin is what turns the same expectation into a build gate.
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
