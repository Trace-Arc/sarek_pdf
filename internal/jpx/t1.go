package jpx

import "github.com/Trace-Arc/sarek_pdf/internal/mq"

// Coefficient state bits.
const (
	fSig   = 1 // significant
	fNeg   = 2 // negative
	fVisit = 4 // coded in this bit-plane's significance pass
	fRef   = 8 // refined at least once
)

// Contexts (Annex D): 0-8 significance, 9-13 sign, 14-16 refinement,
// 17 run-length, 18 uniform.
const (
	ctxSign    = 9
	ctxRef     = 14
	ctxRun     = 17
	ctxUniform = 18
)

// zcTable maps an orientation and the counts of significant horizontal
// (0-2), vertical (0-2) and diagonal (0-4) neighbours to a significance
// context (Table D.1).
var zcTable [3][45]uint8

func init() {
	for h := 0; h <= 2; h++ {
		for v := 0; v <= 2; v++ {
			for d := 0; d <= 4; d++ {
				i := h*15 + v*5 + d
				zcTable[0][i] = zcHV(h, v, d)
				zcTable[1][i] = zcHV(v, h, d)
				zcTable[2][i] = zcDiag(h+v, d)
			}
		}
	}
}

// zcHV is the context for the LL and LH subbands; HL swaps h and v.
func zcHV(h, v, d int) uint8 {
	switch {
	case h == 2:
		return 8
	case h == 1 && v >= 1:
		return 7
	case h == 1 && d >= 1:
		return 6
	case h == 1:
		return 5
	case v == 2:
		return 4
	case v == 1:
		return 3
	case d >= 2:
		return 2
	case d == 1:
		return 1
	}
	return 0
}

func zcDiag(hv, d int) uint8 {
	switch {
	case d >= 3:
		return 8
	case d == 2 && hv >= 1:
		return 7
	case d == 2:
		return 6
	case d == 1 && hv >= 2:
		return 5
	case d == 1 && hv == 1:
		return 4
	case d == 1:
		return 3
	case hv >= 2:
		return 2
	case hv == 1:
		return 1
	}
	return 0
}

// signTable maps the horizontal and vertical sign contributions (each
// -1, 0 or 1, offset by 1) to a context and the bit to flip (Table D.3).
var signTable = [3][3]struct{ ctx, xor uint8 }{
	{{13, 1}, {12, 1}, {11, 1}}, // H -1: V -1, 0, 1
	{{10, 1}, {9, 0}, {10, 0}},  // H 0
	{{11, 0}, {12, 0}, {13, 0}}, // H 1
}

// t1 decodes code-blocks; one is reused across the blocks of a tile.
type t1 struct {
	w, h   int
	stride int
	flags  []uint8
	mag    []int32
	ctx    [19]mq.Context
	dec    mq.Decoder
	raw    rawBits
	orient int
	causal bool
	useRaw bool
}

func (t *t1) resetContexts() {
	for i := range t.ctx {
		t.ctx[i] = mq.Context{}
	}
	t.ctx[0].I = 4
	t.ctx[ctxRun].I = 3
	t.ctx[ctxUniform].I = 46
}

// rawBits reads the uncoded segments of the bypass mode: bits most
// significant first, with a 0 bit stuffed after each 0xFF.
type rawBits struct {
	b    []byte
	pos  int
	cur  byte
	n    int
	prev bool
}

func (r *rawBits) reset(b []byte) { *r = rawBits{b: b} }

func (r *rawBits) bit() int {
	if r.n == 0 {
		r.cur = 0xFF
		if r.pos < len(r.b) {
			r.cur = r.b[r.pos]
		}
		r.pos++
		r.n = 8
		if r.prev {
			r.n = 7
		}
		r.prev = r.cur == 0xFF
	}
	r.n--
	return int(r.cur>>uint(r.n)) & 1
}

func (t *t1) decodeBit(cx int) int {
	return t.dec.Decode(&t.ctx[cx])
}

// neighbours counts the significant neighbours of coefficient i; in the
// causal mode a stripe's last row does not look at the stripe below.
func (t *t1) neighbours(i int, last bool) (h, v, d int) {
	f, s := t.flags, t.stride
	h = int(f[i-1]&fSig) + int(f[i+1]&fSig)
	v = int(f[i-s] & fSig)
	d = int(f[i-s-1]&fSig) + int(f[i-s+1]&fSig)
	if !last {
		v += int(f[i+s] & fSig)
		d += int(f[i+s-1]&fSig) + int(f[i+s+1]&fSig)
	}
	return
}

func (t *t1) zc(i int, last bool) int {
	h, v, d := t.neighbours(i, last)
	return int(zcTable[t.orient][h*15+v*5+d])
}

func contrib(f uint8) int {
	if f&fSig == 0 {
		return 0
	}
	if f&fNeg != 0 {
		return -1
	}
	return 1
}

// sign reads the sign of a coefficient becoming significant.
func (t *t1) sign(i int, last bool) uint8 {
	if t.useRaw {
		return uint8(t.raw.bit())
	}
	f, s := t.flags, t.stride
	hc := max(-1, min(1, contrib(f[i-1])+contrib(f[i+1])))
	vs := contrib(f[i-s])
	if !last {
		vs += contrib(f[i+s])
	}
	vc := max(-1, min(1, vs))
	e := signTable[hc+1][vc+1]
	return uint8(t.decodeBit(int(e.ctx))) ^ e.xor
}

func (t *t1) setSig(i, j int, neg uint8, one int32) {
	t.flags[i] |= fSig | neg*fNeg
	t.mag[j] |= one
}

// sigPass is the significance propagation pass of bit-plane p.
func (t *t1) sigPass(p int) {
	one := int32(1) << p
	for y0 := 0; y0 < t.h; y0 += 4 {
		ye := min(y0+4, t.h)
		for x := 0; x < t.w; x++ {
			for y := y0; y < ye; y++ {
				i := (y+1)*t.stride + x + 1
				if t.flags[i]&fSig != 0 {
					continue
				}
				last := t.causal && y == y0+3
				h, v, d := t.neighbours(i, last)
				if h+v+d == 0 {
					continue
				}
				t.flags[i] |= fVisit
				var bit int
				if t.useRaw {
					bit = t.raw.bit()
				} else {
					bit = t.decodeBit(int(zcTable[t.orient][h*15+v*5+d]))
				}
				if bit == 1 {
					t.setSig(i, y*t.w+x, t.sign(i, last), one)
				}
			}
		}
	}
}

// refPass is the magnitude refinement pass of bit-plane p.
func (t *t1) refPass(p int) {
	one := int32(1) << p
	for y0 := 0; y0 < t.h; y0 += 4 {
		ye := min(y0+4, t.h)
		for x := 0; x < t.w; x++ {
			for y := y0; y < ye; y++ {
				i := (y+1)*t.stride + x + 1
				f := t.flags[i]
				if f&(fSig|fVisit) != fSig {
					continue
				}
				var bit int
				if t.useRaw {
					bit = t.raw.bit()
				} else {
					cx := ctxRef + 2
					if f&fRef == 0 {
						cx = ctxRef
						if h, v, d := t.neighbours(i, t.causal && y == y0+3); h+v+d > 0 {
							cx = ctxRef + 1
						}
					}
					bit = t.decodeBit(cx)
				}
				if bit == 1 {
					t.mag[y*t.w+x] |= one
				}
				t.flags[i] |= fRef
			}
		}
	}
}

// cleanupPass is the cleanup pass of bit-plane p.
func (t *t1) cleanupPass(p int, segSymbols bool) {
	one := int32(1) << p
	s := t.stride
	for y0 := 0; y0 < t.h; y0 += 4 {
		ye := min(y0+4, t.h)
		for x := 0; x < t.w; x++ {
			y := y0
			if ye-y0 == 4 && t.runnable(x, y0) {
				if t.decodeBit(ctxRun) == 0 {
					continue
				}
				r := t.decodeBit(ctxUniform) << 1
				r |= t.decodeBit(ctxUniform)
				y = y0 + r
				i := (y+1)*s + x + 1
				t.setSig(i, y*t.w+x, t.sign(i, t.causal && y == y0+3), one)
				y++
			}
			for ; y < ye; y++ {
				i := (y+1)*s + x + 1
				if t.flags[i]&(fSig|fVisit) != 0 {
					continue
				}
				last := t.causal && y == y0+3
				if t.decodeBit(t.zc(i, last)) == 1 {
					t.setSig(i, y*t.w+x, t.sign(i, last), one)
				}
			}
		}
	}
	if segSymbols {
		for k := 0; k < 4; k++ {
			t.decodeBit(ctxUniform)
		}
	}
	for i := range t.flags {
		t.flags[i] &^= fVisit
	}
}

// runnable reports whether the column of four at (x, y0) is coded in
// run-length mode: none significant or coded yet, and no significant
// neighbours.
func (t *t1) runnable(x, y0 int) bool {
	for y := y0; y < y0+4; y++ {
		i := (y+1)*t.stride + x + 1
		if t.flags[i]&(fSig|fVisit) != 0 {
			return false
		}
		if h, v, d := t.neighbours(i, t.causal && y == y0+3); h+v+d != 0 {
			return false
		}
	}
	return true
}

// decode decodes a code-block's passes into t.mag and the sign flags.
// It returns the bit-plane of its last pass (-1 if none was decoded)
// and whether that pass was a significance pass, after which the
// coefficients significant before it are known only to the plane above.
func (t *t1) decode(cb *codeblock, b *band, style byte) (int, bool) {
	t.w, t.h = cb.x1-cb.x0, cb.y1-cb.y0
	t.stride = t.w + 2
	n := t.stride * (t.h + 2)
	if cap(t.flags) < n {
		t.flags = make([]uint8, n)
	}
	t.flags = t.flags[:n]
	clear(t.flags)
	if cap(t.mag) < t.w*t.h {
		t.mag = make([]int32, t.w*t.h)
	}
	t.mag = t.mag[:t.w*t.h]
	clear(t.mag)
	switch b.kind {
	case 1:
		t.orient = 1
	case 3:
		t.orient = 2
	default:
		t.orient = 0
	}
	t.causal = style&cbCausal != 0
	t.resetContexts()
	p := b.mb - 1 - cb.zb
	if p < 0 || p > 30 {
		return -1, false
	}
	kind := 2 // the first pass is a cleanup pass
	last, lastSig := -1, false
	for _, sg := range cb.segs {
		t.useRaw = sg.raw
		if sg.raw {
			t.raw.reset(sg.data)
		} else {
			t.dec.Reset(sg.data)
		}
		for k := 0; k < sg.passes && p >= 0; k++ {
			switch kind {
			case 0:
				t.sigPass(p)
			case 1:
				t.refPass(p)
			case 2:
				t.cleanupPass(p, style&cbSegSymbs != 0)
			}
			last, lastSig = p, kind == 0
			if style&cbReset != 0 {
				t.resetContexts()
			}
			kind++
			if kind == 3 {
				kind = 0
				p--
			}
		}
	}
	return last, lastSig
}
