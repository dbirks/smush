package snapshots

import (
	"bytes"
	"fmt"
	"strings"
)

// Diff limits (G-01).
const (
	// MaxDiffFileBytes is the largest file a unified diff text is produced for.
	MaxDiffFileBytes = 256 << 10
	// diffContext is the number of unchanged lines shown around each change.
	diffContext = 3
	// maxDiffCells caps the LCS table (lines(a) x lines(b)) so a pathological file cannot eat the
	// server's memory; the diff then reports the change without a text body.
	maxDiffCells = 8 << 20
)

// unifiedDiff renders a unified diff of two text files. It returns "" when either side is binary,
// when both sides are equal, or when the input is too large to diff safely.
func unifiedDiff(aName, bName string, a, b []byte) (string, error) {
	if isBinary(a) || isBinary(b) {
		return "", nil
	}
	if len(a) > MaxDiffFileBytes || len(b) > MaxDiffFileBytes {
		return "", nil
	}
	if bytes.Equal(a, b) {
		return "", nil
	}
	aLines, aFinal := splitLines(a)
	bLines, bFinal := splitLines(b)
	if int64(len(aLines))*int64(len(bLines)) > maxDiffCells {
		return "", nil
	}
	edits := buildEdits(aLines, bLines)
	groups := groupEdits(edits)
	if len(groups) == 0 {
		return "", nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n", aName)
	fmt.Fprintf(&out, "+++ %s\n", bName)
	for _, g := range groups {
		writeHunk(&out, edits, g, len(aLines), aFinal, len(bLines), bFinal)
	}
	return out.String(), nil
}

// edit is one output line of the diff.
type edit struct {
	kind byte // '=' context, '-' removed, '+' added
	text string
	aNo  int // 1-based line number in a (0 for added lines)
	bNo  int // 1-based line number in b (0 for removed lines)
}

// hunk is a contiguous range of edits to print.
type hunk struct {
	start, end int // indexes into the edits slice, end exclusive
	aStart     int // 1-based first line in a (0 when the hunk adds to an empty region)
	aCount     int
	bStart     int
	bCount     int
}

// buildEdits returns the edit script: common prefix and suffix are taken whole and the middle is the
// classic LCS dynamic program, which is simple, exact and fast enough for source files.
func buildEdits(a, b []string) []edit {
	n, m := len(a), len(b)
	p := 0
	for p < n && p < m && a[p] == b[p] {
		p++
	}
	s := 0
	for s < n-p && s < m-p && a[n-1-s] == b[m-1-s] {
		s++
	}
	edits := make([]edit, 0, p+s+n-p-s+m-p-s)
	for i := 0; i < p; i++ {
		edits = append(edits, edit{kind: '=', text: a[i], aNo: i + 1, bNo: i + 1})
	}
	mid := n - s
	midB := m - s
	if mid > p || midB > p {
		edits = append(edits, lcsEdits(a[p:mid], b[p:midB], p)...)
	}
	for i := 0; i < s; i++ {
		edits = append(edits, edit{kind: '=', text: a[mid+i], aNo: mid + i + 1, bNo: midB + i + 1})
	}
	return edits
}

// lcsEdits diffs a middle section whose lines are indexed from off in the original files.
func lcsEdits(a, b []string, off int) []edit {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		out := make([]edit, 0, n+m)
		for i := 0; i < n; i++ {
			out = append(out, edit{kind: '-', text: a[i], aNo: off + i + 1})
		}
		for j := 0; j < m; j++ {
			out = append(out, edit{kind: '+', text: b[j], bNo: off + j + 1})
		}
		return out
	}
	width := m + 1
	c := make([]int32, (n+1)*width)
	for i := n - 1; i >= 0; i-- {
		row := i * width
		next := row + width
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				c[row+j] = c[next+j+1] + 1
				continue
			}
			if c[next+j] >= c[row+j+1] {
				c[row+j] = c[next+j]
			} else {
				c[row+j] = c[row+j+1]
			}
		}
	}
	var out []edit
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			out = append(out, edit{kind: '=', text: a[i], aNo: off + i + 1, bNo: off + j + 1})
			i++
			j++
		case c[(i+1)*width+j] >= c[i*width+j+1]:
			out = append(out, edit{kind: '-', text: a[i], aNo: off + i + 1})
			i++
		default:
			out = append(out, edit{kind: '+', text: b[j], bNo: off + j + 1})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, edit{kind: '-', text: a[i], aNo: off + i + 1})
	}
	for ; j < m; j++ {
		out = append(out, edit{kind: '+', text: b[j], bNo: off + j + 1})
	}
	return out
}

// groupEdits selects hunks: runs of changes plus diffContext lines around them, merged when the gap
// between two runs fits inside the context.
func groupEdits(edits []edit) []hunk {
	var groups []hunk
	i := 0
	for i < len(edits) {
		if edits[i].kind == '=' {
			i++
			continue
		}
		start := i - diffContext
		if start < 0 {
			start = 0
		}
		for i < len(edits) && edits[i].kind != '=' {
			i++
		}
		end := i + diffContext
		if end > len(edits) {
			end = len(edits)
		}
		if len(groups) > 0 && start <= groups[len(groups)-1].end {
			last := &groups[len(groups)-1]
			if end > last.end {
				last.end = end
			}
			continue
		}
		groups = append(groups, hunk{start: start, end: end})
	}
	for gi := range groups {
		g := &groups[gi]
		g.aCount, g.bCount = 0, 0
		for _, e := range edits[g.start:g.end] {
			switch e.kind {
			case '=':
				g.aCount++
				g.bCount++
			case '-':
				g.aCount++
			case '+':
				g.bCount++
			}
		}
		g.aStart = hunkStart(edits, g, true)
		g.bStart = hunkStart(edits, g, false)
	}
	return groups
}

// hunkStart returns the first line number of the hunk on side a (wantA) or b. When the hunk only
// adds lines the convention is to report the line the insertion follows, or 0 at file start.
func hunkStart(edits []edit, g *hunk, wantA bool) int {
	for _, e := range edits[g.start:g.end] {
		if sideLine(e, wantA) {
			return lineNo(e, wantA)
		}
	}
	for i := g.start - 1; i >= 0; i-- {
		if sideLine(edits[i], wantA) {
			return lineNo(edits[i], wantA)
		}
	}
	return 0
}

// sideLine reports whether edit e carries a line number on the requested side.
func sideLine(e edit, wantA bool) bool {
	if wantA {
		return e.kind == '=' || e.kind == '-'
	}
	return e.kind == '=' || e.kind == '+'
}

func lineNo(e edit, wantA bool) int {
	if wantA {
		return e.aNo
	}
	return e.bNo
}

func writeHunk(out *strings.Builder, edits []edit, g hunk, nA int, aFinal bool, nB int, bFinal bool) {
	fmt.Fprintf(out, "@@ -%d,%d +%d,%d @@\n", g.aStart, g.aCount, g.bStart, g.bCount)
	for _, e := range edits[g.start:g.end] {
		out.WriteByte(diffMarker(e.kind))
		out.WriteString(e.text)
		out.WriteByte('\n')
		if e.kind == '-' && e.aNo == nA && !aFinal {
			out.WriteString("\\ No newline at end of file\n")
		}
		if e.kind == '+' && e.bNo == nB && !bFinal {
			out.WriteString("\\ No newline at end of file\n")
		}
	}
}

// splitLines splits file content into lines without their terminators and reports whether the file
// ended with a newline.
func splitLines(b []byte) (lines []string, finalNewline bool) {
	if len(b) == 0 {
		return nil, true
	}
	finalNewline = b[len(b)-1] == '\n'
	parts := bytes.Split(b, []byte{'\n'})
	if finalNewline {
		parts = parts[:len(parts)-1]
	}
	lines = make([]string, 0, len(parts))
	for _, p := range parts {
		lines = append(lines, string(p))
	}
	return lines, finalNewline
}

// isBinary reports whether content looks like a binary file (a NUL byte early on).
func isBinary(b []byte) bool {
	n := len(b)
	if n > 8192 {
		n = 8192
	}
	return bytes.IndexByte(b[:n], 0) >= 0
}

// diffMarker maps an edit kind to its unified-diff column character.
func diffMarker(kind byte) byte {
	switch kind {
	case '-':
		return '-'
	case '+':
		return '+'
	default:
		return ' '
	}
}
