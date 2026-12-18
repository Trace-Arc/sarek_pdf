package jbig2

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/mq"
)

// testCase is an encoded stream and the page it must decode to.
type testCase struct {
	name string
	data []byte
	want *Bitmap
}

// dump writes a case for checking against an independent decoder when
// JBDUMP names a directory.
func dump(t *testing.T, c testCase) {
	dir := os.Getenv("JBDUMP")
	if dir == "" {
		return
	}
	os.WriteFile(filepath.Join(dir, c.name+".jb2"), c.data, 0o644)
	os.WriteFile(filepath.Join(dir, c.name+".size"), []byte(fmt.Sprintf("%d %d", c.want.W, c.want.H)), 0o644)
	var pbm bytes.Buffer
	fmt.Fprintf(&pbm, "P4\n%d %d\n", c.want.W, c.want.H)
	pbm.Write(c.want.Data)
	os.WriteFile(filepath.Join(dir, c.name+".pbm"), pbm.Bytes(), 0o644)
}

func check(t *testing.T, c testCase) {
	t.Helper()
	dump(t, c)
	got, err := Decode(c.data, nil, 1<<24)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	if got.W != c.want.W || got.H != c.want.H {
		t.Fatalf("%s: size %dx%d, want %dx%d", c.name, got.W, got.H, c.want.W, c.want.H)
	}
	diff := 0
	for y := 0; y < got.H; y++ {
		for x := 0; x < got.W; x++ {
			if got.At(x, y) != c.want.At(x, y) {
				diff++
			}
		}
	}
	if diff != 0 {
		t.Fatalf("%s: %d pixels differ", c.name, diff)
	}
}

// pattern draws a test bitmap: shapes, strokes and some noise.
func pattern(w, h int, seed int64) *Bitmap {
	rng := rand.New(rand.NewSource(seed))
	b, _ := newBitmap(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := 0
			if (x/7+y/5)%3 == 0 || (x-w/2)*(x-w/2)+(y-h/2)*(y-h/2) < w*h/9 {
				v = 1
			}
			if rng.Intn(23) == 0 {
				v ^= 1
			}
			b.set(x, y, v)
		}
	}
	return b
}

func genericSegment(bm *Bitmap, x, y, op, template int, at [4]point, tpgdon bool) []byte {
	e := newEncoder()
	e.encodeGeneric(bm, template, at, tpgdon, make([]mq.Context, genericContexts[template]))
	data := regionInfoBytes(bm.W, bm.H, x, y, op)
	flags := byte(template << 1)
	if tpgdon {
		flags |= 8
	}
	data = append(data, flags)
	n := 1
	if template == 0 {
		n = 4
	}
	data = append(data, atBytes(at[:n])...)
	return append(data, e.flush()...)
}

func TestGenericTemplates(t *testing.T) {
	ats := [][4]point{
		nominalAT[0], {{2, -2}, {-4, -1}, {3, -2}, {-1, -2}}, nominalAT[1], {{-5, -3}}, nominalAT[2], nominalAT[3], {{-6, 0}},
	}
	tmpls := []int{0, 0, 1, 1, 2, 3, 3}
	for i, at := range ats {
		for _, tp := range []bool{false, true} {
			bm := pattern(97, 61, int64(i))
			// Repeated rows exercise typical prediction.
			copy(bm.Data[10*bm.Stride:11*bm.Stride], bm.Data[9*bm.Stride:10*bm.Stride])
			var w segWriter
			w.add(segPageInfo, nil, pageInfo(97, 61, 0))
			w.add(segGenericImm, nil, genericSegment(bm, 0, 0, opOr, tmpls[i], at, tp))
			check(t, testCase{name: fmt.Sprintf("generic_t%d_%d_%v", tmpls[i], i, tp), data: w.out, want: bm})
		}
	}
}

// TestTemplate0Paths checks that the shift-register path for template 0
// sees the same contexts as the general one.
func TestTemplate0Paths(t *testing.T) {
	bm := pattern(203, 47, 9)
	e := newEncoder()
	e.encodeGeneric(bm, 0, nominalAT[0], false, make([]mq.Context, 1<<16))
	data := e.flush()
	fast, _ := decodeGeneric(&genericParams{w: 203, h: 47, template: 0, at: nominalAT[0]}, mq.NewDecoder(data), make([]mq.Context, 1<<16))
	empty, _ := newBitmap(203, 47)
	slow, _ := decodeGeneric(&genericParams{w: 203, h: 47, template: 0, at: nominalAT[0], skip: empty}, mq.NewDecoder(data), make([]mq.Context, 1<<16))
	if !bytes.Equal(fast.Data, bm.Data) || !bytes.Equal(slow.Data, bm.Data) {
		t.Fatal("template 0 paths disagree")
	}
}

func TestComposition(t *testing.T) {
	// A page of default pixel 1 with regions composed by each operator,
	// one of them not byte aligned and partly off the page.
	want, _ := newBitmap(80, 40)
	want.fill(1)
	var w segWriter
	w.add(segPageInfo, nil, pageInfo(80, 40, 1))
	for op := opOr; op <= opReplace; op++ {
		bm := pattern(23, 17, int64(op))
		x, y := op*15+op%2*3, op*5
		if op == opReplace {
			x, y = 70, 30
		}
		want.compose(bm, x, y, op)
		w.add(segGenericImm, nil, genericSegment(bm, x, y, op, 0, nominalAT[0], false))
	}
	check(t, testCase{name: "compose", data: w.out, want: want})
}

func TestRefinement(t *testing.T) {
	for tmpl := 0; tmpl <= 1; tmpl++ {
		ref := pattern(61, 43, 3)
		bm := pattern(61, 43, 3)
		for i := 0; i < 40; i++ {
			bm.set(i, i%43, 1-bm.At(i, i%43))
		}
		at := [2]point{{-1, -1}, {-1, -1}}
		if tmpl == 0 {
			at = [2]point{{-2, -1}, {1, -2}}
		}
		// The region refines an intermediate region, and a second one
		// refines the page under it.
		var w segWriter
		w.add(segPageInfo, nil, pageInfo(70, 50, 0))
		gen := w.add(segGenericInter, nil, genericSegment(ref, 4, 3, opOr, 0, nominalAT[0], false))
		seg := func(src, ref *Bitmap, x, y, op int) []byte {
			e := newEncoder()
			e.encodeRefine(src, ref, tmpl, 0, 0, at, make([]mq.Context, refineContexts[tmpl]))
			data := regionInfoBytes(src.W, src.H, x, y, op)
			data = append(data, byte(tmpl))
			if tmpl == 0 {
				data = append(data, atBytes(at[:])...)
			}
			return append(data, e.flush()...)
		}
		w.add(segRefineImm, []int{gen}, seg(bm, ref, 4, 3, opOr))
		want, _ := newBitmap(70, 50)
		want.compose(bm, 4, 3, opOr)
		under, _ := newBitmap(20, 10)
		under.compose(want, -30, -20, opReplace)
		again := pattern(20, 10, 8)
		w.add(segRefineImm, nil, seg(again, under, 30, 20, opReplace))
		want.compose(again, 30, 20, opReplace)
		check(t, testCase{name: fmt.Sprintf("refine_t%d", tmpl), data: w.out, want: want})
	}
	// Typical prediction: a reference with flat areas and edges, and
	// targets that keep or break the prediction.
	ref := pattern(40, 24, 9)
	for y := 6; y < 18; y++ {
		for x := 0; x < 40; x++ {
			ref.set(x, y, x/10%2)
		}
	}
	for tmpl := 0; tmpl < 2; tmpl++ {
		for _, flip := range []int{0, 3} {
			target := pattern(40, 24, 9)
			for y := 6; y < 18; y++ {
				for x := 0; x < 40; x++ {
					target.set(x, y, x/10%2)
				}
			}
			for i := 0; i < flip; i++ {
				target.set(15, 8+3*i, 1-target.At(15, 8+3*i)) // in a flat area: rows not typical
			}
			e := newEncoder()
			at := [2]point{{-1, -1}, {-1, -1}}
			e.encodeRefineTP(target, ref, tmpl, 0, 0, at, true, make([]mq.Context, refineContexts[tmpl]))
			var w segWriter
			w.add(segPageInfo, nil, pageInfo(40, 24, 0))
			w.add(segGenericImm, nil, genericSegment(ref, 0, 0, opOr, 0, nominalAT[0], false))
			seg := append(regionInfoBytes(40, 24, 0, 0, opReplace), byte(tmpl|2))
			if tmpl == 0 {
				seg = append(seg, atBytes(at[:])...)
			}
			w.add(segRefineImm, nil, append(seg, e.flush()...))
			check(t, testCase{name: fmt.Sprintf("tpgr_t%d_%d", tmpl, flip), data: w.out, want: target})
		}
	}
}

// instance is one symbol instance of a test text region, in decoding
// order, with the values coded for it.
type instance struct {
	strip    bool // starts a new strip
	dt       int  // strip advance (when strip)
	ds       int  // DFS for a strip's first instance, IDS otherwise
	curt     int
	id       int
	refine   bool
	rdw, rdh int
	rdx, rdy int
	target   *Bitmap // the refined bitmap
}

type textOpts struct {
	strips     int
	corner     int
	transposed bool
	op         int
	defPixel   int
	dsOffset   int
	refine     bool
	rtemplate  int
	rat        [2]point
	stripT0    int // the initial strip value, negated
}

// Fields of a text region, for textFields.value.
const (
	fDT = iota
	fFS
	fDS
	fIT
	fRDW
	fRDH
	fRDX
	fRDY
)

// textFields codes the fields of a text region in one of the codings.
type textFields interface {
	value(field, v int, oob bool)
	id(v int)
	ri(r int)
	// refinement codes the refinement fields and target against ref.
	refinement(in instance, ref *Bitmap, o textOpts)
}

// arithFields codes text region fields arithmetically.
type arithFields struct {
	e    *mqEncoder
	td   *textDecoders
	grcx []mq.Context
}

func (a *arithFields) value(field, v int, oob bool) {
	d := [...]*intDecoder{&a.td.iadt, &a.td.iafs, &a.td.iads, &a.td.iait,
		&a.td.iardw, &a.td.iardh, &a.td.iardx, &a.td.iardy}[field]
	a.e.encodeInt(d, v, oob)
}

func (a *arithFields) id(v int) { a.e.encodeID(a.td.iaid, v) }
func (a *arithFields) ri(r int) { a.e.encodeInt(&a.td.iari, r, false) }

func (a *arithFields) refinement(in instance, ref *Bitmap, o textOpts) {
	for i, v := range [4]int{in.rdw, in.rdh, in.rdx, in.rdy} {
		a.value(fRDW+i, v, false)
	}
	a.e.encodeRefine(in.target, ref, o.rtemplate, in.rdw>>1+in.rdx, in.rdh>>1+in.rdy, o.rat, a.grcx)
}

// encodeText codes the instances arithmetically, and draws where each
// lands by the placement rules of 6.4.5.
func encodeText(e *mqEncoder, td *textDecoders, grcx []mq.Context, o textOpts, syms []*Bitmap, insts []instance, page *Bitmap) {
	writeText(&arithFields{e: e, td: td, grcx: grcx}, o, syms, insts, page)
}

// writeText codes the instances, and draws where each lands.
func writeText(f textFields, o textOpts, syms []*Bitmap, insts []instance, page *Bitmap) {
	f.value(fDT, o.stripT0, false)
	stript, firsts, curs := -o.stripT0*o.strips, 0, 0
	for i, in := range insts {
		if in.strip {
			if i > 0 {
				f.value(fDS, 0, true)
			}
			f.value(fDT, in.dt, false)
			stript += in.dt * o.strips
			f.value(fFS, in.ds, false)
			firsts += in.ds
			curs = firsts
		} else {
			f.value(fDS, in.ds, false)
			curs += in.ds + o.dsOffset
		}
		if o.strips != 1 {
			f.value(fIT, in.curt, false)
		}
		t := stript + in.curt
		f.id(in.id)
		ib := syms[in.id]
		if o.refine {
			r := 0
			if in.refine {
				r = 1
			}
			f.ri(r)
			if in.refine {
				f.refinement(in, ib, o)
				ib = in.target
			}
		}
		wi, hi := ib.W, ib.H
		right := o.corner == cornerTopRight || o.corner == cornerBottomRight
		bottom := o.corner == cornerBottomLeft || o.corner == cornerBottomRight
		if !o.transposed && right {
			curs += wi - 1
		} else if o.transposed && bottom {
			curs += hi - 1
		}
		x, y := curs, t
		if o.transposed {
			x, y = t, curs
		}
		if right {
			x -= wi - 1
		}
		if bottom {
			y -= hi - 1
		}
		page.compose(ib, x, y, o.op)
		if !o.transposed && !right {
			curs += wi - 1
		} else if o.transposed && !bottom {
			curs += hi - 1
		}
	}
	f.value(fDS, 0, true)
}

// symbolDictSegment codes symbols as one height class each, generic
// coded.
func symbolDictSegment(syms []*Bitmap, export []bool) []byte {
	e := newEncoder()
	var iadh, iadw, iaex intDecoder
	cx := make([]mq.Context, 1<<16)
	h := 0
	for _, s := range syms {
		e.encodeInt(&iadh, s.H-h, false)
		h = s.H
		e.encodeInt(&iadw, s.W, false)
		e.encodeGeneric(s, 0, nominalAT[0], false, cx)
		e.encodeInt(&iadw, 0, true)
	}
	// Export runs, alternating from "not exported".
	cur, run := false, 0
	for _, x := range export {
		if x != cur {
			e.encodeInt(&iaex, run, false)
			cur, run = x, 0
		}
		run++
	}
	e.encodeInt(&iaex, run, false)
	n := 0
	for _, x := range export {
		if x {
			n++
		}
	}
	var b []byte
	b = binary.BigEndian.AppendUint16(b, 0)
	b = append(b, atBytes(nominalAT[0][:])...)
	b = binary.BigEndian.AppendUint32(b, uint32(n))
	b = binary.BigEndian.AppendUint32(b, uint32(len(syms)))
	return append(b, e.flush()...)
}

func TestTextRegions(t *testing.T) {
	var syms []*Bitmap
	for i := 0; i < 5; i++ {
		syms = append(syms, pattern(5+i*3, 7+i*2, int64(10+i)))
	}
	refined := pattern(12, 9, 99)
	opts := []textOpts{
		{strips: 1, corner: cornerTopLeft},
		{strips: 4, corner: cornerBottomLeft, op: opXor, dsOffset: -2},
		{strips: 2, corner: cornerTopRight, transposed: true, defPixel: 1, op: opAnd},
		{strips: 8, corner: cornerBottomRight, op: opOr, refine: true, rtemplate: 0, rat: [2]point{{-1, -1}, {-1, -1}}},
		{strips: 1, corner: cornerTopLeft, transposed: true, refine: true, rtemplate: 1},
	}
	for k, o := range opts {
		insts := []instance{
			{strip: true, dt: 2, ds: 3, id: 0},
			{ds: 2, id: 1, curt: o.strips - 1},
			{ds: 4, id: 4},
			{strip: true, dt: 5, ds: 1, id: 2, refine: o.refine, rdw: 1, rdh: 2, rdx: -1, rdy: 1, target: refined},
			{ds: 1, id: 3, curt: 0},
			{strip: true, dt: 4, ds: -1, id: 1},
		}
		for i := range insts {
			if insts[i].refine {
				insts[i].target = pattern(syms[insts[i].id].W+insts[i].rdw, syms[insts[i].id].H+insts[i].rdh, 99)
			}
		}
		var w segWriter
		w.add(segPageInfo, nil, pageInfo(90, 80, 0))
		dict := w.add(segSymbolDict, nil, symbolDictSegment(syms, []bool{true, true, true, true, true}))
		e := newEncoder()
		td := &textDecoders{iaid: newIDDecoder(codeLen(len(syms)))}
		region, _ := newBitmap(90, 80)
		region.fill(o.defPixel)
		var grcx []mq.Context
		if o.refine {
			grcx = make([]mq.Context, refineContexts[o.rtemplate])
		}
		encodeText(e, td, grcx, o, syms, insts, region)
		data := regionInfoBytes(90, 80, 0, 0, opOr)
		flags := codeLen(o.strips)<<2 | o.corner<<4 | o.op<<7 | o.defPixel<<9 | (o.dsOffset&0x1F)<<10 | o.rtemplate<<15
		if o.refine {
			flags |= 2
		}
		if o.transposed {
			flags |= 0x40
		}
		data = binary.BigEndian.AppendUint16(data, uint16(flags))
		if o.refine && o.rtemplate == 0 {
			data = append(data, atBytes(o.rat[:])...)
		}
		data = binary.BigEndian.AppendUint32(data, uint32(len(insts)))
		data = append(data, e.flush()...)
		w.add(segTextImm, []int{dict}, data)
		want, _ := newBitmap(90, 80)
		want.compose(region, 0, 0, opOr)
		check(t, testCase{name: fmt.Sprintf("text_%d", k), data: w.out, want: want})
	}
}

// TestSymbolRefinement codes a dictionary whose second symbol refines
// the first and whose third aggregates two instances, exporting the
// last two only.
func TestSymbolRefinement(t *testing.T) {
	base := pattern(9, 11, 1)
	refined := pattern(10, 11, 2)
	e := newEncoder()
	var iadh, iadw, iaex, iaai intDecoder
	gbcx := make([]mq.Context, 1<<10)
	grcx := make([]mq.Context, 1<<10)
	td := &textDecoders{iaid: newIDDecoder(codeLen(3))}
	e.encodeInt(&iadh, 11, false)
	// Symbol 0: generic coded (aggregate of one is refinement; a generic
	// symbol in a refagg dictionary is coded as one instance refining
	// nothing, so code symbol 0 as a refinement of an input symbol).
	e.encodeInt(&iadw, 9, false)
	e.encodeInt(&iaai, 1, false)
	e.encodeID(td.iaid, 0)
	e.encodeInt(&td.iardx, 0, false)
	e.encodeInt(&td.iardy, 0, false)
	e.encodeRefine(base, base, 1, 0, 0, [2]point{}, grcx)
	// Symbol 1: refines symbol 0 (id 1, after the one input symbol).
	e.encodeInt(&iadw, 1, false)
	e.encodeInt(&iaai, 1, false)
	e.encodeID(td.iaid, 1)
	e.encodeInt(&td.iardx, 1, false)
	e.encodeInt(&td.iardy, 0, false)
	e.encodeRefine(refined, base, 1, 1, 0, [2]point{}, grcx)
	// Symbol 2: an aggregate of symbols 1 and 2, side by side.
	e.encodeInt(&iadw, 12, false)
	e.encodeInt(&iaai, 2, false)
	agg, _ := newBitmap(22, 11)
	encodeText(e, td, grcx, textOpts{strips: 1, corner: cornerTopLeft, refine: true, rtemplate: 1}, []*Bitmap{base, base, refined},
		[]instance{{strip: true, dt: 0, ds: 0, id: 1}, {ds: 1, id: 2}}, agg)
	e.encodeInt(&iadw, 0, true)
	for _, r := range []int{2, 2} {
		e.encodeInt(&iaex, r, false)
	}
	_ = gbcx
	var w segWriter
	w.add(segPageInfo, nil, pageInfo(40, 30, 0))
	in := w.add(segSymbolDict, nil, symbolDictSegment([]*Bitmap{base}, []bool{true}))
	var b []byte
	b = binary.BigEndian.AppendUint16(b, 2|1<<10|1<<12) // refagg, template 1, rtemplate 1
	b = append(b, atBytes([]point{{3, -1}})...)
	b = binary.BigEndian.AppendUint32(b, 2)
	b = binary.BigEndian.AppendUint32(b, 3)
	b = append(b, e.flush()...)
	dict := w.add(segSymbolDict, []int{in}, b)
	// A text region drawing the two exported symbols.
	e2 := newEncoder()
	td2 := &textDecoders{iaid: newIDDecoder(1)}
	region, _ := newBitmap(40, 30)
	encodeText(e2, td2, nil, textOpts{strips: 1, corner: cornerTopLeft}, []*Bitmap{refined, agg},
		[]instance{{strip: true, dt: 2, ds: 1, id: 0}, {ds: 2, id: 1}}, region)
	data := regionInfoBytes(40, 30, 0, 0, opOr)
	data = binary.BigEndian.AppendUint16(data, uint16(cornerTopLeft<<4))
	data = binary.BigEndian.AppendUint32(data, 2)
	data = append(data, e2.flush()...)
	w.add(segTextImm, []int{dict}, data)
	check(t, testCase{name: "symbol_refine", data: w.out, want: region})
}

func TestHalftone(t *testing.T) {
	// Four 4x4 patterns of rising density, and a 12 x 9 grid of gray
	// values placed on a rotated lattice.
	pats := make([]*Bitmap, 4)
	coll, _ := newBitmap(16, 4)
	for i := range pats {
		pats[i], _ = newBitmap(4, 4)
		for k := 0; k < i*5; k++ {
			pats[i].set(k%4, k/4%4, 1)
		}
		coll.compose(pats[i], i*4, 0, opOr)
	}
	for _, skip := range []bool{false, true} {
		var w segWriter
		w.add(segPageInfo, nil, pageInfo(60, 50, 0))
		e := newEncoder()
		e.encodeGeneric(coll, 0, [4]point{{-4, 0}, {-3, -1}, {2, -2}, {-2, -2}}, false, make([]mq.Context, 1<<16))
		pd := []byte{0, 4, 4, 0, 0, 0, 3}
		dict := w.add(segPatternDict, nil, append(pd, e.flush()...))
		gw, gh := 12, 9
		gx, gy, rx, ry := 3<<8, -2<<8, 4<<8+64, 1<<8
		vals := make([]int, gw*gh)
		for i := range vals {
			vals[i] = (i*7 + i/gw) % 4
		}
		cell := func(mg, ng int) (int, int) {
			return (gx + mg*ry + ng*rx) >> 8, (gy + mg*rx - ng*ry) >> 8
		}
		var skipBm *Bitmap
		if skip {
			skipBm, _ = newBitmap(gw, gh)
			for mg := 0; mg < gh; mg++ {
				for ng := 0; ng < gw; ng++ {
					x, y := cell(mg, ng)
					if x+4 <= 0 || x >= 60 || y+4 <= 0 || y >= 50 {
						skipBm.set(ng, mg, 1)
					}
				}
			}
		}
		// Gray-coded bit-planes, most significant first.
		e2 := newEncoder()
		cx := make([]mq.Context, 1<<16)
		for j := 1; j >= 0; j-- {
			plane, _ := newBitmap(gw, gh)
			for i, v := range vals {
				g := v ^ v>>1
				if skipBm != nil && skipBm.At(i%gw, i/gw) == 1 {
					continue
				}
				plane.set(i%gw, i/gw, g>>uint(j)&1)
			}
			encodeGenericSkip(e2, plane, skipBm, cx)
		}
		var hb []byte
		hb = append(hb, regionInfoBytes(60, 50, 0, 0, opOr)...)
		flags := byte(0)
		if skip {
			flags |= 8
		}
		hb = append(hb, flags)
		hb = binary.BigEndian.AppendUint32(hb, uint32(gw))
		hb = binary.BigEndian.AppendUint32(hb, uint32(gh))
		hb = binary.BigEndian.AppendUint32(hb, uint32(int32(gx)))
		hb = binary.BigEndian.AppendUint32(hb, uint32(int32(gy)))
		hb = binary.BigEndian.AppendUint16(hb, uint16(rx))
		hb = binary.BigEndian.AppendUint16(hb, uint16(ry))
		hb = append(hb, e2.flush()...)
		w.add(segHalftoneImm, []int{dict}, hb)
		want, _ := newBitmap(60, 50)
		for mg := 0; mg < gh; mg++ {
			for ng := 0; ng < gw; ng++ {
				x, y := cell(mg, ng)
				want.compose(pats[vals[mg*gw+ng]], x, y, opOr)
			}
		}
		check(t, testCase{name: fmt.Sprintf("halftone_%v", skip), data: w.out, want: want})
	}
}

// encodeGenericSkip codes a plane with template 0 and nominal adaptive
// pixels, leaving out skipped pixels. The plane's skipped pixels are 0,
// as the decoder leaves them.
func encodeGenericSkip(e *mqEncoder, bm, skip *Bitmap, cx []mq.Context) {
	for y := 0; y < bm.H; y++ {
		for x := 0; x < bm.W; x++ {
			if skip != nil && skip.At(x, y) == 1 {
				continue
			}
			ctx := 0
			for i, q := range genericTemplates[0] {
				p := q
				if q.x == 100 {
					p = nominalAT[0][q.y]
				}
				ctx |= bm.At(x+p.x, y+p.y) << uint(i)
			}
			e.encode(&cx[ctx], bm.At(x, y))
		}
	}
}

// TestMMR decodes a Group 4 strip from an independent encoder as a
// JBIG2 MMR generic region.
func TestMMR(t *testing.T) {
	data, err := os.ReadFile("../ccitt/testdata/g4_803x211.bin")
	if err != nil {
		t.Fatal(err)
	}
	gz, _ := os.ReadFile("../ccitt/testdata/g4_803x211.gray.gz")
	zr, _ := gzip.NewReader(bytes.NewReader(gz))
	gray, _ := io.ReadAll(zr)
	var w segWriter
	w.add(segPageInfo, nil, pageInfo(803, 211, 0))
	seg := append(regionInfoBytes(803, 211, 0, 0, opOr), 1)
	w.add(segGenericImm, nil, append(seg, data...))
	got, err := Decode(w.out, nil, 1<<24)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's grey decoding is of a BlackIsZero strip: its dark
	// pixels are the codec's white runs, JBIG2's 0.
	diff, ink := 0, 0
	for i, v := range gray {
		want := 0
		if v >= 128 {
			want = 1
		}
		ink += want
		if got.At(i%803, i/803) != want {
			diff++
		}
	}
	if diff != 0 || ink == 0 {
		t.Fatalf("%d pixels differ (%d set)", diff, ink)
	}
}

func TestStripedPage(t *testing.T) {
	// A page of unknown height grows with its stripes.
	a, b := pattern(40, 16, 1), pattern(40, 10, 2)
	var w segWriter
	info := pageInfo(40, 0, 0)
	binary.BigEndian.PutUint32(info[4:], unknownLength)
	binary.BigEndian.PutUint16(info[17:], 0x8000|16)
	w.add(segPageInfo, nil, info)
	w.add(segGenericImm, nil, genericSegment(a, 0, 0, opOr, 0, nominalAT[0], false))
	w.add(segEndOfStripe, nil, binary.BigEndian.AppendUint32(nil, 15))
	w.add(segGenericImm, nil, genericSegment(b, 0, 16, opOr, 0, nominalAT[0], false))
	w.add(segEndOfStripe, nil, binary.BigEndian.AppendUint32(nil, 25))
	want, _ := newBitmap(40, 26)
	want.compose(a, 0, 0, opOr)
	want.compose(b, 0, 16, opOr)
	check(t, testCase{name: "striped", data: w.out, want: want})
}

func TestRejects(t *testing.T) {
	for _, b := range [][]byte{nil, {0, 0, 0, 1}, bytes.Repeat([]byte{0xFF}, 40)} {
		if _, err := Decode(b, nil, 1<<24); err == nil {
			t.Errorf("% x: decoded", b)
		}
	}
	// A page larger than allowed is reported as such.
	var w segWriter
	w.add(segPageInfo, nil, pageInfo(4000, 4000, 0))
	if _, err := Decode(w.out, nil, 1<<20); err != ErrUnsupported {
		t.Errorf("large page: %v", err)
	}
}

func FuzzJBIG2(f *testing.F) {
	huff, _ := huffmanAggregate()
	f.Add(huff)
	if text, _, err := huffmanText(); err == nil {
		f.Add(text)
	}
	var w segWriter
	w.add(segPageInfo, nil, pageInfo(30, 20, 0))
	w.add(segGenericImm, nil, genericSegment(pattern(30, 20, 1), 0, 0, opOr, 0, nominalAT[0], true))
	f.Add(w.out)
	var w2 segWriter
	w2.add(segPageInfo, nil, pageInfo(30, 20, 0))
	dict := w2.add(segSymbolDict, nil, symbolDictSegment([]*Bitmap{pattern(5, 6, 1), pattern(4, 6, 2)}, []bool{true, true}))
	e := newEncoder()
	td := &textDecoders{iaid: newIDDecoder(1)}
	region, _ := newBitmap(30, 20)
	encodeText(e, td, nil, textOpts{strips: 1, corner: cornerTopLeft}, []*Bitmap{pattern(5, 6, 1), pattern(4, 6, 2)},
		[]instance{{strip: true, dt: 1, ds: 1, id: 0}, {ds: 1, id: 1}}, region)
	data := regionInfoBytes(30, 20, 0, 0, opOr)
	data = binary.BigEndian.AppendUint16(data, uint16(cornerTopLeft<<4))
	data = binary.BigEndian.AppendUint32(data, 2)
	w2.add(segTextImm, []int{dict}, append(data, e.flush()...))
	f.Add(w2.out)
	f.Fuzz(func(t *testing.T, b []byte) {
		Decode(b, nil, 1<<20)
	})
}

// TestGlobals splits a symbol dictionary into a globals stream, as PDF
// files store it, and checks the fixture of the same shape the page
// rendering tests use.
func TestGlobals(t *testing.T) {
	syms := []*Bitmap{pattern(6, 8, 1), pattern(9, 8, 2), pattern(5, 8, 3)}
	var g segWriter
	dict := g.add(segSymbolDict, nil, symbolDictSegment(syms, []bool{true, true, true}))
	page := segWriter{num: 1}
	page.add(segPageInfo, nil, pageInfo(48, 24, 0))
	e := newEncoder()
	td := &textDecoders{iaid: newIDDecoder(codeLen(3))}
	want, _ := newBitmap(48, 24)
	encodeText(e, td, nil, textOpts{strips: 1, corner: cornerTopLeft}, syms,
		[]instance{{strip: true, dt: 3, ds: 2, id: 0}, {ds: 3, id: 1}, {ds: 2, id: 2}, {strip: true, dt: 10, ds: 6, id: 1}}, want)
	data := regionInfoBytes(48, 24, 0, 0, opOr)
	data = binary.BigEndian.AppendUint16(data, uint16(cornerTopLeft<<4))
	data = binary.BigEndian.AppendUint32(data, 4)
	page.add(segTextImm, []int{dict}, append(data, e.flush()...))
	if dir := os.Getenv("JBFIXTURE"); dir != "" {
		os.WriteFile(filepath.Join(dir, "globals.jb2"), g.out, 0o644)
		os.WriteFile(filepath.Join(dir, "page.jb2"), page.out, 0o644)
		os.WriteFile(filepath.Join(dir, "page.bits"), want.Data, 0o644)
	}
	got, err := Decode(page.out, g.out, 1<<24)
	if err != nil || !bytes.Equal(got.Data, want.Data) {
		t.Fatalf("decode with globals: %v", err)
	}
	// The committed fixture is this same stream.
	for _, f := range []struct {
		name string
		want []byte
	}{{"globals.jb2", g.out}, {"page.jb2", page.out}, {"page.bits", want.Data}} {
		b, err := os.ReadFile(filepath.Join("testdata", f.name))
		if err != nil || !bytes.Equal(b, f.want) {
			t.Errorf("testdata/%s is out of date", f.name)
		}
	}
}

func TestExtendedTemplate(t *testing.T) {
	moved := [12]point{{-3, 0}, {1, -2}, {-2, -1}, {-1, -2}, {2, -3}, {4, -1},
		{-5, 0}, {-4, 0}, {2, -2}, {3, -1}, {-2, -2}, {-6, -2}}
	for i, at := range [][12]point{nominalExtAT, moved} {
		for _, tpgdon := range []bool{false, true} {
			bm := pattern(70, 33, int64(20+i))
			for x := 0; x < 70; x++ {
				bm.set(x, 10, bm.At(x, 9)) // a typical row
			}
			e := newEncoder()
			e.encodeGenericAT(bm, templateExt, at[:], tpgdon, make([]mq.Context, 1<<16))
			flags := byte(0x10)
			if tpgdon {
				flags |= 8
			}
			var w segWriter
			w.add(segPageInfo, nil, pageInfo(70, 33, 0))
			seg := append(regionInfoBytes(70, 33, 0, 0, opOr), flags)
			seg = append(seg, atBytes(at[:])...)
			w.add(segGenericImm, nil, append(seg, e.flush()...))
			check(t, testCase{name: fmt.Sprintf("ext_%d_%v", i, tpgdon), data: w.out, want: bm})
		}
	}
}

func TestExportList(t *testing.T) {
	syms := []*Bitmap{pattern(5, 6, 1), pattern(4, 6, 2)}
	// Data that ends where the export list starts: the dictionary
	// exports what it defines.
	e := newEncoder()
	var iadh, iadw intDecoder
	cx := make([]mq.Context, 1<<16)
	e.encodeInt(&iadh, 6, false)
	prev := 0
	for _, s := range syms {
		e.encodeInt(&iadw, s.W-prev, false)
		prev = s.W
		e.encodeGeneric(s, 0, nominalAT[0], false, cx)
	}
	e.encodeInt(&iadw, 0, true)
	b := binary.BigEndian.AppendUint16(nil, 0)
	b = append(b, atBytes(nominalAT[0][:])...)
	b = binary.BigEndian.AppendUint32(b, 2)
	b = binary.BigEndian.AppendUint32(b, 2)
	s := &segment{data: append(b, e.flush()...)}
	d := &decoder{byNum: map[int]*segment{}}
	if err := d.symbolDict(s); err != nil || len(s.syms) != 2 {
		t.Fatalf("no export list: %v, %d symbols", err, len(s.syms))
	}
	// Export runs that never move on end in an error, not a loop.
	var iaex intDecoder
	iadh, iadw, cx = intDecoder{}, intDecoder{}, make([]mq.Context, 1<<16)
	e = newEncoder()
	e.encodeInt(&iadh, 6, false)
	prev = 0
	for _, s := range syms {
		e.encodeInt(&iadw, s.W-prev, false)
		prev = s.W
		e.encodeGeneric(s, 0, nominalAT[0], false, cx)
	}
	e.encodeInt(&iadw, 0, true)
	for i := 0; i < 1000; i++ {
		e.encodeInt(&iaex, 0, false)
	}
	binary.BigEndian.PutUint32(b[10:], 1) // one exported: no fallback
	s = &segment{data: append(b, e.flush()...)}
	if err := d.symbolDict(s); err == nil {
		t.Error("endless export runs accepted")
	}
}

func TestRegionWithoutDictionary(t *testing.T) {
	// A text region that names no dictionary draws with the ones decoded
	// before it.
	syms := []*Bitmap{pattern(5, 6, 1), pattern(4, 6, 2)}
	var w segWriter
	w.add(segPageInfo, nil, pageInfo(30, 20, 0))
	w.add(segSymbolDict, nil, symbolDictSegment(syms, []bool{true, true}))
	e := newEncoder()
	td := &textDecoders{iaid: newIDDecoder(1)}
	region, _ := newBitmap(30, 20)
	encodeText(e, td, nil, textOpts{strips: 1, corner: cornerTopLeft}, syms,
		[]instance{{strip: true, dt: 2, ds: 1, id: 1}, {ds: 3, id: 0}}, region)
	seg := append(regionInfoBytes(30, 20, 0, 0, opOr), 0, 0)
	binary.BigEndian.PutUint16(seg[17:], uint16(cornerTopLeft<<4))
	seg = binary.BigEndian.AppendUint32(seg, 2)
	w.add(segTextImm, nil, append(seg, e.flush()...))
	check(t, testCase{name: "no_dictionary", data: w.out, want: region})
}
