package build

import (
	"fmt"
	"strings"
)

// Minimal, section-aware parser for the subset of YAML that pnpm-lock.yaml v9
// uses (PKG-04, M2-002). It is deliberately not a YAML implementation: it
// understands a top-level section name, entries indented by exactly two spaces
// underneath it, scalar fields indented by four spaces, quoted keys, and YAML
// block scalars. Everything else is ignored, which is the point — a stray
// two-space key in a section we do not model (`settings:` in real lockfiles, or
// a crafted `evil:` block) must never be mistaken for an allowed package, and
// text inside a block scalar is never a key.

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
// never consulted by packageNames/identities; an empty document yields an empty
// result.
func parsePnpmLock(data []byte) *pnpmLock {
	out := &pnpmLock{Sections: map[string][]lockNode{}}
	section := ""
	var nodes []lockNode
	skipBlock := false // inside a `key: |` block scalar: no keys below it
	resolution := false
	skipIndent := -1
	flush := func() {
		if section != "" && len(nodes) > 0 {
			out.Sections[section] = append(out.Sections[section], nodes...)
		}
		nodes = nil
	}
	for i, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimRight(raw, " \t")
		indent := len(line) - len(strings.TrimLeft(line, " "))
		trimmed := strings.TrimSpace(line)
		if skipBlock {
			// A block scalar body is text, never structure. It ends at the first
			// line that is not more indented (blank lines belong to it).
			if trimmed == "" || indent > skipIndent {
				continue
			}
			skipBlock = false
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if indent == 0 && trimmed == "---" || trimmed == "..." { // document marker
			flush()
			section = ""
			continue
		}
		key, value, ok := splitYAMLKey(trimmed)
		if !ok {
			continue
		}
		switch {
		case indent == 0:
			flush()
			section = key
			skipBlock, skipIndent = blockScalar(value), 0
		case indent == 2 && section != "":
			resolution = false
			nodes = append(nodes, lockNode{Key: key, Line: i + 1, Fields: map[string]string{}})
			skipBlock, skipIndent = blockScalar(value), 2
		case indent == 4 && len(nodes) > 0:
			nodes[len(nodes)-1].Fields[strings.ToLower(key)] = value
			resolution = key == "resolution" && value == ""
			if key == "resolution" && strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") {
				for _, field := range strings.Split(value[1:len(value)-1], ",") {
					k, v, ok := splitYAMLKey(strings.TrimSpace(field))
					if ok && k == "integrity" {
						nodes[len(nodes)-1].Fields["resolution.integrity"] = v
					}
				}
			}
			skipBlock, skipIndent = blockScalar(value), 4
		case indent == 6 && len(nodes) > 0 && resolution && key == "integrity":
			nodes[len(nodes)-1].Fields["resolution.integrity"] = value
		}
	}
	flush()
	return out
}

// blockScalar reports whether a YAML value introduces a block scalar (`|`,
// `|-`, `>2`, …), whose body must not be read as structure.
func blockScalar(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	if v[0] != '|' && v[0] != '>' {
		return false
	}
	rest := strings.TrimLeft(v[1:], " \t")
	f := strings.FieldsFunc(rest, func(r rune) bool { return r != '-' && r != '+' && !(r >= '0' && r <= '9') })
	return len(f) == 0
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

// lockIdentity splits a pnpm-lock.yaml `packages:`/`snapshots:` key into the npm
// package name and the exact version the key pins:
//
//	"pkg@1.0.0"                       -> "pkg", "1.0.0"
//	"@scope/pkg@1.0.0(peer@2.0.0)"    -> "@scope/pkg", "1.0.0"
//	"alias@npm:real@1.2.3"            -> "alias", "1.2.3" (alias of "real")
//	"@smush/sdk@link:packages/sdk"    -> not an identity (nothing is pinned)
//
// Keys that are not package references (importer paths such as `.` or
// `packages/preview`, settings keys, lifecycle fields) return ok == false
// (M1-R-005.3, M2-002).
func lockIdentity(key string) (name, version, aliasOf string, ok bool) {
	s := key
	if i := strings.IndexByte(s, '('); i > 0 {
		s = s[:i] // peer-dependency suffix
	}
	if i := strings.Index(s, "@npm:"); i > 0 {
		// Aliased dependency `alias@npm:real@1.2.3`.
		name, s = s[:i], s[i+len("@npm:"):]
		at := lastAtSep(s)
		if at <= 0 {
			return "", "", "", false
		}
		aliasOf, s = s[:at], s[at+1:]
		if !looksLikePackageName(aliasOf) {
			return "", "", "", false
		}
	} else {
		at := lastAtSep(s)
		if at <= 0 {
			return "", "", "", false // no version part: not a package reference
		}
		name, s = s[:at], s[at+1:]
	}
	if !looksLikePackageName(name) {
		return "", "", "", false
	}
	if !looksLikeVersion(s) {
		return "", "", "", false // link:/file:/tag: — the contents are not pinned
	}
	return name, s, aliasOf, true
}

// lastAtSep returns the index of the '@' that separates a package name from its
// version ("@scope/pkg@1.0.0" -> the second '@', "pkg@1.0.0" -> the first).
func lastAtSep(key string) int {
	if strings.HasPrefix(key, "@") {
		if i := strings.LastIndexByte(key, '@'); i > 0 {
			return i
		}
		return -1
	}
	return strings.IndexByte(key, '@')
}

// looksLikeVersion accepts npm semver-shaped versions only (digits up front,
// optional prerelease/build suffix), so that a `link:`/`file:`/`git`/tag spec
// can never pose as a pinned identity.
func looksLikeVersion(s string) bool {
	if s == "" || strings.ContainsAny(s, " \t@:/(){}") {
		return false
	}
	if strings.ContainsAny(s, "'\"`,[]") {
		return false
	}
	return s[0] >= '0' && s[0] <= '9'
}

// looksLikePackageName reports whether s is a plausible npm package name, so
// that unusual keys (paths, `true`, empty strings) never widen the allow-list.
func looksLikePackageName(s string) bool {
	if s == "" || s == "." || strings.Contains(s, "..") {
		return false
	}
	if strings.HasPrefix(s, "/") {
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

// lockPackageName returns the npm package name a lockfile key refers to, or
// ok == false when the key is not a package reference (used for the name-level
// allow-list of the dependency report).
func lockPackageName(key string) (string, bool) {
	name, _, _, ok := lockIdentity(key)
	if !ok {
		return "", false
	}
	return name, true
}

// packageNames is the set of npm package names listed in the lockfile's
// `packages:` and `snapshots:` sections (the name-level PKG-04 allow-list).
// Build-time authorization uses identities() instead: a name alone does not
// establish which package version was installed (M2-002).
func (l *pnpmLock) packageNames() map[string]bool {
	out := map[string]bool{}
	for _, n := range l.identityList() {
		out[n.name] = true
	}
	return out
}

// lockIdentityList is one parsed `packages:`/`snapshots:` entry.
type lockIdentityList struct {
	name      string
	version   string
	aliasOf   string // real package name when the key is an npm: alias
	integrity string // resolution.integrity, when the entry carries one
}

// identities returns every package identity the lockfile pins, from the two
// sections that describe resolved packages.
func (l *pnpmLock) identityList() []lockIdentityList {
	var out []lockIdentityList
	// `snapshots:` carries the resolved tree including peer suffixes; `packages:`
	// carries the resolutions with integrity. Both are consulted; either one is
	// enough to pin an identity (real lockfiles list link:/file: members only in
	// one of them).
	for _, section := range []string{"packages", "snapshots"} {
		for _, n := range l.Sections[section] {
			name, version, aliasOf, ok := lockIdentity(n.Key)
			if !ok {
				continue
			}
			out = append(out, lockIdentityList{
				name: name, version: version, aliasOf: aliasOf,
				integrity: n.Fields["resolution.integrity"],
			})
		}
	}
	return out
}

// identities indexes the pinned identities by name.
func (l *pnpmLock) identities() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, id := range l.identityList() {
		add := func(name string) {
			if name == "" {
				return
			}
			if out[name] == nil {
				out[name] = map[string]bool{}
			}
			out[name][id.version] = true
		}
		add(id.name)
		if id.aliasOf != "" {
			// `leftpad@npm:leftpad-lite@1.0.0`: the installed package.json names
			// itself leftpad-lite, so the target identity is pinned too.
			add(id.aliasOf)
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
