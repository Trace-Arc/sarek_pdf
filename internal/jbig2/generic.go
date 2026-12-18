package jbig2

import (
	"github.com/Trace-Arc/sarek_pdf/internal/ccitt"
	"github.com/Trace-Arc/sarek_pdf/internal/mq"
)

// point is a template pixel offset.
type point struct{ x, y int }

// genericParams are the parameters of the generic region decoding
// procedure (6.2.2).
type genericParams struct {
	mmr      bool
	w, h     int
	template int
	tpgdon   bool
	at       [4]point
	extAT    [12]point // the adaptive pixels of templateExt
	skip     *Bitmap
}

// templateExt is template 0 with twelve adaptive pixels (EXTTEMPLATE,
// Figure 3(b)).
const templateExt = 4

// Template pixels of each generic template in context bit order, the
// adaptive pixels standing for -1 (6.2.5.3). Bit 0 is the first entry.
var genericTemplates = [5][]point{
	{{-1, 0}, {-2, 0}, {-3, 0}, {-4, 0}, {100, 0}, {2, -1}, {1, -1}, {0, -1}, {-1, -1}, {-2, -1},
		{100, 1}, {100, 2}, {1, -2}, {0, -2}, {-1, -2}, {100, 3}},
	{{-1, 0}, {-2, 0}, {-3, 0}, {100, 0}, {2, -1}, {1, -1}, {0, -1}, {-1, -1}, {-2, -1},
		{2, -2}, {1, -2}, {0, -2}, {-1, -2}},
	{{-1, 0}, {-2, 0}, {100, 0}, {1, -1}, {0, -1}, {-1, -1}, {-2, -1}, {1, -2}, {0, -2}, {-1, -2}},
	{{-1, 0}, {-2, 0}, {-3, 0}, {-4, 0}, {100, 0}, {1, -1}, {0, -1}, {-1, -1}, {-2, -1}, {-3, -1}},
	{{-1, 0}, {-1, -1}, {0, -1}, {1, -1}, {100, 0}, {100, 1}, {100, 2}, {100, 3}, {100, 4}, {100, 5},
		{100, 6}, {100, 7}, {100, 8}, {100, 9}, {100, 10}, {100, 11}},
}

// nominalExtAT are the nominal positions of templateExt's adaptive
// pixels (Table 5).
var nominalExtAT = [12]point{{-2, 0}, {0, -2}, {-2, -1}, {-1, -2}, {1, -2}, {2, -1},
	{-3, 0}, {-4, 0}, {2, -2}, {3, -1}, {-2, -2}, {-3, -1}}

// nominalAT are the default adaptive pixel positions of each template.
var nominalAT = [4][4]point{
	{{3, -1}, {-3, -1}, {2, -2}, {-2, -2}},
	{{3, -1}},
	{{2, -1}},
	{{2, -1}},
}

// sltpContext is the context the typical prediction bit is decoded in
// (6.2.5.7).
var sltpContext = [5]int{0x9B25, 0x0795, 0x00E5, 0x0195, extSLTP()}

// extSLTP is templateExt's typical prediction context: template 0's,
// whose pixels at their nominal places are the same ones (6.2.5.7).
func extSLTP() int {
	v := map[point]int{}
	for i, t := range genericTemplates[0] {
		if t.x == 100 {
			t = nominalAT[0][t.y]
		}
		v[t] = 0x9B25 >> uint(i) & 1
	}
	ctx := 0
	for i, t := range genericTemplates[templateExt] {
		if t.x == 100 {
			t = nominalExtAT[t.y]
		}
		ctx |= v[t] << uint(i)
	}
	return ctx
}

// genericContexts is the number of contexts of each template.
var genericContexts = [5]int{1 << 16, 1 << 13, 1 << 10, 1 << 10, 1 << 16}

// decodeGeneric runs the generic region decoding procedure (6.2.5) with
// arithmetic decoder dec and contexts cx.
func decodeGeneric(p *genericParams, dec *mq.Decoder, cx []mq.Context) (*Bitmap, error) {
	b, err := newBitmap(p.w, p.h)
	if err != nil {
		return nil, err
	}
	if p.template == 0 && p.at == nominalAT[0] && p.skip == nil {
		decodeT0(b, p.tpgdon, dec, cx)
		return b, nil
	}
	tmpl := genericTemplates[p.template]
	type tp struct{ dx, dy int }
	at := p.at[:]
	if p.template == templateExt {
		at = p.extAT[:]
	}
	pts := make([]tp, len(tmpl))
	for i, t := range tmpl {
		if t.x == 100 {
			pts[i] = tp{at[t.y].x, at[t.y].y}
		} else {
			pts[i] = tp{t.x, t.y}
		}
	}
	ltp := 0
	for y := 0; y < p.h; y++ {
		if p.tpgdon {
			ltp ^= dec.Decode(&cx[sltpContext[p.template]])
			if ltp == 1 {
				if y > 0 {
					copy(b.Data[y*b.Stride:(y+1)*b.Stride], b.Data[(y-1)*b.Stride:y*b.Stride])
				}
				continue
			}
		}
		for x := 0; x < p.w; x++ {
			if p.skip != nil && p.skip.At(x, y) == 1 {
				continue
			}
			ctx := 0
			for i, t := range pts {
				ctx |= b.At(x+t.dx, y+t.dy) << uint(i)
			}
			if dec.Decode(&cx[ctx]) == 1 {
				b.Data[y*b.Stride+x>>3] |= 0x80 >> uint(x&7)
			}
		}
	}
	return b, nil
}

// decodeT0 decodes template 0 with its nominal adaptive pixels, the
// common case, keeping each row's neighbourhood in shift registers. In
// that layout the context bits run in register order: four pixels of
// the current row, seven of the row above (x-3..x+3) and five of the
// row above that (x-2..x+2).
func decodeT0(b *Bitmap, tpgdon bool, dec *mq.Decoder, cx []mq.Context) {
	w, s := b.W, b.Stride
	px := func(row []byte, x int) uint32 {
		if x < 0 || x >= w || row == nil {
			return 0
		}
		return uint32(row[x>>3]>>uint(7-x&7)) & 1
	}
	ltp := 0
	for y := 0; y < b.H; y++ {
		if tpgdon {
			ltp ^= dec.Decode(&cx[sltpContext[0]])
			if ltp == 1 {
				if y > 0 {
					copy(b.Data[y*s:(y+1)*s], b.Data[(y-1)*s:y*s])
				}
				continue
			}
		}
		var r1, r2 []byte
		if y >= 1 {
			r1 = b.Data[(y-1)*s : y*s]
		}
		if y >= 2 {
			r2 = b.Data[(y-2)*s : (y-1)*s]
		}
		cur := b.Data[y*s : (y+1)*s]
		var c0, w1, w2 uint32
		for k := -3; k <= 3; k++ {
			w1 = w1<<1 | px(r1, k)
		}
		for k := -2; k <= 2; k++ {
			w2 = w2<<1 | px(r2, k)
		}
		for x := 0; x < w; x++ {
			ctx := c0&0xF | (w1&0x7F)<<4 | (w2&0x1F)<<11
			bit := uint32(dec.Decode(&cx[ctx]))
			if bit != 0 {
				cur[x>>3] |= 0x80 >> uint(x&7)
			}
			c0 = c0<<1 | bit
			w1 = (w1<<1 | px(r1, x+4)) & 0x7F
			w2 = (w2<<1 | px(r2, x+3)) & 0x1F
		}
	}
}

// decodeMMR decodes a generic region coded with MMR; it returns the
// bitmap and the bytes it took.
func decodeMMR(data []byte, w, h int) (*Bitmap, int, error) {
	b, err := newBitmap(w, h)
	if err != nil {
		return nil, 0, err
	}
	if w == 0 || h == 0 {
		return b, 0, nil
	}
	pix, n, err := ccitt.MMR(data, w, h)
	if err != nil {
		return nil, 0, err
	}
	for y := 0; y < h; y++ {
		row := pix[y*w : y*w+w]
		d := b.Data[y*b.Stride:]
		for x, v := range row {
			if v != 0 {
				d[x>>3] |= 0x80 >> uint(x&7)
			}
		}
	}
	return b, n, nil
}

// refineParams are the parameters of the generic refinement region
// decoding procedure (6.3.2).
type refineParams struct {
	w, h     int
	template int
	ref      *Bitmap
	dx, dy   int
	at       [2]point
	tpgron   bool
}

// Refinement template pixels: offsets in the bitmap being decoded, then
// in the reference (relative to the reference position), in context bit
// order. 100 marks an adaptive pixel (6.3.5.3).
var refineTemplates = [2]struct{ cur, ref []point }{
	{cur: []point{{-1, 0}, {1, -1}, {0, -1}, {100, 0}},
		ref: []point{{1, 1}, {0, 1}, {-1, 1}, {1, 0}, {0, 0}, {-1, 0}, {1, -1}, {0, -1}, {100, 1}}},
	{cur: []point{{-1, 0}, {1, -1}, {0, -1}, {-1, -1}},
		ref: []point{{1, 1}, {0, 1}, {1, 0}, {0, 0}, {-1, 0}, {0, -1}}},
}

var refineContexts = [2]int{1 << 13, 1 << 10}

// decodeRefine runs the generic refinement region decoding procedure
// (6.3.5.6).
func decodeRefine(p *refineParams, dec *mq.Decoder, cx []mq.Context) (*Bitmap, error) {
	b, err := newBitmap(p.w, p.h)
	if err != nil {
		return nil, err
	}
	t := refineTemplates[p.template]
	cur := append([]point(nil), t.cur...)
	ref := append([]point(nil), t.ref...)
	for i, q := range cur {
		if q.x == 100 {
			cur[i] = p.at[q.y]
		}
	}
	for i, q := range ref {
		if q.x == 100 {
			ref[i] = p.at[q.y]
		}
	}
	context := func(x, y int) int {
		ctx := 0
		for i, q := range cur {
			ctx |= b.At(x+q.x, y+q.y) << uint(i)
		}
		rx, ry := x-p.dx, y-p.dy
		for i, q := range ref {
			ctx |= p.ref.At(rx+q.x, ry+q.y) << uint(len(cur)+i)
		}
		return ctx
	}
	// Typical prediction's row bit is coded in the context where only
	// the reference pixel under the one decoded is 1 (Figures 14, 15).
	sltp := 0
	for i, q := range t.ref {
		if q == (point{}) {
			sltp = 1 << uint(len(t.cur)+i)
		}
	}
	ltp := 0
	for y := 0; y < p.h; y++ {
		if p.tpgron {
			ltp ^= dec.Decode(&cx[sltp])
		}
		for x := 0; x < p.w; x++ {
			if ltp == 1 {
				// A pixel whose 3 by 3 reference neighbourhood is all one
				// value takes that value (Figure 16).
				if v, ok := uniform(p.ref, x-p.dx, y-p.dy); ok {
					b.set(x, y, v)
					continue
				}
			}
			if dec.Decode(&cx[context(x, y)]) == 1 {
				b.set(x, y, 1)
			}
		}
	}
	return b, nil
}

// uniform reports whether the 3 by 3 pixels of b centred on (x, y) all
// have one value, and which.
func uniform(b *Bitmap, x, y int) (int, bool) {
	v := b.At(x, y)
	for dy := -1; dy <= 1; dy++ {
		for dx := -1; dx <= 1; dx++ {
			if b.At(x+dx, y+dy) != v {
				return 0, false
			}
		}
	}
	return v, true
}
