// Check the final WebAssembly module's exported names and kinds without dependencies.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strings"
)

func fail(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...); os.Exit(1) }
func number(b []byte, pos *int) uint64 {
	if *pos >= len(b) {
		fail("truncated wasm")
	}
	n, size := binary.Uvarint(b[*pos:])
	if size <= 0 {
		fail("invalid wasm integer")
	}
	*pos += size
	return n
}
func main() {
	if len(os.Args) != 3 {
		fail("usage: check-exports module.wasm exports.txt")
	}
	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail("%v", err)
	}
	if len(b) < 8 || string(b[:8]) != "\x00asm\x01\x00\x00\x00" {
		fail("invalid wasm header")
	}
	var names []string
	found := false
	for p := 8; p < len(b); {
		id := b[p]
		p++
		size := number(b, &p)
		if size > uint64(len(b)-p) {
			fail("truncated wasm section")
		}
		end := p + int(size)
		if id == 7 {
			if found {
				fail("duplicate export section")
			}
			found = true
			section := b[p:end]
			q := 0
			count := number(section, &q)
			for i := uint64(0); i < count; i++ {
				n := number(section, &q)
				if n > uint64(len(section)-q) {
					fail("truncated export name")
				}
				name := string(section[q : q+int(n)])
				q += int(n)
				if q >= len(section) {
					fail("truncated export kind")
				}
				kind := section[q]
				q++
				if (name == "memory" && kind != 2) || (name != "memory" && kind != 0) {
					fail("unexpected export kind: %s (%d)", name, kind)
				}
				_ = number(section, &q)
				names = append(names, name)
			}
			if q != len(section) {
				fail("trailing export section bytes")
			}
		}
		p = end
	}
	expected, err := os.ReadFile(os.Args[2])
	if err != nil {
		fail("%v", err)
	}
	sort.Strings(names)
	if !found || strings.Join(names, "\n")+"\n" != string(expected) {
		fail("export ABI mismatch\nactual:\n%s", strings.Join(names, "\n"))
	}
	fmt.Printf("ABI OK: %d exports including memory\n", len(names))
}
