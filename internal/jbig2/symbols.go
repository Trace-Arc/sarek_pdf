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
	if flags&1 != 0 {
		return ErrUnsupported // Huffman coding
	}
	refagg := flags&2 != 0
	ctxUsed, ctxRetained := flags&0x100 != 0, flags&0x200 != 0
	tmpl, rtmpl := int(flags>>10)&3, int(flags>>12)&1
	n := 1
	if tmpl == 0 {
		n = 4
	}
	at, b, err := readAT(b, n)
	if err != nil {
		return err
	}
	var rat [4]point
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
	gbcx := make([]mq.Context, genericContexts[tmpl])
	var grcx []mq.Context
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
	dec := mq.NewDecoder(b)
	var iadh, iadw, iaex, iaai intDecoder
	td := &textDecoders{iaid: newIDDecoder(codeLen(len(in) + numNew))}
	syms := append(make([]*Bitmap, 0, len(in)+numNew), in...)
	height := 0
	for len(syms) < len(in)+numNew {
		dh, ok := iadh.decode(dec)
		if !ok {
			return errFormat
		}
		height += dh
		if height < 0 || height > 1<<16 {
			return errFormat
		}
		width := 0
		for {
			dw, ok := iadw.decode(dec)
			if !ok {
				break // end of the height class
			}
			if len(syms) >= len(in)+numNew {
				return errFormat
			}
			width += dw
			if width < 0 || width > 1<<16 || width*height > maxRegionPixels {
				return errFormat
			}
			if err := d.spend(64 + width*height); err != nil {
				return err
			}
			var bm *Bitmap
			switch {
			case !refagg:
				bm, err = decodeGeneric(&genericParams{w: width, h: height, template: tmpl, at: at}, dec, gbcx)
			default:
				inst, ok := iaai.decode(dec)
				if !ok || inst < 1 || inst > maxRegionInstances {
					return errFormat
				}
				if inst > 1 {
					bm, err = decodeText(&textParams{spend: d.spend, w: width, h: height, numInst: inst, strips: 1,
						refcorner: cornerTopLeft, refine: true, rtemplate: rtmpl, rat: [2]point{rat[0], rat[1]},
						syms: syms}, dec, td, grcx)
				} else {
					id := td.iaid.decode(dec)
					rdx, ok1 := td.iardx.decode(dec)
					rdy, ok2 := td.iardy.decode(dec)
					if !ok1 || !ok2 || id >= len(syms) {
						return errFormat
					}
					bm, err = decodeRefine(&refineParams{w: width, h: height, template: rtmpl, ref: syms[id],
						dx: rdx, dy: rdy, at: [2]point{rat[0], rat[1]}}, dec, grcx)
				}
			}
			if err != nil {
				return err
			}
			syms = append(syms, bm)
		}
	}
	// Which of the input and new symbols the dictionary exports: runs
	// alternately not exported and exported (6.5.10).
	exported := make([]*Bitmap, 0, numEx)
	cur := false
	for i := 0; i < len(syms); {
		run, ok := iaex.decode(dec)
		if !ok || run < 0 || run > len(syms)-i {
			return errFormat
		}
		if cur {
			exported = append(exported, syms[i:i+run]...)
		}
		i += run
		cur = !cur
	}
	s.syms = exported
	if ctxRetained {
		s.retained, s.gbcx, s.grcx, s.sdTemplate, s.sdRefTmpl = true, gbcx, grcx, tmpl, rtmpl
	}
	return nil
}

// Reference corners of a text region (7.4.3.1.1).
const (
	cornerBottomLeft = iota
	cornerTopLeft
	cornerBottomRight
	cornerTopRight
)

// textParams are the parameters of the text region decoding procedure
// (6.4.2).
type textParams struct {
	spend      func(int) error
	w, h       int
	numInst    int
	strips     int
	refcorner  int
	transposed bool
	op         int
	defPixel   int
	dsOffset   int
	refine     bool
	rtemplate  int
	rat        [2]point
	syms       []*Bitmap
}

// decodeText runs the text region decoding procedure (6.4.5).
func decodeText(p *textParams, dec *mq.Decoder, td *textDecoders, grcx []mq.Context) (*Bitmap, error) {
	bm, err := newBitmap(p.w, p.h)
	if err != nil {
		return nil, err
	}
	bm.fill(p.defPixel)
	v, ok := td.iadt.decode(dec)
	if !ok {
		return nil, errFormat
	}
	stript := -v * p.strips
	firsts := 0
	for n := 0; n < p.numInst; {
		dt, ok := td.iadt.decode(dec)
		if !ok {
			return nil, errFormat
		}
		stript += dt * p.strips
		first := true
		curs := 0
		for {
			if first {
				dfs, ok := td.iafs.decode(dec)
				if !ok {
					return nil, errFormat
				}
				firsts += dfs
				curs = firsts
				first = false
			} else {
				ids, ok := td.iads.decode(dec)
				if !ok {
					break // end of the strip
				}
				curs += ids + p.dsOffset
			}
			if n >= maxRegionInstances {
				return nil, errFormat
			}
			if err := p.spend(64); err != nil {
				return nil, err
			}
			curt := 0
			if p.strips != 1 {
				curt, _ = td.iait.decode(dec)
			}
			t := stript + curt
			id := td.iaid.decode(dec)
			if id < 0 || id >= len(p.syms) {
				return nil, errFormat
			}
			ib := p.syms[id]
			if p.refine {
				if ri, _ := td.iari.decode(dec); ri != 0 {
					rdw, _ := td.iardw.decode(dec)
					rdh, _ := td.iardh.decode(dec)
					rdx, _ := td.iardx.decode(dec)
					rdy, _ := td.iardy.decode(dec)
					if err := p.spend(2 * (ib.W + rdw) * (ib.H + rdh)); err != nil {
						return nil, err
					}
					ib, err = decodeRefine(&refineParams{w: ib.W + rdw, h: ib.H + rdh, template: p.rtemplate,
						ref: ib, dx: rdw>>1 + rdx, dy: rdh>>1 + rdy, at: p.rat}, dec, grcx)
					if err != nil {
						return nil, err
					}
				}
			}
			wi, hi := ib.W, ib.H
			right := p.refcorner == cornerTopRight || p.refcorner == cornerBottomRight
			bottom := p.refcorner == cornerBottomLeft || p.refcorner == cornerBottomRight
			if !p.transposed && right {
				curs += wi - 1
			} else if p.transposed && bottom {
				curs += hi - 1
			}
			s := curs
			var x, y int
			if !p.transposed {
				x, y = s, t
				if right {
					x = s - wi + 1
				}
				if bottom {
					y = t - hi + 1
				}
			} else {
				x, y = t, s
				if right {
					x = t - wi + 1
				}
				if bottom {
					y = s - hi + 1
				}
			}
			bm.compose(ib, x, y, p.op)
			if !p.transposed && !right {
				curs += wi - 1
			} else if p.transposed && !bottom {
				curs += hi - 1
			}
			n++
		}
	}
	return bm, nil
}

// textRegion decodes a text region segment (7.4.3).
func (d *decoder) textRegion(s *segment, ri regionInfo, b []byte) (*Bitmap, error) {
	if len(b) < 2 {
		return nil, errFormat
	}
	flags := binary.BigEndian.Uint16(b)
	b = b[2:]
	if flags&1 != 0 {
		return nil, ErrUnsupported // Huffman coding
	}
	p := &textParams{spend: d.spend, w: ri.w, h: ri.h,
		refine:     flags&2 != 0,
		strips:     1 << uint(flags>>2&3),
		refcorner:  int(flags>>4) & 3,
		transposed: flags&0x40 != 0,
		op:         int(flags>>7) & 3,
		defPixel:   int(flags>>9) & 1,
		dsOffset:   int(flags>>10) & 0x1F,
		rtemplate:  int(flags>>15) & 1,
	}
	if p.dsOffset >= 16 {
		p.dsOffset -= 32
	}
	if p.refine && p.rtemplate == 0 {
		at, rest, err := readAT(b, 2)
		if err != nil {
			return nil, err
		}
		p.rat, b = [2]point{at[0], at[1]}, rest
	}
	if len(b) < 4 {
		return nil, errFormat
	}
	p.numInst = int(binary.BigEndian.Uint32(b))
	b = b[4:]
	if p.numInst > maxRegionInstances {
		return nil, errFormat
	}
	for _, sd := range d.referred(s, segSymbolDict) {
		p.syms = append(p.syms, sd.syms...)
	}
	td := &textDecoders{iaid: newIDDecoder(codeLen(len(p.syms)))}
	var grcx []mq.Context
	if p.refine {
		grcx = make([]mq.Context, refineContexts[p.rtemplate])
	}
	return decodeText(p, mq.NewDecoder(b), td, grcx)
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
