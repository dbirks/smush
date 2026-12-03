package sdkkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

var depSections = map[string]bool{
	"dependencies":         true,
	"devDependencies":      true,
	"peerDependencies":     true,
	"optionalDependencies": true,
}

// rewritePackageJSON updates only @smush/* dependencies in package.json to
// `file:./vendor/smush-sdk/<file>`, leaving all other dependencies, keys,
// and ordering intact.
func rewritePackageJSON(data []byte, byName map[string]PackageEntry) (out []byte, rewritten []string, err error) {
	nd, err := decodeJSONTree(data)
	if err != nil {
		return nil, nil, err
	}
	if nd.kind != 'o' {
		return nil, nil, httpx.Errorf(httpx.CodeInvalidArgument, "package.json must contain a JSON object")
	}
	for i := range nd.obj {
		m := &nd.obj[i]
		if !depSections[m.key] || m.val.kind != 'o' {
			continue
		}
		for j := range m.val.obj {
			d := &m.val.obj[j]
			if !strings.HasPrefix(d.key, "@smush/") {
				continue
			}
			pkg, ok := byName[d.key]
			if !ok {
				return nil, nil, httpx.Errorf(httpx.CodeNotFound, "package %s is not present in the SDK kit", d.key)
			}
			if d.val.kind != 'v' || d.val.num {
				return nil, nil, httpx.Errorf(httpx.CodeInvalidArgument, "dependency %s in package.json must be a string", d.key)
			}
			d.val.tok = "file:./vendor/smush-sdk/" + pkg.File
			rewritten = append(rewritten, fmt.Sprintf("%s=%s", d.key, d.val.tok))
		}
	}
	var b bytes.Buffer
	nd.encode(&b, "", "  ")
	b.WriteByte('\n')
	return b.Bytes(), rewritten, nil
}

type jsonNode struct {
	kind byte // 'v' scalar, 'o' object, 'a' array
	tok  string
	num  bool
	obj  []jsonMember
	arr  []jsonNode
}

type jsonMember struct {
	key string
	val jsonNode
}

func decodeJSONTree(data []byte) (jsonNode, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: %v", err)
	}
	n, err := decodeJSONNode(dec, tok)
	if err != nil {
		return jsonNode{}, err
	}
	if dec.More() {
		return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: trailing data")
	}
	return n, nil
}

func decodeJSONNode(dec *json.Decoder, tok json.Token) (jsonNode, error) {
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			var members []jsonMember
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: %v", err)
				}
				key, ok := kt.(string)
				if !ok {
					return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: object key must be a string")
				}
				vt, err := dec.Token()
				if err != nil {
					return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: %v", err)
				}
				val, err := decodeJSONNode(dec, vt)
				if err != nil {
					return jsonNode{}, err
				}
				members = append(members, jsonMember{key: key, val: val})
			}
			if _, err := dec.Token(); err != nil {
				return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: %v", err)
			}
			return jsonNode{kind: 'o', obj: members}, nil
		case '[':
			var items []jsonNode
			for dec.More() {
				it, err := dec.Token()
				if err != nil {
					return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: %v", err)
				}
				val, err := decodeJSONNode(dec, it)
				if err != nil {
					return jsonNode{}, err
				}
				items = append(items, val)
			}
			if _, err := dec.Token(); err != nil {
				return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: %v", err)
			}
			return jsonNode{kind: 'a', arr: items}, nil
		}
		return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: unexpected token %v", t)
	case string:
		return jsonNode{kind: 'v', tok: t}, nil
	case json.Number:
		return jsonNode{kind: 'v', tok: t.String(), num: true}, nil
	case bool:
		return jsonNode{kind: 'v', tok: strconv.FormatBool(t), num: true}, nil
	case nil:
		return jsonNode{kind: 'v', tok: "null", num: true}, nil
	}
	return jsonNode{}, httpx.Errorf(httpx.CodeInvalidArgument, "parse package.json: unsupported token")
}

func (n jsonNode) encode(b *bytes.Buffer, indent, step string) {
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
