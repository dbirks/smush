package pairing

// QR encoder for the pairing payload (AC-22): byte mode only, error correction level M,
// versions 1-10, with ISO 18004 mask selection. Written against the public specification
// (ISO/IEC 18004:2015 sections 5-9) instead of a dependency, so the server gains no
// third-party module. rsc.io/qr v0.2.0 (BSD-3) was used out-of-tree as a cross-check oracle
// while authoring qr_test.go; it is not a requirement of this module. Matrix construction,
// masking and penalty scoring are in qrsymbol.go, the payload and route in qr.go.

import (
	"errors"
	"fmt"
)

const (
	qrMinVersion = 1
	qrMaxVersion = 10

	// modeByte is the ISO 18004 byte-mode indicator (0100).
	qrModeByte = 0x4

	// qrPadByte1/2 alternate in the tail of the data codeword stream.
	qrPadByte1 = 0xEC
	qrPadByte2 = 0x11

	// qrFormatMask is XORed into the 15-bit format information.
	qrFormatMask = 0x5412
)

// errQRTooLong reports a payload that does not fit version 10 at level M.
var errQRTooLong = errors.New("pairing: payload too long for QR versions 1-10 at ECC level M")

// qrBlockPlan is the level-M block structure of one version: error correction codewords
// per block plus the two block groups (group 2 is the zero-count case for most versions).
type qrBlockPlan struct {
	ecPerBlock  int
	group1Count int
	group1Data  int // data codewords per block in group 1
	group2Count int
	group2Data  int // data codewords per block in group 2
}

// dataWords is the number of data codewords in the version.
func (p qrBlockPlan) dataWords() int {
	return p.group1Count*p.group1Data + p.group2Count*p.group2Data
}

// totalWords is data plus error correction codewords.
func (p qrBlockPlan) totalWords() int {
	return p.dataWords() + (p.group1Count+p.group2Count)*p.ecPerBlock
}

// qrPlansM holds the ISO 18004 level-M block plans for versions 1..10 (index 0 unused).
var qrPlansM = [qrMaxVersion + 1]qrBlockPlan{
	{},
	{ecPerBlock: 10, group1Count: 1, group1Data: 16},                                 // v1: 1 x (26,16,10)
	{ecPerBlock: 16, group1Count: 1, group1Data: 28},                                 // v2: 1 x (44,28,16)
	{ecPerBlock: 26, group1Count: 1, group1Data: 44},                                 // v3: 1 x (70,44,26)
	{ecPerBlock: 18, group1Count: 2, group1Data: 32},                                 // v4: 2 x (50,32,18)
	{ecPerBlock: 24, group1Count: 2, group1Data: 43},                                 // v5: 2 x (67,43,24)
	{ecPerBlock: 16, group1Count: 4, group1Data: 27},                                 // v6: 4 x (43,27,16)
	{ecPerBlock: 18, group1Count: 4, group1Data: 31},                                 // v7: 4 x (49,31,18)
	{ecPerBlock: 22, group1Count: 2, group1Data: 38, group2Count: 2, group2Data: 39}, // v8: 2 x (60,38,22) + 2 x (61,39,22)
	{ecPerBlock: 22, group1Count: 3, group1Data: 36, group2Count: 2, group2Data: 37}, // v9: 3 x (58,36,22) + 2 x (59,37,22)
	{ecPerBlock: 26, group1Count: 4, group1Data: 43, group2Count: 1, group2Data: 44}, // v10: 4 x (69,43,26) + 1 x (70,44,26)
}

// qrAlignmentCenters are the alignment-pattern coordinates per version (index = version).
var qrAlignmentCenters = [qrMaxVersion + 1][]int{
	{},
	{},
	{6, 18},
	{6, 22},
	{6, 26},
	{6, 30},
	{6, 34},
	{6, 22, 38},
	{6, 24, 42},
	{6, 26, 46},
	{6, 28, 50},
}

// qrSymbol is an encoded QR matrix.
type qrSymbol struct {
	Version int
	Size    int // modules per side, excluding the quiet zone
	Mask    int // applied data mask (0-7)
	Dark    [][]bool
}

// charCountBits is the width of the character-count field in byte mode.
func qrCharCountBits(version int) int {
	if version >= 10 {
		return 16
	}
	return 8
}

// qrCapacity returns the maximum byte-mode payload length for version at level M.
func qrCapacity(version int) int {
	bits := qrPlansM[version].dataWords() * 8
	bits -= 4 + qrCharCountBits(version)
	return bits / 8
}

// qrChooseVersion returns the smallest version 1-10 that fits n byte-mode characters.
func qrChooseVersion(n int) (int, error) {
	for v := qrMinVersion; v <= qrMaxVersion; v++ {
		if n <= qrCapacity(v) {
			return v, nil
		}
	}
	return 0, errQRTooLong
}

// qrEncode encodes payload as a byte-mode, level-M QR symbol and picks the data mask with
// the lowest ISO 18004 penalty. forcedMask (0-7) selects a mask directly, for tests.
func qrEncode(payload string, forcedMask int) (*qrSymbol, error) {
	if len(payload) == 0 {
		return nil, errors.New("pairing: empty QR payload")
	}
	version, err := qrChooseVersion(len(payload))
	if err != nil {
		return nil, err
	}
	return qrEncodeVersion([]byte(payload), version, forcedMask)
}

// qrEncodeVersion encodes data into a specific version.
func qrEncodeVersion(data []byte, version, forcedMask int) (*qrSymbol, error) {
	if version < qrMinVersion || version > qrMaxVersion {
		return nil, fmt.Errorf("pairing: QR version %d out of range %d-%d", version, qrMinVersion, qrMaxVersion)
	}
	plan := qrPlansM[version]
	capacity := plan.dataWords()
	need := 4 + qrCharCountBits(version) + 8*len(data)
	if need > capacity*8 {
		return nil, fmt.Errorf("pairing: %d bytes do not fit QR version %d at level M", len(data), version)
	}

	bits := qrBitStream(data, version, capacity)
	blocks := qrSplitBlocks(bits, plan)
	codewords := qrInterleave(blocks, plan)

	size := 17 + 4*version
	grid := qrNewGrid(size)
	grid.drawFunctionPatterns(version)
	grid.placeData(codewords, size)

	best, bestPenalty := -1, -1
	for mask := 0; mask <= 7; mask++ {
		if forcedMask >= 0 && mask != forcedMask {
			continue
		}
		candidate := grid.applyMask(mask)
		candidate.drawFormatBits(mask)
		if version >= 7 {
			candidate.drawVersionBits()
		}
		p := qrPenalty(candidate)
		if best < 0 || p < bestPenalty {
			best, bestPenalty = mask, p
		}
	}
	if best < 0 {
		return nil, fmt.Errorf("pairing: invalid QR mask %d", forcedMask)
	}
	final := grid.applyMask(best)
	final.drawFormatBits(best)
	if version >= 7 {
		final.drawVersionBits()
	}
	return &qrSymbol{Version: version, Size: size, Mask: best, Dark: final.dark}, nil
}

// qrBitStream builds the padded data-codeword bit stream (mode, count, payload, terminator, pad).
func qrBitStream(data []byte, version, capacity int) []bool {
	bits := make([]bool, 0, capacity*8)
	appendBits := func(value, width int) {
		for i := width - 1; i >= 0; i-- {
			bits = append(bits, value&(1<<uint(i)) != 0)
		}
	}
	appendBits(qrModeByte, 4)
	appendBits(len(data), qrCharCountBits(version))
	for _, b := range data {
		appendBits(int(b), 8)
	}
	// Terminator: up to four zero bits, then zero-fill to a byte boundary.
	term := 4
	if cap := capacity*8 - len(bits); cap < term {
		term = cap
	}
	appendBits(0, term)
	for len(bits)%8 != 0 {
		appendBits(0, 1)
	}
	for i := 0; len(bits) < capacity*8; i++ {
		if i%2 == 0 {
			appendBits(qrPadByte1, 8)
		} else {
			appendBits(qrPadByte2, 8)
		}
	}
	return bits
}

// qrSplitBlocks splits the data codeword stream into the version's blocks and computes
// the Reed-Solomon error correction codewords of each block.
func qrSplitBlocks(bits []bool, plan qrBlockPlan) [][]byte {
	data := make([]byte, len(bits)/8)
	for i := range data {
		var b byte
		for j := 0; j < 8; j++ {
			if bits[i*8+j] {
				b |= 1 << uint(7-j)
			}
		}
		data[i] = b
	}
	sizes := make([]int, 0, plan.group1Count+plan.group2Count)
	for i := 0; i < plan.group1Count; i++ {
		sizes = append(sizes, plan.group1Data)
	}
	for i := 0; i < plan.group2Count; i++ {
		sizes = append(sizes, plan.group2Data)
	}
	blocks := make([][]byte, len(sizes))
	pos := 0
	for i, n := range sizes {
		blocks[i] = append(append(make([]byte, 0, n+plan.ecPerBlock), data[pos:pos+n]...), qrECC(data[pos:pos+n], plan.ecPerBlock)...)
		pos += n
	}
	return blocks
}

// GF(256) arithmetic for the QR field polynomial x^8+x^4+x^3+x^2+1 (0x11D).
var (
	qrGFExp [512]byte
	qrGFLog [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		qrGFExp[i] = byte(x)
		qrGFLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for i := 255; i < len(qrGFExp); i++ {
		qrGFExp[i] = qrGFExp[i-255]
	}
}

// qrGFMul multiplies in GF(256).
func qrGFMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return qrGFExp[int(qrGFLog[a])+int(qrGFLog[b])]
}

// qrGFGen returns the monic generator polynomial of degree deg as coefficients in
// descending powers (gen[0] == 1), i.e. the product of (x - alpha^i) for i in [0, deg).
func qrGFGen(deg int) []byte {
	gen := []byte{1}
	for i := 0; i < deg; i++ {
		next := make([]byte, len(gen)+1)
		for j, c := range gen {
			next[j] ^= c
			next[j+1] ^= qrGFMul(c, qrGFExp[i])
		}
		gen = next
	}
	return gen
}

// qrECC returns the deg Reed-Solomon error correction codewords of data.
func qrECC(data []byte, deg int) []byte {
	gen := qrGFGen(deg)
	rem := make([]byte, deg)
	for _, d := range data {
		factor := d ^ rem[0]
		copy(rem, rem[1:])
		rem[deg-1] = 0
		if factor == 0 {
			continue
		}
		for i := 0; i < deg; i++ {
			rem[i] ^= qrGFMul(gen[i+1], factor)
		}
	}
	return rem
}

// qrInterleave concatenates the block codewords in the order the symbol stores them:
// data codewords column-wise across blocks, then error correction codewords.
func qrInterleave(blocks [][]byte, plan qrBlockPlan) []byte {
	dataLen := func(i int) int {
		if i < plan.group1Count {
			return plan.group1Data
		}
		return plan.group2Data
	}
	out := make([]byte, 0, plan.totalWords())
	maxData := plan.group1Data
	if plan.group2Data > maxData && plan.group2Count > 0 {
		maxData = plan.group2Data
	}
	for i := 0; i < maxData; i++ {
		for b := range blocks {
			if i < dataLen(b) {
				out = append(out, blocks[b][i])
			}
		}
	}
	for i := 0; i < plan.ecPerBlock; i++ {
		for b := range blocks {
			out = append(out, blocks[b][dataLen(b)+i])
		}
	}
	return out
}
