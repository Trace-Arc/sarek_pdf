package jbig2

import (
	"encoding/binary"

	"github.com/Trace-Arc/sarek_pdf/internal/mq"
)

// codeLen is ceil(log2(n)).
func codeLen(n int) int {
	l := 0
	for 1<<uint(l) < n {
		l++
	}
	return l
}

func readAT(b []byte, n int) ([4]point, []byte, error) {
	var at [4]point
	if len(b) < 2*n {
		return at, nil, errFormat
	}
	for i := 0; i < n; i++ {
		at[i] = point{int(int8(b[2*i])), int(int8(b[2*i+1]))}
	}
	return at, b[2*n:], nil
}

// symbolDict decodes a symbol dictionary segment (7.4.2, 6.5).
func (d *decoder) symbolDict(s *segment) error {
	b := s.data
	if len(b) < 2 {
		return errFormat
	}
	flags := binary.BigEndian.Uint16(b)
	b = b[2:]
	huff, refagg := flags&1 != 0, flags&2 != 0
	ctxUsed, ctxRetained := flags&0x100 != 0, flags&0x200 != 0
	tmpl, rtmpl := int(flags>>10)&3, int(flags>>12)&1
	var at, rat [4]point
	var err error
	if !huff {
		n := 1
		if tmpl == 0 {
			n = 4
		}
		if at, b, err = readAT(b, n); err != nil {
			return err
		}
	}
	if refagg && rtmpl == 0 {
		if rat, b, err = readAT(b, 2); err != nil {
			return err
		}
	}
	if len(b) < 8 {
		return errFormat
	}
	numEx, numNew := int(binary.BigEndian.Uint32(b)), int(binary.BigEndian.Uint32(b[4:]))
	b = b[8:]
	if numNew > maxSymbols || numEx > maxSymbols {
		return errFormat
	}
	var in []*Bitmap
	dicts := d.referred(s, segSymbolDict)
	for _, sd := range dicts {
		in = append(in, sd.syms...)
	}
	if len(in) > maxSymbols {
		return errFormat
	}
	numSyms := len(in) + numNew
	var gbcx, grcx []mq.Context
	if !huff {
		gbcx = make([]mq.Context, genericContexts[tmpl])
	}
	if refagg {
		grcx = make([]mq.Context, refineContexts[rtmpl])
	}
	if ctxUsed && len(dicts) > 0 {
		last := dicts[len(dicts)-1]
		if last.retained && last.sdTemplate == tmpl && len(last.gbcx) == len(gbcx) {
			copy(gbcx, last.gbcx)
			if refagg && last.sdRefTmpl == rtmpl && len(last.grcx) == len(grcx) {
				copy(grcx, last.grcx)
			}
		}
	}
	tp := &textParams{spend: d.spend, strips: 1, refcorner: cornerTopLeft, refine: true,
		rtemplate: rtmpl, rat: [2]point{rat[0], rat[1]}}

	// The fields of the dictionary, read from one of the two codings.
	var (
		dh, agg, exRun func() (int, error)
		dw             func() (int, bool, error)
		text           textCoder
		refineOne      func(syms []*Bitmap, w, h int) (*Bitmap, error)
		dec            *mq.Decoder
		r              *bitReader
		bmT            *huffTable
	)
	if huff {
		r = &bitReader{b: b}
		tc := d.tableChooser(s)
		dhT, err := tc.pick(int(flags>>2)&3, 4, 5)
		if err != nil {
			return err
		}
		dwT, err := tc.pick(int(flags>>4)&3, 2, 3)
		if err != nil {
			return err
		}
		if bmT, err = tc.pick(int(flags>>6&1)*3, 1); err != nil {
			return err
		}
		aggT, err := tc.pick(int(flags>>7&1)*3, 1)
		if err != nil {
			return err
		}
		dh = func() (int, error) { return dhT.value(r) }
		dw = func() (int, bool, error) { return dwT.decode(r) }
		agg = func() (int, error) { return aggT.value(r) }
		exRun = func() (int, error) { return stdTables[1].value(r) }
		// Refinement and aggregation (6.5.8.2): fixed-length symbol IDs
		// and the tables of Table 17.
		h := &huffText{r: r, fs: stdTables[6], ds: stdTables[8], dt: stdTables[11],
			rdw: stdTables[15], rdh: stdTables[15], rdx: stdTables[15], rdy: stdTables[15],
			rsize: stdTables[1], idBits: max(codeLen(numSyms), 1), grcx: grcx}
		text = h
		refineOne = func(syms []*Bitmap, w, ht int) (*Bitmap, error) {
			id, err := h.symbolID()
			if err != nil {
				return nil, err
			}
			var v [3]int
			for i, t := range [3]*huffTable{stdTables[15], stdTables[15], stdTables[1]} {
				if v[i], err = t.value(r); err != nil {
					return nil, err
				}
			}
			data, err := h.bitmapData(v[2])
			if err != nil {
				return nil, err
			}
			if id >= len(syms) {
				return nil, errFormat
			}
			return decodeRefine(&refineParams{w: w, h: ht, template: rtmpl, ref: syms[id],
				dx: v[0], dy: v[1], at: tp.rat}, mq.NewDecoder(data), grcx)
		}
	} else {
		dec = mq.NewDecoder(b)
		var iadh, iadw, iaex, iaai intDecoder
		value := func(id *intDecoder) func() (int, error) {
			return func() (int, error) {
				v, ok := id.decode(dec)
				if !ok {
					return 0, errFormat
				}
				return v, nil
			}
		}
		dh, agg, exRun = value(&iadh), value(&iaai), value(&iaex)
		dw = func() (int, bool, error) {
			v, ok := iadw.decode(dec)
			return v, ok, nil
		}
		td := &textDecoders{iaid: newIDDecoder(codeLen(numSyms))}
		text = &arithText{dec: dec, td: td, grcx: grcx}
		refineOne = func(syms []*Bitmap, w, h int) (*Bitmap, error) {
			id := td.iaid.decode(dec)
			rdx, ok1 := td.iardx.decode(dec)
			rdy, ok2 := td.iardy.decode(dec)
			if !ok1 || !ok2 || id >= len(syms) {
				return nil, errFormat
			}
			return decodeRefine(&refineParams{w: w, h: h, template: rtmpl, ref: syms[id],
				dx: rdx, dy: rdy, at: tp.rat}, dec, grcx)
		}
	}

	syms := append(make([]*Bitmap, 0, numSyms), in...)
	height := 0
	for len(syms) < numSyms {
		v, err := dh()
		if err != nil {
			return err
		}
		height += v
		if height < 0 || height > 1<<16 {
			return errFormat
		}
		width, total, first := 0, 0, len(syms)
		var widths []int
		for {
			v, ok, err := dw()
			if err != nil {
				return err
			}
			if !ok {
				break // end of the height class
			}
			if len(syms) >= numSyms {
				return errFormat
			}
			width += v
			if width < 0 || width > 1<<16 || width*height > maxRegionPixels {
				return errFormat
			}
			if err := d.spend(64 + width*height); err != nil {
				return err
			}
			if huff && !refagg {
				// The bitmaps follow the height class (6.5.9).
				total += width
				if total > 1<<24 {
					return errFormat
				}
				widths = append(widths, width)
				syms = append(syms, nil)
				continue
			}
			var bm *Bitmap
			if !refagg {
				bm, err = decodeGeneric(&genericParams{w: width, h: height, template: tmpl, at: at}, dec, gbcx)
			} else {
				bm, err = d.aggregate(agg, text, refineOne, tp, syms, width, height)
			}
			if err != nil {
				return err
			}
			syms = append(syms, bm)
		}
		if huff && !refagg {
			if err := collective(r, bmT, syms[first:], widths, total, height); err != nil {
				return err
			}
		}
	}
	s.syms, err = exports(exRun, syms, numEx)
	if err != nil {
		if numEx != numNew {
			return err
		}
		// No export list can be read, as when the data ends where it
		// would start: a dictionary exporting as many symbols as it
		// defines exports those.
		s.syms = syms[len(in):]
	}
	if ctxRetained {
		s.retained, s.gbcx, s.grcx, s.sdTemplate, s.sdRefTmpl = true, gbcx, grcx, tmpl, rtmpl
	}
	return nil
}

// aggregate decodes a symbol coded by refinement and aggregation
// (6.5.8.2): a text region of the symbols so far, or one refined symbol.
func (d *decoder) aggregate(agg func() (int, error), text textCoder,
	refineOne func([]*Bitmap, int, int) (*Bitmap, error), tp *textParams, syms []*Bitmap, w, h int) (*Bitmap, error) {
	inst, err := agg()
	if err != nil {
		return nil, err
	}
	if inst < 1 || inst > maxRegionInstances {
		return nil, errFormat
	}
	if inst == 1 {
		return refineOne(syms, w, h)
	}
	p := *tp
	p.w, p.h, p.numInst, p.syms = w, h, inst, syms
	return decodeText(&p, text)
}

// collective decodes a height class collective bitmap (6.5.9) into the
// height class's symbols.
func collective(r *bitReader, sizeT *huffTable, out []*Bitmap, widths []int, total, height int) error {
	size, err := sizeT.value(r)
	if err != nil {
		return err
	}
	r.align()
	off := r.offset()
	var all *Bitmap
	if size == 0 {
		// Stored uncompressed, rows padded to bytes.
		if all, err = newBitmap(total, height); err != nil {
			return err
		}
		n := all.Stride * height
		if err := r.skip(n); err != nil {
			return err
		}
		copy(all.Data, r.b[off:off+n])
	} else {
		if err := r.skip(size); err != nil {
			return err
		}
		if all, _, err = decodeMMR(r.b[off:off+size], total, height); err != nil {
			return err
		}
	}
	x := 0
	for i, w := range widths {
		bm, err := newBitmap(w, height)
		if err != nil {
			return err
		}
		bm.compose(all, -x, 0, opReplace)
		out[i] = bm
		x += w
	}
	return nil
}

// exports decodes which of the input and new symbols a dictionary
// exports (6.5.10): runs alternately not exported and exported.
func exports(run func() (int, error), syms []*Bitmap, numEx int) ([]*Bitmap, error) {
	out := make([]*Bitmap, 0, min(numEx, len(syms)))
	cur := false
	// Every run but an empty one moves on, so more runs than twice the
	// symbols cannot be valid.
	for i, runs := 0, 0; i < len(syms); runs++ {
		n, err := run()
		if err != nil {
			return nil, err
		}
		if n < 0 || n > len(syms)-i || runs > 2*len(syms)+1 {
			return nil, errFormat
		}
		if cur {
			out = append(out, syms[i:i+n]...)
		}
		i += n
		cur = !cur
	}
	return out, nil
}

// patternDict decodes a pattern dictionary segment (7.4.4, 6.7).
func (d *decoder) patternDict(s *segment) error {
	b := s.data
	if len(b) < 7 {
		return errFormat
	}
	flags := b[0]
	pw, ph := int(b[1]), int(b[2])
	graymax := int(binary.BigEndian.Uint32(b[3:]))
	b = b[7:]
	n := graymax + 1
	if pw == 0 || ph == 0 || graymax >= 1<<16 || n*pw*ph > maxRegionPixels {
		return errFormat
	}
	if err := d.spend(n * pw * ph); err != nil {
		return err
	}
	var all *Bitmap
	var err error
	if flags&1 != 0 {
		all, _, err = decodeMMR(b, n*pw, ph)
	} else {
		tmpl := int(flags>>1) & 3
		p := &genericParams{w: n * pw, h: ph, template: tmpl,
			at: [4]point{{-pw, 0}, {-3, -1}, {2, -2}, {-2, -2}}}
		all, err = decodeGeneric(p, mq.NewDecoder(b), make([]mq.Context, genericContexts[tmpl]))
	}
	if err != nil {
		return err
	}
	s.pats = make([]*Bitmap, n)
	for i := range s.pats {
		pat, _ := newBitmap(pw, ph)
		pat.compose(all, -i*pw, 0, opReplace)
		s.pats[i] = pat
	}
	return nil
}

// halftoneRegion decodes a halftone region segment (7.4.5, 6.6).
func (d *decoder) halftoneRegion(s *segment, ri regionInfo, b []byte) (*Bitmap, error) {
	if len(b) < 21 {
		return nil, errFormat
	}
	flags := b[0]
	mmr := flags&1 != 0
	tmpl := int(flags>>1) & 3
	enableSkip := flags&8 != 0
	op := int(flags>>4) & 7
	defPixel := int(flags>>7) & 1
	gw := int(binary.BigEndian.Uint32(b[1:]))
	gh := int(binary.BigEndian.Uint32(b[5:]))
	gx := int(int32(binary.BigEndian.Uint32(b[9:])))
	gy := int(int32(binary.BigEndian.Uint32(b[13:])))
	rx := int(binary.BigEndian.Uint16(b[17:]))
	ry := int(binary.BigEndian.Uint16(b[19:]))
	b = b[21:]
	dicts := d.referred(s, segPatternDict)
	if len(dicts) == 0 || len(dicts[0].pats) == 0 {
		return nil, errFormat
	}
	pats := dicts[0].pats
	if gw <= 0 || gh <= 0 || gw > 1<<24/gh {
		return nil, errFormat
	}
	bm, err := newBitmap(ri.w, ri.h)
	if err != nil {
		return nil, err
	}
	bm.fill(defPixel)
	pw, ph := pats[0].W, pats[0].H
	cell := func(mg, ng int) (int, int) {
		return (gx + mg*ry + ng*rx) >> 8, (gy + mg*rx - ng*ry) >> 8
	}
	var skip *Bitmap
	if enableSkip {
		skip, _ = newBitmap(gw, gh)
		for mg := 0; mg < gh; mg++ {
			for ng := 0; ng < gw; ng++ {
				x, y := cell(mg, ng)
				if x+pw <= 0 || x >= ri.w || y+ph <= 0 || y >= ri.h {
					skip.set(ng, mg, 1)
				}
			}
		}
	}
	if err := d.spend(gw * gh * (codeLen(len(pats)) + pw*ph + 16)); err != nil {
		return nil, err
	}
	vals, err := grayDecode(b, mmr, gw, gh, codeLen(len(pats)), tmpl, skip)
	if err != nil {
		return nil, err
	}
	for mg := 0; mg < gh; mg++ {
		for ng := 0; ng < gw; ng++ {
			x, y := cell(mg, ng)
			v := min(int(vals[mg*gw+ng]), len(pats)-1)
			bm.compose(pats[v], x, y, op)
		}
	}
	return bm, nil
}

// grayDecode is the gray-scale image decoding procedure (C.5): bpp
// Gray-coded bit-planes, most significant first.
func grayDecode(b []byte, mmr bool, w, h, bpp, tmpl int, skip *Bitmap) ([]uint32, error) {
	vals := make([]uint32, w*h)
	if bpp == 0 {
		return vals, nil
	}
	if bpp > 16 {
		return nil, errFormat
	}
	at := nominalAT[tmpl]
	var dec *mq.Decoder
	var cx []mq.Context
	if !mmr {
		dec = mq.NewDecoder(b)
		cx = make([]mq.Context, genericContexts[tmpl])
	}
	var prev *Bitmap
	for j := bpp - 1; j >= 0; j-- {
		var plane *Bitmap
		var err error
		if mmr {
			var n int
			plane, n, err = decodeMMR(b, w, h)
			if err == nil {
				b = b[min(n, len(b)):]
			}
		} else {
			plane, err = decodeGeneric(&genericParams{w: w, h: h, template: tmpl, at: at, skip: skip}, dec, cx)
		}
		if err != nil {
			return nil, err
		}
		if prev != nil {
			for i := range plane.Data {
				plane.Data[i] ^= prev.Data[i]
			}
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				vals[y*w+x] |= uint32(plane.At(x, y)) << uint(j)
			}
		}
		prev = plane
	}
	return vals, nil
}
