package pairing

// Matrix construction for the pairing QR symbol (AC-22): function patterns, the zigzag data
// placement, the eight data masks, format and version information, and the ISO 18004 penalty
// score used to pick a mask. Version selection, block plans and Reed-Solomon coding live in
// qrmatrix.go; the payload and route live in qr.go.

// qrGrid is a symbol under construction: function modules plus the reserved map.
type qrGrid struct {
	size     int
	dark     [][]bool
	reserved [][]bool
}

func qrNewGrid(size int) *qrGrid {
	g := &qrGrid{size: size, dark: make([][]bool, size), reserved: make([][]bool, size)}
	for i := range g.dark {
		g.dark[i] = make([]bool, size)
		g.reserved[i] = make([]bool, size)
	}
	return g
}

func (g *qrGrid) set(x, y int, dark bool) {
	g.dark[y][x] = dark
	g.reserved[y][x] = true
}

func (g *qrGrid) in(x, y int) bool { return x >= 0 && x < g.size && y >= 0 && y < g.size }

// drawFunctionPatterns draws finders, separators, timing patterns and reserves the format,
// version and alignment areas. Format and version bits are written after mask selection.
func (g *qrGrid) drawFunctionPatterns(version int) {
	size := g.size
	for _, c := range [][2]int{{3, 3}, {size - 4, 3}, {3, size - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := c[0]+dx, c[1]+dy
				if !g.in(x, y) {
					continue
				}
				d := abs(dx)
				if abs(dy) > d {
					d = abs(dy)
				}
				g.set(x, y, d != 2 && d != 4)
			}
		}
	}
	for i := 8; i < size-8; i++ {
		dark := i%2 == 0
		g.set(i, 6, dark)
		g.set(6, i, dark)
	}
	for _, c := range qrAlignmentCenters[version] {
		for _, r := range qrAlignmentCenters[version] {
			// The three finder corners swallow alignment patterns; the spec places none there.
			if (r == 6 && c == 6) || (r == 6 && c == size-7) || (r == size-7 && c == 6) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					g.set(c+dx, r+dy, abs(dx) == 2 || abs(dy) == 2 || (dx == 0 && dy == 0))
				}
			}
		}
	}
	// Reserve the format-information areas; the timing modules at (6, 8) and (8, 6)
	// are drawn above and are not part of the format layout.
	for i := 0; i <= 8; i++ {
		if i != 6 {
			g.set(8, i, false)
			g.set(i, 8, false)
		}
	}
	for i := 0; i < 8; i++ {
		g.set(size-1-i, 8, false)
		g.set(8, size-1-i, false)
	}
	g.set(8, size-8, true) // dark module
	if version >= 7 {
		for i := 0; i < 18; i++ {
			a, b := size-11+i%3, i/3
			g.set(b, a, false)
			g.set(a, b, false)
		}
	}
}

// placeData writes the codeword bits in the two-column zigzag order, skipping function
// modules; unused remainder bits stay light as the spec requires.
func (g *qrGrid) placeData(codewords []byte, size int) {
	bit := func(i int) bool {
		if i/8 >= len(codewords) {
			return false
		}
		return codewords[i/8]&(1<<uint(7-i%8)) != 0
	}
	i := 0
	up := true
	for col := size - 1; col > 0; col -= 2 {
		if col == 6 {
			col--
		}
		for row := 0; row < size; row++ {
			y := row
			if up {
				y = size - 1 - row
			}
			for c := 0; c < 2; c++ {
				x := col - c
				if g.reserved[y][x] {
					continue
				}
				g.dark[y][x] = bit(i)
				i++
			}
		}
		up = !up
	}
}

// qrMaskFuncs are the eight ISO 18004 data masks, evaluated on (row, column).
var qrMaskFuncs = [8]func(row, col int) bool{
	func(r, c int) bool { return (r+c)%2 == 0 },
	func(r, c int) bool { return r%2 == 0 },
	func(r, c int) bool { return c%3 == 0 },
	func(r, c int) bool { return (r+c)%3 == 0 },
	func(r, c int) bool { return (r/2+c/3)%2 == 0 },
	func(r, c int) bool { return r*c%2+r*c%3 == 0 },
	func(r, c int) bool { return (r*c%2+r*c%3)%2 == 0 },
	func(r, c int) bool { return ((r+c)%2+r*c%3)%2 == 0 },
}

// applyMask returns a copy of the grid with mask m XORed into the data modules only.
func (g *qrGrid) applyMask(m int) *qrGrid {
	out := qrNewGrid(g.size)
	fn := qrMaskFuncs[m]
	for y := 0; y < g.size; y++ {
		for x := 0; x < g.size; x++ {
			if g.reserved[y][x] {
				out.dark[y][x] = g.dark[y][x]
			} else {
				out.dark[y][x] = g.dark[y][x] != fn(y, x)
			}
			out.reserved[y][x] = true
		}
	}
	return out
}

// drawFormatBits writes the 15-bit format information (level M plus mask m) in both copies.
func (g *qrGrid) drawFormatBits(mask int) {
	// Level M is 00 in the two leading format bits; the five data bits are just the mask.
	bits := qrBCHFormat(mask&0x07) ^ qrFormatMask
	size := g.size
	for i := 0; i < 15; i++ {
		dark := bits&(1<<uint(i)) != 0
		switch {
		case i <= 5:
			g.set(8, i, dark)
		case i == 6:
			g.set(8, 7, dark)
		case i == 7:
			g.set(8, 8, dark)
		case i == 8:
			g.set(7, 8, dark)
		default:
			g.set(14-i, 8, dark)
		}
		if i < 8 {
			g.set(size-1-i, 8, dark)
		} else {
			g.set(8, size-15+i, dark)
		}
	}
	g.set(8, size-8, true)
}

// drawVersionBits writes the 18-bit version information of versions 7-40 in both copies.
func (g *qrGrid) drawVersionBits() {
	bits := qrBCHVersion(g.size2version())
	size := g.size
	for i := 0; i < 18; i++ {
		dark := bits&(1<<uint(i)) != 0
		a, b := size-11+i%3, i/3
		g.set(b, a, dark)
		g.set(a, b, dark)
	}
}

func (g *qrGrid) size2version() int { return (g.size - 17) / 4 }

// qrBCHFormat returns the 15-bit format information for five data bits (level M: 0xxxx).
func qrBCHFormat(data int) int {
	v := data << 10
	for i := 14; i >= 10; i-- {
		if v&(1<<uint(i)) != 0 {
			v ^= 0x537 << uint(i-10)
		}
	}
	return data<<10 | v
}

// qrBCHVersion returns the 18-bit version information of version v (7-40).
func qrBCHVersion(v int) int {
	rem := v
	for i := 0; i < 12; i++ {
		rem <<= 1
		if rem&0x1000 != 0 {
			rem ^= 0x1F25
		}
	}
	return v<<12 | rem&0xFFF
}

// qrPenalty scores a masked symbol with the four ISO 18004 rules (lower is better).
func qrPenalty(g *qrGrid) int {
	penalty := 0
	line := make([]bool, g.size)
	darkCount := 0
	for y := 0; y < g.size; y++ {
		for x := 0; x < g.size; x++ {
			line[x] = g.dark[y][x]
			if g.dark[y][x] {
				darkCount++
			}
		}
		penalty += qrLinePenalty(line)
	}
	for x := 0; x < g.size; x++ {
		for y := 0; y < g.size; y++ {
			line[y] = g.dark[y][x]
		}
		penalty += qrLinePenalty(line)
	}
	// Rule 2: 2x2 blocks of one colour.
	for y := 0; y+1 < g.size; y++ {
		for x := 0; x+1 < g.size; x++ {
			c := g.dark[y][x]
			if g.dark[y][x+1] == c && g.dark[y+1][x] == c && g.dark[y+1][x+1] == c {
				penalty += 3
			}
		}
	}
	// Rule 4: deviation from a 50% dark ratio, in 5% steps.
	total := g.size * g.size
	share := darkCount * 100 / total
	step := abs(share-50) / 5
	if step%2 != 0 {
		step++
	}
	penalty += step * 10
	return penalty
}

// qrLinePenalty applies rules 1 (runs) and 3 (finder-like patterns) to one row or column.
func qrLinePenalty(line []bool) int {
	penalty := 0
	run := 1
	for i := 1; i < len(line); i++ {
		if line[i] == line[i-1] {
			run++
			continue
		}
		if run >= 5 {
			penalty += 3 + (run - 5)
		}
		run = 1
	}
	if run >= 5 {
		penalty += 3 + (run - 5)
	}
	pattern := []bool{true, false, true, true, true, false, true}
	for i := 0; i+7 <= len(line); i++ {
		match := true
		for j := range pattern {
			if line[i+j] != pattern[j] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		before := i >= 4 && allLight(line[i-4:i])
		after := i+11 <= len(line) && allLight(line[i+7:i+11])
		if before || after {
			penalty += 40
		}
	}
	return penalty
}

func allLight(s []bool) bool {
	for _, v := range s {
		if v {
			return false
		}
	}
	return true
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
