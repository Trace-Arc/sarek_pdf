package jbig2

import "encoding/binary"

// bitReader reads a segment's Huffman-coded data most significant bit
// first.
type bitReader struct {
	b   []byte
	pos int // in bits
}

func (r *bitReader) bit() (uint64, error) {
	if r.pos >= 8*len(r.b) {
		return 0, errFormat
	}
	v := uint64(r.b[r.pos>>3]>>(7-uint(r.pos&7))) & 1
	r.pos++
	return v, nil
}

// bits reads n bits, n at most 32.
func (r *bitReader) bits(n int) (uint64, error) {
	if r.pos+n > 8*len(r.b) {
		return 0, errFormat
	}
	var v uint64
	for ; n > 0 && r.pos&7 != 0; n-- {
		b, _ := r.bit()
		v = v<<1 | b
	}
	for ; n >= 8; n -= 8 {
		v = v<<8 | uint64(r.b[r.pos>>3])
		r.pos += 8
	}
	for ; n > 0; n-- {
		b, _ := r.bit()
		v = v<<1 | b
	}
	return v, nil
}

// align skips the bits left in the byte being read.
func (r *bitReader) align() { r.pos = (r.pos + 7) &^ 7 }

// offset is the byte the reader is at, after align.
func (r *bitReader) offset() int { return r.pos >> 3 }

// skip moves past n whole bytes from a byte boundary.
func (r *bitReader) skip(n int) error {
	if n < 0 || n > len(r.b)-r.pos>>3 {
		return errFormat
	}
	r.pos += 8 * n
	return nil
}

// Kinds of Huffman table line (B.2).
const (
	lineNormal = iota
	lineLower  // values below the table's range, counted down
	lineOOB    // the out-of-band value
)

// huffLine is one table line: its prefix length, the number of bits
// after the prefix and the lowest value they add to.
type huffLine struct {
	prefLen, rangeLen int
	low               int64
	kind              int
}

// maxPrefix is the longest prefix code read: a table needing longer
// codes is refused.
const maxPrefix = 32

// huffTable is a Huffman table with its prefix codes assigned (B.3).
// Codes of one length are consecutive, so a code is found from the
// first code of its length and the lines of that length in table order.
type huffTable struct {
	lines  []huffLine // ordered by prefix length, then table order
	first  [maxPrefix + 1]uint64
	start  [maxPrefix + 1]int
	count  [maxPrefix + 1]int
	maxLen int
}

// newHuffTable assigns prefix codes to the lines (B.3). Lines with
// prefix length 0 get no code.
func newHuffTable(lines []huffLine) (*huffTable, error) {
	t := &huffTable{}
	for _, l := range lines {
		if l.prefLen < 0 || l.prefLen > maxPrefix || l.rangeLen < 0 || l.rangeLen > 32 {
			return nil, errFormat
		}
		if l.prefLen > 0 {
			t.count[l.prefLen]++
			t.maxLen = max(t.maxLen, l.prefLen)
		}
	}
	n := 0
	var first uint64
	for l := 1; l <= t.maxLen; l++ {
		prev := 0
		if l > 1 {
			prev = t.count[l-1]
		}
		first = (first + uint64(prev)) << 1
		if first+uint64(t.count[l]) > 1<<uint(l) {
			return nil, errFormat // more codes than the length allows
		}
		t.first[l], t.start[l] = first, n
		n += t.count[l]
	}
	t.lines = make([]huffLine, 0, n)
	for l := 1; l <= t.maxLen; l++ {
		for _, ln := range lines {
			if ln.prefLen == l {
				t.lines = append(t.lines, ln)
			}
		}
	}
	return t, nil
}

// decode reads one value (B.4); ok is false for the out-of-band value.
func (t *huffTable) decode(r *bitReader) (v int, ok bool, err error) {
	var code uint64
	for l := 1; l <= t.maxLen; l++ {
		b, err := r.bit()
		if err != nil {
			return 0, false, err
		}
		code = code<<1 | b
		if i := code - t.first[l]; code >= t.first[l] && i < uint64(t.count[l]) {
			ln := t.lines[t.start[l]+int(i)]
			if ln.kind == lineOOB {
				return 0, false, nil
			}
			off, err := r.bits(ln.rangeLen)
			if err != nil {
				return 0, false, err
			}
			val := ln.low + int64(off)
			if ln.kind == lineLower {
				val = ln.low - int64(off)
			}
			if val < -1<<31 || val >= 1<<31 {
				return 0, false, errFormat
			}
			return int(val), true, nil
		}
	}
	return 0, false, errFormat
}

// value reads a value from a table that has no out-of-band line.
func (t *huffTable) value(r *bitReader) (int, error) {
	v, ok, err := t.decode(r)
	if err == nil && !ok {
		err = errFormat
	}
	return v, err
}

// readCodeTable decodes a code table segment (B.2).
func readCodeTable(b []byte) (*huffTable, error) {
	if len(b) < 9 {
		return nil, errFormat
	}
	flags := b[0]
	oob := flags&1 != 0
	ps, rs := int(flags>>1&7)+1, int(flags>>4&7)+1
	low := int64(int32(binary.BigEndian.Uint32(b[1:])))
	high := int64(int32(binary.BigEndian.Uint32(b[5:])))
	if low >= high {
		return nil, errFormat
	}
	r := &bitReader{b: b[9:]}
	var lines []huffLine
	for cur := low; cur < high; {
		pl, err := r.bits(ps)
		if err != nil {
			return nil, err
		}
		rl, err := r.bits(rs)
		if err != nil {
			return nil, err
		}
		if rl > 32 {
			return nil, errFormat
		}
		lines = append(lines, huffLine{prefLen: int(pl), rangeLen: int(rl), low: cur})
		cur += 1 << rl
	}
	lowPL, err := r.bits(ps)
	if err != nil {
		return nil, err
	}
	highPL, err := r.bits(ps)
	if err != nil {
		return nil, err
	}
	lines = append(lines,
		huffLine{prefLen: int(lowPL), rangeLen: 32, low: low - 1, kind: lineLower},
		huffLine{prefLen: int(highPL), rangeLen: 32, low: high})
	if oob {
		pl, err := r.bits(ps)
		if err != nil {
			return nil, err
		}
		lines = append(lines, huffLine{prefLen: int(pl), kind: lineOOB})
	}
	return newHuffTable(lines)
}

// The standard tables B.1 to B.15 (B.5), as table lines in the order
// the standard lists them: its ranges, then the lower range, upper range
// and out-of-band lines that the table has.
var stdTables [16]*huffTable

// stdLines are the lines of the standard tables.
var stdLines = func() [16][]huffLine {
	type l = huffLine
	lower := func(pl int, low int64) l { return l{prefLen: pl, rangeLen: 32, low: low, kind: lineLower} }
	upper := func(pl int, low int64) l { return l{prefLen: pl, rangeLen: 32, low: low} }
	oob := func(pl int) l { return l{prefLen: pl, kind: lineOOB} }
	defs := [16][]l{
		1: {{1, 4, 0, 0}, {2, 8, 16, 0}, {3, 16, 272, 0}, upper(3, 65808)},
		2: {{1, 0, 0, 0}, {2, 0, 1, 0}, {3, 0, 2, 0}, {4, 3, 3, 0}, {5, 6, 11, 0}, upper(6, 75), oob(6)},
		3: {{8, 8, -256, 0}, {1, 0, 0, 0}, {2, 0, 1, 0}, {3, 0, 2, 0}, {4, 3, 3, 0}, {5, 6, 11, 0},
			lower(8, -257), upper(7, 75), oob(6)},
		4: {{1, 0, 1, 0}, {2, 0, 2, 0}, {3, 0, 3, 0}, {4, 3, 4, 0}, {5, 6, 12, 0}, upper(5, 76)},
		5: {{7, 8, -255, 0}, {1, 0, 1, 0}, {2, 0, 2, 0}, {3, 0, 3, 0}, {4, 3, 4, 0}, {5, 6, 12, 0},
			lower(7, -256), upper(6, 76)},
		6: {{5, 10, -2048, 0}, {4, 9, -1024, 0}, {4, 8, -512, 0}, {4, 7, -256, 0}, {5, 6, -128, 0},
			{5, 5, -64, 0}, {4, 5, -32, 0}, {2, 7, 0, 0}, {3, 7, 128, 0}, {3, 8, 256, 0}, {4, 9, 512, 0},
			{4, 10, 1024, 0}, lower(6, -2049), upper(6, 2048)},
		7: {{4, 9, -1024, 0}, {3, 8, -512, 0}, {4, 7, -256, 0}, {5, 6, -128, 0}, {5, 5, -64, 0},
			{4, 5, -32, 0}, {4, 5, 0, 0}, {5, 5, 32, 0}, {5, 6, 64, 0}, {4, 7, 128, 0}, {3, 8, 256, 0},
			{3, 9, 512, 0}, {3, 10, 1024, 0}, lower(5, -1025), upper(5, 2048)},
		8: {{8, 3, -15, 0}, {9, 1, -7, 0}, {8, 1, -5, 0}, {9, 0, -3, 0}, {7, 0, -2, 0}, {4, 0, -1, 0},
			{2, 1, 0, 0}, {5, 0, 2, 0}, {6, 0, 3, 0}, {3, 4, 4, 0}, {6, 1, 20, 0}, {4, 4, 22, 0},
			{4, 5, 38, 0}, {5, 6, 70, 0}, {5, 7, 134, 0}, {6, 7, 262, 0}, {7, 8, 390, 0}, {6, 10, 646, 0},
			lower(9, -16), upper(9, 1670), oob(2)},
		9: {{8, 4, -31, 0}, {9, 2, -15, 0}, {8, 2, -11, 0}, {9, 1, -7, 0}, {7, 1, -5, 0}, {4, 1, -3, 0},
			{3, 1, -1, 0}, {3, 1, 1, 0}, {5, 1, 3, 0}, {6, 1, 5, 0}, {3, 5, 7, 0}, {6, 2, 39, 0},
			{4, 5, 43, 0}, {4, 6, 75, 0}, {5, 7, 139, 0}, {5, 8, 267, 0}, {6, 8, 523, 0}, {7, 9, 779, 0},
			{6, 11, 1291, 0}, lower(9, -32), upper(9, 3339), oob(2)},
		10: {{7, 4, -21, 0}, {8, 0, -5, 0}, {7, 0, -4, 0}, {5, 0, -3, 0}, {2, 2, -2, 0}, {5, 0, 2, 0},
			{6, 0, 3, 0}, {7, 0, 4, 0}, {8, 0, 5, 0}, {2, 6, 6, 0}, {5, 5, 70, 0}, {6, 5, 102, 0},
			{6, 6, 134, 0}, {6, 7, 198, 0}, {6, 8, 326, 0}, {6, 9, 582, 0}, {6, 10, 1094, 0},
			{7, 11, 2118, 0}, lower(8, -22), upper(8, 4166), oob(2)},
		11: {{1, 0, 1, 0}, {2, 1, 2, 0}, {4, 0, 4, 0}, {4, 1, 5, 0}, {5, 1, 7, 0}, {5, 2, 9, 0},
			{6, 2, 13, 0}, {7, 2, 17, 0}, {7, 3, 21, 0}, {7, 4, 29, 0}, {7, 5, 45, 0}, {7, 6, 77, 0},
			upper(7, 141)},
		12: {{1, 0, 1, 0}, {2, 0, 2, 0}, {3, 1, 3, 0}, {5, 0, 5, 0}, {5, 1, 6, 0}, {6, 1, 8, 0},
			{7, 0, 10, 0}, {7, 1, 11, 0}, {7, 2, 13, 0}, {7, 3, 17, 0}, {7, 4, 25, 0}, {8, 5, 41, 0},
			upper(8, 73)},
		13: {{1, 0, 1, 0}, {3, 0, 2, 0}, {4, 0, 3, 0}, {5, 0, 4, 0}, {4, 1, 5, 0}, {3, 3, 7, 0},
			{6, 1, 15, 0}, {6, 2, 17, 0}, {6, 3, 21, 0}, {6, 4, 29, 0}, {6, 5, 45, 0}, {7, 6, 77, 0},
			upper(7, 141)},
		14: {{3, 0, -2, 0}, {3, 0, -1, 0}, {1, 0, 0, 0}, {3, 0, 1, 0}, {3, 0, 2, 0}},
		15: {{7, 4, -24, 0}, {6, 2, -8, 0}, {5, 1, -4, 0}, {4, 0, -2, 0}, {3, 0, -1, 0}, {1, 0, 0, 0},
			{3, 0, 1, 0}, {4, 0, 2, 0}, {5, 1, 3, 0}, {6, 2, 5, 0}, {7, 4, 9, 0},
			lower(7, -25), upper(7, 25)},
	}
	return defs
}()

func init() {
	for i := 1; i < len(stdLines); i++ {
		t, err := newHuffTable(stdLines[i])
		if err != nil {
			panic("jbig2: bad standard table")
		}
		stdTables[i] = t
	}
}

// symbolCodes builds the table of a text region's symbol ID codes from
// their lengths (7.4.3.1.7): the value a code decodes to is the symbol's
// index.
func symbolCodes(lengths []uint8) (*huffTable, error) {
	lines := make([]huffLine, len(lengths))
	for i, n := range lengths {
		lines[i] = huffLine{prefLen: int(n), low: int64(i)}
	}
	return newHuffTable(lines)
}

// readSymbolCodes decodes the run-length coded symbol ID code lengths of
// a Huffman text region (7.4.3.1.7) and leaves r on a byte boundary.
func readSymbolCodes(r *bitReader, numSyms int) (*huffTable, error) {
	var runLens [35]uint8
	for i := range runLens {
		v, err := r.bits(4)
		if err != nil {
			return nil, err
		}
		runLens[i] = uint8(v)
	}
	runs, err := symbolCodes(runLens[:])
	if err != nil {
		return nil, err
	}
	lengths := make([]uint8, 0, numSyms)
	for len(lengths) < numSyms {
		code, err := runs.value(r)
		if err != nil {
			return nil, err
		}
		var n int
		var v uint8
		switch {
		case code < 32:
			n, v = 1, uint8(code)
		case code == 32:
			if len(lengths) == 0 {
				return nil, errFormat
			}
			x, err := r.bits(2)
			if err != nil {
				return nil, err
			}
			n, v = int(x)+3, lengths[len(lengths)-1]
		case code == 33:
			x, err := r.bits(3)
			if err != nil {
				return nil, err
			}
			n = int(x) + 3
		default:
			x, err := r.bits(7)
			if err != nil {
				return nil, err
			}
			n = int(x) + 11
		}
		if n > numSyms-len(lengths) {
			return nil, errFormat
		}
		for ; n > 0; n-- {
			lengths = append(lengths, v)
		}
	}
	r.align()
	return symbolCodes(lengths)
}
