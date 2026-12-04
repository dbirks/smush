// Check the WebAssembly ABI against the shipped binding, without dependencies.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strings"
)

func fail(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...); os.Exit(1) }

type reader struct {
	b []byte
	p int
}

func (r *reader) byte() byte {
	if r.p >= len(r.b) {
		fail("truncated wasm")
	}
	x := r.b[r.p]
	r.p++
	return x
}
func (r *reader) num() uint64 {
	x, n := binary.Uvarint(r.b[r.p:])
	if n <= 0 {
		fail("invalid wasm integer")
	}
	r.p += n
	return x
}
func (r *reader) signed() int64 {
	var x int64
	var shift uint
	for {
		b := r.byte()
		x |= int64(b&127) << shift
		shift += 7
		if b&128 == 0 {
			if shift < 64 && b&64 != 0 {
				x |= ^int64(0) << shift
			}
			return x
		}
		if shift >= 64 {
			fail("invalid signed integer")
		}
	}
}
func (r *reader) bytes(n uint64) []byte {
	if n > uint64(len(r.b)-r.p) {
		fail("truncated wasm")
	}
	b := r.b[r.p : r.p+int(n)]
	r.p += int(n)
	return b
}
func (r *reader) str() string { return string(r.bytes(r.num())) }
func val(b byte) string {
	switch b {
	case 0x7f:
		return "i32"
	case 0x7e:
		return "i64"
	case 0x7d:
		return "f32"
	case 0x7c:
		return "f64"
	case 0x7b:
		return "v128"
	case 0x70:
		return "funcref"
	case 0x6f:
		return "externref"
	}
	fail("unknown value type %x", b)
	return ""
}
func vec(r *reader) string {
	n := r.num()
	s := make([]string, 0, n)
	for i := uint64(0); i < n; i++ {
		s = append(s, val(r.byte()))
	}
	return strings.Join(s, ",")
}
func limits(r *reader) string {
	flags := r.num()
	if flags > 1 {
		fail("unsupported memory limits flags %d", flags)
	}
	min := r.num()
	max := "none"
	if flags == 1 {
		max = fmt.Sprint(r.num())
	}
	return fmt.Sprintf("min=%d max=%s", min, max)
}
func main() {
	if len(os.Args) < 3 || len(os.Args) > 4 {
		fail("usage: check-exports module.wasm exports.txt [--shipped|--record]")
	}
	mode := "target"
	if len(os.Args) == 4 {
		mode = os.Args[3]
	}
	if mode != "target" && mode != "--shipped" && mode != "--record" {
		fail("unknown mode")
	}
	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail("%v", err)
	}
	if len(b) < 8 || string(b[:8]) != "\x00asm\x01\x00\x00\x00" {
		fail("invalid wasm header")
	}
	r := reader{b: b, p: 8}
	var types, funcs, lines []string
	var memory string
	var stack int64 = -1
	var dataOffsets []int64
	seen := map[byte]bool{}
	for r.p < len(r.b) {
		id := r.byte()
		s := reader{b: r.bytes(r.num())}
		if id != 0 {
			if seen[id] {
				fail("duplicate section %d", id)
			}
			seen[id] = true
		}
		switch id {
		case 1:
			n := s.num()
			for i := uint64(0); i < n; i++ {
				if s.byte() != 0x60 {
					fail("unsupported type")
				}
				p := vec(&s)
				v := vec(&s)
				types = append(types, "("+p+")->("+v+")")
			}
		case 2:
			n := s.num()
			for i := uint64(0); i < n; i++ {
				mod, name := s.str(), s.str()
				kind := s.byte()
				if kind != 0 {
					fail("unexpected non-function import %s.%s", mod, name)
				}
				t := s.num()
				if t >= uint64(len(types)) {
					fail("invalid type index")
				}
				funcs = append(funcs, types[t])
				lines = append(lines, "import "+mod+"."+name+" "+types[t])
			}
		case 3:
			n := s.num()
			for i := uint64(0); i < n; i++ {
				t := s.num()
				if t >= uint64(len(types)) {
					fail("invalid type index")
				}
				funcs = append(funcs, types[t])
			}
		case 5:
			if s.num() != 1 {
				fail("expected one memory")
			}
			memory = limits(&s)
		case 6:
			n := s.num()
			for i := uint64(0); i < n; i++ {
				typ, mut := s.byte(), s.byte()
				op := s.byte()
				if op != 0x41 && op != 0x42 {
					fail("unsupported global initializer")
				}
				v := s.signed()
				if s.byte() != 0x0b {
					fail("invalid global initializer")
				}
				if i == 0 {
					if typ != 0x7f || mut != 1 || op != 0x41 {
						fail("invalid stack pointer global")
					}
					stack = v
				}
			}
		case 7:
			n := s.num()
			for i := uint64(0); i < n; i++ {
				name := s.str()
				kind := s.byte()
				idx := s.num()
				switch kind {
				case 0:
					if idx >= uint64(len(funcs)) {
						fail("invalid function index")
					}
					lines = append(lines, "export "+name+" "+funcs[idx])
				case 2:
					if name != "memory" || idx != 0 {
						fail("unexpected memory export")
					}
					lines = append(lines, "export memory")
				default:
					fail("unexpected export kind %d", kind)
				}
			}
		case 11:
			n := s.num()
			for i := uint64(0); i < n; i++ {
				flags := s.num()
				if flags == 2 {
					if s.num() != 0 {
						fail("unexpected data memory")
					}
				}
				if flags == 0 || flags == 2 {
					if s.byte() != 0x41 {
						fail("unsupported data offset")
					}
					off := s.signed()
					if s.byte() != 0x0b {
						fail("invalid data offset")
					}
					dataOffsets = append(dataOffsets, off)
				} else if flags != 1 {
					fail("unsupported data segment")
				}
				s.bytes(s.num())
			}
		default:
			continue
		}
		if s.p != len(s.b) {
			fail("trailing section %d bytes", id)
		}
	}
	if memory == "" || stack < 0 {
		fail("missing memory or stack pointer")
	}
	lines = append(lines, "memory "+memory, fmt.Sprintf("stack %d", stack))
	sort.Strings(lines)
	actual := strings.Join(lines, "\n") + "\n"
	expected, err := os.ReadFile(os.Args[2])
	if mode == "--record" {
		fmt.Print(actual)
		fmt.Fprintf(os.Stderr, "shipped memory %s stack=%d data=%v\n", memory, stack, dataOffsets)
		return
	}
	if err != nil {
		fail("%v", err)
	}
	if mode == "target" {
		expected = []byte(strings.ReplaceAll(string(expected), "memory min=3 max=none\n", "memory min=20 max=none\n"))
		expected = []byte(strings.ReplaceAll(string(expected), "stack 165408\n", "stack 1048576\n"))
	}
	if actual != string(expected) {
		fail("ABI mismatch\nactual:\n%s", actual)
	}
	if mode == "--shipped" {
		if memory != "min=3 max=none" || stack != 165408 {
			fail("shipped memory geometry mismatch: %s stack=%d", memory, stack)
		}
	} else {
		if memory != "min=20 max=none" || stack != 1048576 {
			fail("target memory geometry mismatch: %s stack=%d", memory, stack)
		}
		if len(dataOffsets) == 0 {
			fail("missing active data segments")
		}
		for _, off := range dataOffsets {
			if off < stack {
				fail("data at %d precedes stack end %d", off, stack)
			}
		}
	}
	fmt.Printf("ABI OK: %d manifest entries; memory %s stack=%d\n", len(lines), memory, stack)
}
