package jbig2

import (
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/mq"
)

// bitWriter writes bits most significant first.
type bitWriter struct {
	b []byte
	n int
}

func (w *bitWriter) bits(v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.b[len(w.b)-1] |= 0x80 >> uint(w.n%8)
		}
		w.n++
	}
}

func (w *bitWriter) align() { w.n = (w.n + 7) &^ 7 }

func (w *bitWriter) bytes(p []byte) {
	w.align()
	w.b = append(w.b, p...)
	w.n += 8 * len(p)
}

// line returns the line of t that codes v, and the offset.
func line(t *huffTable, v int, oob bool) (int, int64, bool) {
	for i, ln := range t.lines {
		switch {
		case oob:
			if ln.kind == lineOOB {
				return i, 0, true
			}
		case ln.kind == lineLower:
			if int64(v) <= ln.low && ln.low-int64(v) < 1<<32 {
				return i, ln.low - int64(v), true
			}
		case ln.kind == lineNormal:
			if int64(v) >= ln.low && int64(v)-ln.low < 1<<uint(ln.rangeLen) {
				return i, int64(v) - ln.low, true
			}
		}
	}
	return 0, 0, false
}

// huff writes v, or the out-of-band value, with table t.
func (w *bitWriter) huff(t *huffTable, v int, oob bool) {
	i, off, ok := line(t, v, oob)
	if !ok {
		panic(fmt.Sprintf("%d (oob %v) not in table", v, oob))
	}
	l := t.lines[i].prefLen
	w.bits(t.first[l]+uint64(i-t.start[l]), l)
	w.bits(uint64(off), t.lines[i].rangeLen)
}

func TestStandardTables(t *testing.T) {
	// The prefix codes the standard lists for some of its tables, in the
	// order of the table's lines.
	listed := map[int]string{
		3:  "11111110 0 10 110 1110 11110 11111111 1111110 111110",
		8:  "11111100 111111100 11111101 111111101 1111100 1010 00 11010 111010 100 111011 1011 1100 11011 11100 111100 1111101 111101 111111110 111111111 01",
		10: "1111010 11111100 1111011 11000 00 11001 110110 1111100 11111101 01 11010 110111 111000 111001 111010 111011 111100 1111101 11111110 11111111 10",
		15: "1111100 111100 11100 1100 100 0 101 1101 11101 111101 1111101 1111110 1111111",
	}
	for n, want := range listed {
		tb := stdTables[n]
		rank := map[int]int{}
		var got []string
		for _, ln := range stdLines[n] {
			got = append(got, fmt.Sprintf("%0*b", ln.prefLen, tb.first[ln.prefLen]+uint64(rank[ln.prefLen])))
			rank[ln.prefLen]++
		}
		if g := strings.Join(got, " "); g != want {
			t.Errorf("table B.%d codes\n got %s\nwant %s", n, g, want)
		}
	}
	values := []int{-1 << 31, -70000, 1<<31 - 1, 70000}
	for v := -3000; v <= 5000; v += 7 {
		values = append(values, v)
	}
	for n := 1; n <= 15; n++ {
		tb := stdTables[n]
		var w bitWriter
		var coded []int
		for _, v := range values {
			if _, _, ok := line(tb, v, false); ok {
				w.huff(tb, v, false)
				coded = append(coded, v)
			}
		}
		_, _, oob := line(tb, 0, true)
		if oob {
			w.huff(tb, 0, true)
		}
		r := &bitReader{b: w.b}
		for _, v := range coded {
			if got, ok, err := tb.decode(r); err != nil || !ok || got != v {
				t.Fatalf("table B.%d: %d decoded as %d %v %v", n, v, got, ok, err)
			}
		}
		if oob {
			if _, ok, err := tb.decode(r); err != nil || ok {
				t.Fatalf("table B.%d: out-of-band decoded as a value", n)
			}
		}
		if _, _, err := tb.decode(r); err == nil && r.pos > w.n+8 {
			t.Errorf("table B.%d read past its data", n)
		}
	}
}

// codeTableSegment codes a table as a code table segment (B.2): lines of
// prefix and range lengths from low, then the lower, upper and (when
// oobLen > 0) out-of-band prefix lengths.
func codeTableSegment(low, high int32, lines [][2]int, lowLen, highLen, oobLen int) []byte {
	ps, rs := 4, 5
	flags := byte(ps-1)<<1 | byte(rs-1)<<4
	if oobLen > 0 {
		flags |= 1
	}
	b := []byte{flags}
	b = binary.BigEndian.AppendUint32(b, uint32(low))
	b = binary.BigEndian.AppendUint32(b, uint32(high))
	var w bitWriter
	for _, l := range lines {
		w.bits(uint64(l[0]), ps)
		w.bits(uint64(l[1]), rs)
	}
	w.bits(uint64(lowLen), ps)
	w.bits(uint64(highLen), ps)
	if oobLen > 0 {
		w.bits(uint64(oobLen), ps)
	}
	return append(b, w.b...)
}

func TestCodeTable(t *testing.T) {
	// Table B.1 sent as a code table segment decodes as B.1 does.
	b1, err := readCodeTable(codeTableSegment(0, 65808, [][2]int{{1, 4}, {2, 8}, {3, 16}}, 0, 3, 0))
	if err != nil {
		t.Fatal(err)
	}
	var w bitWriter
	for v := 0; v < 70000; v += 13 {
		w.huff(stdTables[1], v, false)
	}
	r := &bitReader{b: w.b}
	for v := 0; v < 70000; v += 13 {
		if got, err := b1.value(r); err != nil || got != v {
			t.Fatalf("%d decoded as %d %v", v, got, err)
		}
	}
	// A table with lower range and out-of-band lines.
	tb, err := readCodeTable(codeTableSegment(-8, 8, [][2]int{{2, 2}, {2, 2}, {3, 2}, {3, 2}}, 4, 4, 3))
	if err != nil {
		t.Fatal(err)
	}
	w = bitWriter{}
	vals := []int{-8, -5, -1, 0, 3, 7, -9, -1000, 8, 5000}
	for _, v := range vals {
		w.huff(tb, v, false)
	}
	w.huff(tb, 0, true)
	r = &bitReader{b: w.b}
	for _, v := range vals {
		if got, err := tb.value(r); err != nil || got != v {
			t.Fatalf("%d decoded as %d %v", v, got, err)
		}
	}
	if _, ok, err := tb.decode(r); ok || err != nil {
		t.Errorf("out-of-band: %v %v", ok, err)
	}
	// Tables whose codes do not fit are refused.
	for _, b := range [][]byte{
		codeTableSegment(0, 8, [][2]int{{1, 1}, {1, 1}, {1, 1}, {1, 1}}, 0, 0, 0),
		codeTableSegment(0, 2, [][2]int{{1, 1}}, 15, 15, 15)[:9],
	} {
		if _, err := readCodeTable(b); err == nil {
			t.Errorf("% x: accepted", b)
		}
	}
}

// writeSymbolCodes codes symbol ID code lengths with run codes
// (7.4.3.1.7), each run code six bits long.
func writeSymbolCodes(w *bitWriter, lengths []uint8) {
	var runLens [35]uint8
	for i := range runLens {
		runLens[i] = 6
		w.bits(6, 4)
	}
	runs, _ := symbolCodes(runLens[:])
	for i := 0; i < len(lengths); {
		n := 1
		for i+n < len(lengths) && lengths[i+n] == lengths[i] {
			n++
		}
		switch {
		case lengths[i] == 0 && n >= 11:
			n = min(n, 138)
			w.huff(runs, 34, false)
			w.bits(uint64(n-11), 7)
		case lengths[i] == 0 && n >= 3:
			n = min(n, 10)
			w.huff(runs, 33, false)
			w.bits(uint64(n-3), 3)
		case i > 0 && lengths[i-1] == lengths[i] && n >= 3:
			n = min(n, 6)
			w.huff(runs, 32, false)
			w.bits(uint64(n-3), 2)
		default:
			n = 1
			w.huff(runs, int(lengths[i]), false)
		}
		i += n
	}
	w.align()
}

func TestSymbolCodes(t *testing.T) {
	lengths := []uint8{0, 0, 0, 9, 6, 6, 6, 6, 3, 4, 4, 4, 4, 4, 4, 0, 7, 9, 8, 7, 5, 5, 5, 5, 5, 5, 3, 6, 7, 4, 7, 7}
	lengths = append(lengths, make([]uint8, 20)...) // a long run of unused symbols
	var w bitWriter
	writeSymbolCodes(&w, lengths)
	ids, err := symbolCodes(lengths)
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range lengths {
		if n > 0 {
			w.huff(ids, i, false)
		}
	}
	r := &bitReader{b: w.b}
	got, err := readSymbolCodes(r, len(lengths))
	if err != nil {
		t.Fatal(err)
	}
	if r.pos%8 != 0 {
		t.Errorf("not on a byte boundary: %d", r.pos)
	}
	for i, n := range lengths {
		if n == 0 {
			continue
		}
		if v, err := got.value(r); err != nil || v != i {
			t.Fatalf("symbol %d decoded as %d %v", i, v, err)
		}
	}
	// A run that goes past the last symbol.
	w = bitWriter{}
	writeSymbolCodes(&w, lengths)
	if _, err := readSymbolCodes(&bitReader{b: w.b}, 6); err == nil {
		t.Error("too many lengths accepted")
	}
}

// huffFields codes text region fields with Huffman tables.
type huffFields struct {
	w         *bitWriter
	tabs      [8]*huffTable // by field; fIT is unused
	rsize     *huffTable
	ids       *huffTable // nil: idBits-bit numbers
	idBits    int
	logStrips int
	grcx      []mq.Context
}

func (h *huffFields) value(field, v int, oob bool) {
	if field == fIT {
		h.w.bits(uint64(v), h.logStrips)
		return
	}
	h.w.huff(h.tabs[field], v, oob)
}

func (h *huffFields) id(v int) {
	if h.ids != nil {
		h.w.huff(h.ids, v, false)
		return
	}
	h.w.bits(uint64(v), h.idBits)
}

func (h *huffFields) ri(r int) { h.w.bits(uint64(r), 1) }

func (h *huffFields) refinement(in instance, ref *Bitmap, o textOpts) {
	for i, v := range [4]int{in.rdw, in.rdh, in.rdx, in.rdy} {
		h.value(fRDW+i, v, false)
	}
	e := newEncoder()
	e.encodeRefine(in.target, ref, o.rtemplate, in.rdw>>1+in.rdx, in.rdh>>1+in.rdy, o.rat, h.grcx)
	data := e.flush()
	h.w.huff(h.rsize, len(data), false)
	h.w.bytes(data)
}

// heightClass is one height class of a Huffman symbol dictionary: its
// symbols, and the class's MMR-coded collective bitmap when mmr is set.
type heightClass struct {
	syms []*Bitmap
	mmr  []byte
}

// huffDictSegment codes a Huffman symbol dictionary without refinement
// (6.5.5, 6.5.9), its widths with table dw, exporting every symbol.
func huffDictSegment(flags uint16, classes []heightClass, dw *huffTable) []byte {
	var w bitWriter
	h, n := 0, 0
	for _, c := range classes {
		w.huff(stdTables[5], c.syms[0].H-h, false)
		h = c.syms[0].H
		x, total := 0, 0
		for _, s := range c.syms {
			w.huff(dw, s.W-x, false)
			x = s.W
			total += s.W
		}
		w.huff(dw, 0, true)
		n += len(c.syms)
		if c.mmr != nil {
			w.huff(stdTables[1], len(c.mmr), false)
			w.bytes(c.mmr)
			continue
		}
		all, _ := newBitmap(total, h)
		x = 0
		for _, s := range c.syms {
			all.compose(s, x, 0, opReplace)
			x += s.W
		}
		w.huff(stdTables[1], 0, false)
		w.bytes(all.Data)
	}
	w.huff(stdTables[1], 0, false)
	w.huff(stdTables[1], n, false)
	b := binary.BigEndian.AppendUint16(nil, flags)
	b = binary.BigEndian.AppendUint32(b, uint32(n))
	b = binary.BigEndian.AppendUint32(b, uint32(n))
	return append(b, w.b...)
}

func TestHuffmanText(t *testing.T) {
	data, want, err := huffmanText()
	if err != nil {
		t.Fatal(err)
	}
	check(t, testCase{name: "huffman_text", data: data, want: want})
}

// huffmanText is a page of a Huffman dictionary and a Huffman text
// region, with tables of their own.
func huffmanText() ([]byte, *Bitmap, error) {
	// One height class stored uncompressed, one MMR coded.
	mmr, err := os.ReadFile("../ccitt/testdata/g4_803x211.bin")
	if err != nil {
		return nil, nil, err
	}
	big, _, err := decodeMMR(mmr, 803, 211)
	if err != nil {
		return nil, nil, err
	}
	var tall []*Bitmap
	for _, cut := range [][2]int{{0, 300}, {300, 550}, {550, 803}} {
		s, _ := newBitmap(cut[1]-cut[0], 211)
		s.compose(big, -cut[0], 0, opReplace)
		tall = append(tall, s)
	}
	small := []*Bitmap{pattern(7, 9, 1), pattern(11, 9, 2), pattern(11, 9, 3)}
	// The widths with a table of the segment's own (the third
	// user-supplied choice), which must code out-of-band.
	dwSeg := codeTableSegment(0, 512, [][2]int{{2, 4}, {3, 5}, {3, 6}, {3, 8}, {3, 8}}, 4, 4, 4)
	dw, err := readCodeTable(dwSeg)
	if err != nil {
		return nil, nil, err
	}
	var w segWriter
	w.add(segPageInfo, nil, pageInfo(900, 260, 0))
	dwNum := w.add(segTables, nil, dwSeg)
	// SDHUFF, SDHUFFDH B.5, SDHUFFDW user-supplied.
	dict := w.add(segSymbolDict, []int{dwNum}, huffDictSegment(0x0001|1<<2|3<<4,
		[]heightClass{{syms: small}, {syms: tall, mmr: mmr}}, dw))
	syms := append(append([]*Bitmap(nil), small...), tall...)

	// A text region with refinement, two-pixel strips, a user-supplied
	// table for subsequent S coordinates and standard ones otherwise.
	dsSeg := codeTableSegment(-32, 32, [][2]int{{3, 4}, {3, 4}, {3, 4}, {3, 4}}, 3, 3, 3)
	ds, _ := readCodeTable(dsSeg)
	dsNum := w.add(segTables, nil, dsSeg)
	o := textOpts{strips: 2, corner: cornerBottomLeft, op: opOr, dsOffset: 2, refine: true,
		rtemplate: 0, rat: [2]point{{-1, -1}, {-1, -1}}, stripT0: 1}
	target := pattern(13, 10, 7)
	insts := []instance{
		{strip: true, dt: 6, ds: 3, curt: 1, id: 0},
		{ds: 4, id: 1, curt: 0},
		{ds: -2, id: 2, curt: 1, refine: true, rdw: 2, rdh: 1, rdx: -1, rdy: 0, target: target},
		{strip: true, dt: 110, ds: 5, id: 3},
		{ds: 1, id: 5, curt: 1},
		{ds: -20, id: 4},
	}
	lengths := []uint8{3, 3, 2, 2, 3, 3}
	idT, _ := symbolCodes(lengths)
	var bw bitWriter
	writeSymbolCodes(&bw, lengths)
	region, _ := newBitmap(880, 250)
	// SBHUFFFS B.7, DS user-supplied, DT B.13, RDW B.14, RDH B.15,
	// RDX B.14, RDY B.15, RSIZE B.1.
	hflags := uint16(1 | 3<<2 | 2<<4 | 0<<6 | 1<<8 | 0<<10 | 1<<12)
	hf := &huffFields{w: &bw, rsize: stdTables[1], ids: idT, logStrips: 1,
		tabs: [8]*huffTable{fDT: stdTables[13], fFS: stdTables[7], fDS: ds, fRDW: stdTables[14], fRDH: stdTables[15], fRDX: stdTables[14], fRDY: stdTables[15]},
		grcx: make([]mq.Context, refineContexts[0])}
	writeText(hf, o, syms, insts, region)
	flags := uint16(1 | 2 | 1<<2 | cornerBottomLeft<<4 | 2<<10)
	seg := append(regionInfoBytes(880, 250, 10, 5, opOr), 0, 0)
	binary.BigEndian.PutUint16(seg[17:], flags)
	seg = binary.BigEndian.AppendUint16(seg, hflags)
	seg = append(seg, atBytes(o.rat[:])...)
	seg = binary.BigEndian.AppendUint32(seg, uint32(len(insts)))
	w.add(segTextImm, []int{dict, dsNum}, append(seg, bw.b...))
	want, _ := newBitmap(900, 260)
	want.compose(region, 10, 5, opOr)
	return w.out, want, nil
}

func TestHuffmanAggregate(t *testing.T) {
	data, want := huffmanAggregate()
	check(t, testCase{name: "huffman_aggregate", data: data, want: want})
}

// huffmanAggregate is a page whose Huffman dictionary takes input
// symbols from an arithmetic one, refines one and aggregates two others.
func huffmanAggregate() ([]byte, *Bitmap) {
	base := []*Bitmap{pattern(6, 8, 1), pattern(9, 8, 2), pattern(5, 8, 3)}
	var w segWriter
	w.add(segPageInfo, nil, pageInfo(80, 40, 0))
	in := w.add(segSymbolDict, nil, symbolDictSegment(base, []bool{true, true, true}))

	numSyms := len(base) + 2
	idBits := max(codeLen(numSyms), 1)
	grcx := make([]mq.Context, refineContexts[1])
	var bw bitWriter
	// Height class 8: one symbol refined from base[1], with a
	// different width.
	refined := pattern(10, 8, 4)
	bw.huff(stdTables[4], 8, false)
	bw.huff(stdTables[2], 10, false)
	bw.huff(stdTables[1], 1, false) // one instance
	bw.bits(1, idBits)
	bw.huff(stdTables[15], 1, false) // RDX
	bw.huff(stdTables[15], 0, false) // RDY
	e := newEncoder()
	e.encodeRefine(refined, base[1], 1, 1, 0, [2]point{}, grcx)
	data := e.flush()
	bw.huff(stdTables[1], len(data), false)
	bw.bytes(data)
	bw.huff(stdTables[2], 0, true)
	// Height class 12: two instances drawn as a text region (Table 17).
	agg, _ := newBitmap(20, 12)
	bw.huff(stdTables[4], 4, false)
	bw.huff(stdTables[2], 20, false)
	bw.huff(stdTables[1], 2, false)
	hf := &huffFields{w: &bw, rsize: stdTables[1], idBits: idBits, grcx: grcx,
		tabs: [8]*huffTable{fDT: stdTables[11], fFS: stdTables[6], fDS: stdTables[8],
			fRDW: stdTables[15], fRDH: stdTables[15], fRDX: stdTables[15], fRDY: stdTables[15]}}
	writeText(hf, textOpts{strips: 1, corner: cornerTopLeft, refine: true, rtemplate: 1, stripT0: 1},
		append(append([]*Bitmap(nil), base...), refined),
		[]instance{{strip: true, dt: 1, ds: 0, id: 3}, {ds: 2, id: 0, refine: true, rdw: 0, rdh: 1, target: pattern(6, 9, 5)}}, agg)
	bw.huff(stdTables[2], 0, true)
	// Export only the new symbols.
	bw.huff(stdTables[1], len(base), false)
	bw.huff(stdTables[1], 2, false)
	// SDHUFF, SDREFAGG, SDRTEMPLATE 1, tables B.4 and B.2.
	b := binary.BigEndian.AppendUint16(nil, 1|2|1<<12)
	b = binary.BigEndian.AppendUint32(b, 2)
	b = binary.BigEndian.AppendUint32(b, 2)
	dict := w.add(segSymbolDict, []int{in}, append(b, bw.b...))

	// An arithmetic text region draws the two.
	e = newEncoder()
	td := &textDecoders{iaid: newIDDecoder(1)}
	region, _ := newBitmap(60, 30)
	encodeText(e, td, nil, textOpts{strips: 1, corner: cornerTopLeft}, []*Bitmap{refined, agg},
		[]instance{{strip: true, dt: 3, ds: 2, id: 0}, {ds: 5, id: 1}}, region)
	seg := append(regionInfoBytes(60, 30, 4, 2, opOr), 0, 0)
	binary.BigEndian.PutUint16(seg[17:], uint16(cornerTopLeft<<4))
	seg = binary.BigEndian.AppendUint32(seg, 2)
	w.add(segTextImm, []int{dict}, append(seg, e.flush()...))
	want, _ := newBitmap(80, 40)
	want.compose(region, 4, 2, opOr)
	return w.out, want
}
