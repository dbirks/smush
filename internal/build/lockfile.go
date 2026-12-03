package build

import (
	"fmt"
	"strings"
)

// Minimal, section-aware parser for the subset of YAML that pnpm-lock.yaml v6+
// uses (PKG-04). It is deliberately not a YAML implementation: it understands
// top-level keys, entries indented by exactly two spaces underneath them and
// scalar fields indented by four spaces, plus quoted keys. Everything else is
// ignored, which is the point — a stray two-space key in a section we do not
// model (`settings:` in real lockfiles, or a crafted `evil:` block) must never
// be mistaken for an allowed package.

// lockNode is one entry of a top-level section (indent 2) with its immediate
// scalar fields (indent 4).
type lockNode struct {
	Key    string            // normalized key (unquoted, peer suffix removed)
	Line   int               // 1-based line of the key
	Fields map[string]string // indent-4 scalar keys, lower-cased
}

// pnpmLock is the parsed view of pnpm-lock.yaml keyed by top-level section.
type pnpmLock struct {
	Sections map[string][]lockNode
}

// parsePnpmLock parses lockfile bytes. Unknown/extra sections are recorded but
// never consulted by packageNames; an empty document yields an empty result.
func parsePnpmLock(data []byte) *pnpmLock {
	out := &pnpmLock{Sections: map[string][]lockNode{}}
	section := ""
	var nodes []lockNode
	flush := func() {
		if section != "" && len(nodes) > 0 {
			out.Sections[section] = append(out.Sections[section], nodes...)
		}
		nodes = nil
	}
	for i, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimRight(raw, " \t")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "---" || trimmed == "..." { // YAML document marker
			flush()
			section = ""
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		key, value, ok := splitYAMLKey(trimmed)
		if !ok {
			continue
		}
		switch indent {
		case 0:
			flush()
			section = key
			_ = value
		case 2:
			if section == "" {
				continue
			}
			nodes = append(nodes, lockNode{Key: key, Line: i + 1, Fields: map[string]string{}})
		case 4:
			if len(nodes) == 0 {
				continue
			}
			nodes[len(nodes)-1].Fields[strings.ToLower(key)] = value
		}
	}
	flush()
	return out
}

// splitYAMLKey returns the normalized key and inline value of a `key: value`
// (or `key:`) line. Quoted keys ('@scope/pkg@1.0.0': / "name":) are unquoted so
// that scoped packages normalize the same way quoted and unquoted ones do.
func splitYAMLKey(s string) (key, value string, ok bool) {
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case ':':
			if inSingle || inDouble {
				continue
			}
			if i+1 == len(s) || s[i+1] == ' ' {
				return unquote(strings.TrimSpace(s[:i])), unquote(strings.TrimSpace(s[i+1:])), true
			}
		}
	}
	return "", "", false
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n", `\t`, "\t").Replace(s[1 : len(s)-1])
	}
	return s
}

// lockPackageName returns the npm package name a lockfile key refers to:
// "@scope/pkg@1.0.0(peer@2)" -> "@scope/pkg", "pkg@1.0.0" -> "pkg",
// "alias@npm:real@1.0.0" -> "alias". Keys that are not package references
// (importer paths, settings keys, comments) return ok == false.
func lockPackageName(key string) (string, bool) {
	name := key
	if i := strings.IndexByte(name, '('); i > 0 {
		name = name[:i] // peer-dependency suffix
	}
	aliased := false
	if i := strings.Index(name, "@npm:"); i > 0 {
		name, aliased = name[:i], true // aliased dependency: the alias is the name
	}
	if !aliased {
		at := lastAtSep(name)
		if at <= 0 {
			return "", false // no version part: not a package reference
		}
		name = name[:at]
	}
	if !looksLikePackageName(name) {
		return "", false
	}
	return name, true
}

// looksLikePackageName reports whether s is a plausible npm package name, so
// that unusual keys (paths, `true`, empty strings) never widen the allow-list.
func looksLikePackageName(s string) bool {
	if s == "" || s == "." || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-' || c == '_' || c == '.' || c == '@' || c == '/':
		default:
			return false
		}
	}
	return true
}

// packageNames is the set of npm package names listed in the lockfile's
// `packages:` and `snapshots:` sections (the PKG-04 allow-list source).
func (l *pnpmLock) packageNames() map[string]bool {
	out := map[string]bool{}
	for _, section := range []string{"packages", "snapshots"} {
		for _, n := range l.Sections[section] {
			if name, ok := lockPackageName(n.Key); ok {
				out[name] = true
			}
		}
	}
	return out
}

// buildScriptPackages returns "name (line N)" for every entry in `snapshots:`
// or `packages:` that requests lifecycle scripts (requiresBuild: true).
func (l *pnpmLock) buildScriptPackages() []string {
	var out []string
	for _, section := range []string{"snapshots", "packages"} {
		for _, n := range l.Sections[section] {
			if strings.EqualFold(n.Fields["requiresbuild"], "true") {
				if name, ok := lockPackageName(n.Key); ok {
					out = append(out, fmt.Sprintf("%s (line %d)", name, n.Line))
				}
			}
		}
	}
	return out
}
