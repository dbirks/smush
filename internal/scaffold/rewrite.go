package scaffold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

// RewriteToml replaces the top-level id/name string keys of a smush.toml
// template, preserving comments, ordering and everything else byte for byte.
func RewriteToml(data []byte, id, name string) ([]byte, error) {
	if err := ValidateAppID(id); err != nil {
		return nil, err
	}
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	set := map[string]string{"id": id, "name": name}
	found := map[string]bool{}
	nl := ""
	if bytes.HasSuffix(data, []byte("\n")) {
		nl = "\n"
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	var cr bool
	for i, l := range lines {
		if strings.HasSuffix(l, "\r") {
			cr = true
			lines[i] = strings.TrimSuffix(l, "\r")
		}
	}
	inTable := false
	for i, l := range lines {
		trimmed := strings.TrimSpace(l)
		if !inTable {
			if strings.HasPrefix(trimmed, "[") {
				inTable = true
				continue
			}
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
		} else {
			continue
		}
		for key, val := range set {
			re := tomlKeyRe[key]
			if !re.MatchString(l) {
				continue
			}
			if found[key] {
				return nil, invalidTemplate("smush.toml has a duplicate top-level %q key", key)
			}
			lines[i] = fmt.Sprintf("%s = %s", key, tomlQuote(val))
			if j := commentIndex(l); j >= 0 {
				lines[i] += l[j:]
			}
			found[key] = true
			break
		}
	}
	for _, key := range []string{"id", "name"} {
		if !found[key] {
			return nil, invalidTemplate("template smush.toml is missing the top-level %q key", key)
		}
	}
	out := strings.Join(lines, "\n")
	if cr {
		out = strings.ReplaceAll(out, "\n", "\r\n")
		nl = "\r\n"
	}
	if nl != "" {
		out += nl
	}
	return []byte(out), nil
}

var tomlKeyRe = map[string]*regexp.Regexp{
	"id":   regexp.MustCompile(`^id[ \t]*=[ \t]*`),
	"name": regexp.MustCompile(`^name[ \t]*=[ \t]*`),
}

// commentIndex returns the offset of a trailing ` #` comment outside quotes, or -1.
func commentIndex(line string) int {
	inString := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case '"', '\'':
			if i == 0 || line[i-1] != '\\' {
				inString = !inString
			}
		case '#':
			if !inString && i > 0 && (line[i-1] == ' ' || line[i-1] == '\t') {
				for i > 0 && (line[i-1] == ' ' || line[i-1] == '\t') {
					i--
				}
				return i
			}
		}
	}
	return -1
}

func invalidTemplate(format string, args ...any) error {
	return &httpx.Problem{Code: httpx.CodeInvalidArgument, Message: fmt.Sprintf(format, args...),
		Details: map[string]any{"file": "smush.toml"}}
}

func tomlQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(strconv.QuoteRune(r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// depTables are the package.json fields whose "workspace:*" specs get replaced.
var depTables = map[string]bool{
	"dependencies": true, "devDependencies": true, "peerDependencies": true, "optionalDependencies": true,
}

// StandaloneVitestVersion is the exact vitest version injected into a
// standalone project whose template test script runs vitest (AC-25). Outside
// the monorepo nothing supplies vitest, so the starter must declare it itself.
// It must equal devDependencies.vitest in the repo root package.json —
// TestStandaloneVitestVersionMatchesRootPackageJSON enforces that; exact
// semver only, no ranges.
const StandaloneVitestVersion = "5.1.2"

// vitestWordRe matches a bare `vitest` command word in a script body, so
// "vitest run", "vitest --coverage" and "tsc -p . && vitest run" count, while
// "vitest-config" or "my-vitest" do not.
var vitestWordRe = regexp.MustCompile(`(?:^|[^0-9A-Za-z_.-])vitest(?:$|[^0-9A-Za-z_.-])`)

// RewritePackageJSON sets the package name and replaces workspace:* specs with
// file: placeholders pointing at the SDK kit (smush sdk install --project DIR
// drops the tarballs into vendor/smush-sdk/). A template whose test script runs
// vitest also gets an exact vitest devDependency, because a standalone project
// inherits nothing from the monorepo root (AC-25). Key order and 2-space
// formatting are preserved; the result is canonical npm JSON.
func RewritePackageJSON(data []byte, pkgName string) (out []byte, replaced []string, err error) {
	nd, err := decodeJSON(data)
	if err != nil {
		return nil, nil, err
	}
	if nd.kind != 'o' {
		return nil, nil, invalidPkg("package.json must contain an object")
	}
	for i := range nd.obj {
		m := &nd.obj[i]
		switch {
		case m.key == "name" && pkgName != "" && m.val.kind == 'v':
			m.val.tok = pkgName
		case depTables[m.key] && m.val.kind == 'o':
			for j := range m.val.obj {
				d := &m.val.obj[j]
				if d.val.kind == 'v' && d.val.tok == "workspace:*" {
					d.val.tok = sdkPlaceholder(d.key)
					replaced = append(replaced, d.key)
				}
			}
		}
	}
	injectVitestDevDep(&nd)
	var b bytes.Buffer
	nd.encode(&b, "", "  ")
	b.WriteByte('\n')
	return b.Bytes(), replaced, nil
}

// injectVitestDevDep adds an exact-version `vitest` devDependency to a
// standalone project that runs vitest from its `test` script but does not
// declare vitest anywhere. It never touches an existing declaration and never
// rewrites the script, so in-monorepo templates (which inherit vitest from the
// workspace root) keep working; the templates themselves stay untouched so the
// workspace lockfile does not change.
func injectVitestDevDep(nd *node) bool {
	if !testScriptRunsVitest(nd) || declaresDep(nd, "vitest") {
		return false
	}
	vitest := member{key: "vitest", val: node{kind: 'v', tok: StandaloneVitestVersion}}
	for i := range nd.obj {
		if nd.obj[i].key != "devDependencies" {
			continue
		}
		if nd.obj[i].val.kind != 'o' {
			return false // not an object we may extend; leave the manifest alone
		}
		dev := nd.obj[i].val
		dev.obj = append(dev.obj, vitest)
		nd.obj[i].val = dev
		return true
	}
	nd.obj = append(nd.obj, member{key: "devDependencies", val: node{kind: 'o', obj: []member{vitest}}})
	return true
}

// testScriptRunsVitest reports whether any `scripts.test` command invokes vitest.
func testScriptRunsVitest(nd *node) bool {
	for i := range nd.obj {
		if nd.obj[i].key != "scripts" || nd.obj[i].val.kind != 'o' {
			continue
		}
		for _, s := range nd.obj[i].val.obj {
			if s.key == "test" && s.val.kind == 'v' && !s.val.num && vitestWordRe.MatchString(s.val.tok) {
				return true
			}
		}
	}
	return false
}

// declaresDep reports whether the package already pins name in any dependency
// table (an existing spec is the author's business, we never overwrite it).
func declaresDep(nd *node, name string) bool {
	for i := range nd.obj {
		if !depTables[nd.obj[i].key] || nd.obj[i].val.kind != 'o' {
			continue
		}
		for _, d := range nd.obj[i].val.obj {
			if d.key == name {
				return true
			}
		}
	}
	return false
}

func sdkPlaceholder(dep string) string {
	flat := strings.ReplaceAll(strings.TrimPrefix(dep, "@"), "/", "-")
	return "file:./vendor/smush-sdk/" + flat + ".tgz"
}

func invalidPkg(format string, args ...any) error {
	return &httpx.Problem{Code: httpx.CodeInvalidArgument, Message: fmt.Sprintf(format, args...),
		Details: map[string]any{"file": "package.json"}}
}

// node is a minimal order-preserving JSON tree; numbers are kept as text.
type node struct {
	kind byte // 'v' scalar, 'o' object, 'a' array
	tok  string
	num  bool // scalar was a number/bool/null literal (not quoted)
	obj  []member
	arr  []node
}

type member struct {
	key string
	val node
}

func decodeJSON(data []byte) (node, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return node{}, invalidPkg("parse package.json: %v", err)
	}
	n, err := decodeNode(dec, tok)
	if err != nil {
		return node{}, err
	}
	if dec.More() {
		return node{}, invalidPkg("parse package.json: trailing data")
	}
	return n, nil
}

func decodeNode(dec *json.Decoder, tok json.Token) (node, error) {
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			var members []member
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return node{}, invalidPkg("parse package.json: %v", err)
				}
				key, ok := kt.(string)
				if !ok {
					return node{}, invalidPkg("parse package.json: object key must be a string")
				}
				vt, err := dec.Token()
				if err != nil {
					return node{}, invalidPkg("parse package.json: %v", err)
				}
				val, err := decodeNode(dec, vt)
				if err != nil {
					return node{}, err
				}
				members = append(members, member{key: key, val: val})
			}
			if _, err := dec.Token(); err != nil { // consume '}'
				return node{}, invalidPkg("parse package.json: %v", err)
			}
			return node{kind: 'o', obj: members}, nil
		case '[':
			var items []node
			for dec.More() {
				it, err := dec.Token()
				if err != nil {
					return node{}, invalidPkg("parse package.json: %v", err)
				}
				val, err := decodeNode(dec, it)
				if err != nil {
					return node{}, err
				}
				items = append(items, val)
			}
			if _, err := dec.Token(); err != nil {
				return node{}, invalidPkg("parse package.json: %v", err)
			}
			return node{kind: 'a', arr: items}, nil
		}
		return node{}, invalidPkg("parse package.json: unexpected %v", t)
	case string:
		return node{kind: 'v', tok: t}, nil
	case json.Number:
		return node{kind: 'v', tok: t.String(), num: true}, nil
	case bool:
		return node{kind: 'v', tok: strconv.FormatBool(t), num: true}, nil
	case nil:
		return node{kind: 'v', tok: "null", num: true}, nil
	}
	return node{}, invalidPkg("parse package.json: unsupported token")
}

func (n node) encode(b *bytes.Buffer, indent, step string) {
	switch n.kind {
	case 'v':
		if n.num {
			b.WriteString(n.tok)
			return
		}
		b.WriteString(strconv.Quote(n.tok))
	case 'o':
		if len(n.obj) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		inner := indent + step
		for i, m := range n.obj {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(inner)
			b.WriteString(strconv.Quote(m.key))
			b.WriteString(": ")
			m.val.encode(b, inner, step)
		}
		b.WriteString("\n" + indent + "}")
	case 'a':
		if len(n.arr) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteString("[\n")
		inner := indent + step
		for i, it := range n.arr {
			if i > 0 {
				b.WriteString(",\n")
			}
			b.WriteString(inner)
			it.encode(b, inner, step)
		}
		b.WriteString("\n" + indent + "]")
	}
}
