package jpx

import (
	"errors"
	"sort"
)

// maxPrecincts bounds the precincts of one tile.
const maxPrecincts = 1 << 22

var errTruncated = errors.New("jpx: truncated packet data")

// codeblock is one code-block and the coded data gathered for it.
type codeblock struct {
	x0, y0, x1, y1 int
	included       bool
	lblock         int
	zb             int
	passes         int
	segs           []segment
}

// segment is one codeword segment: data coded without termination in
// between, and the passes it holds.
type segment struct {
	data   []byte
	passes int
	raw    bool
}

// precBand is the part of one subband a precinct covers.
type precBand struct {
	blocks     []*codeblock
	cw, ch     int
	incl, zero *tagTree
}

type precinct struct {
	bands []precBand
}

// band is one subband of a resolution.
type band struct {
	kind           int // 0 LL, 1 HL, 2 LH, 3 HH
	x0, y0, x1, y1 int
	mb             int     // magnitude bit-planes
	delta          float32 // quantization step (irreversible)
	cbw, cbh       int     // code-block size exponents
}

// resolution is one resolution level of a tile-component.
type resolution struct {
	x0, y0, x1, y1 int
	ppx, ppy       int // precinct size exponents
	px0, py0       int // index of the first precinct
	npw, nph       int
	bands          []*band
	prec           []*precinct // created when a packet first reaches it
	keep           bool        // decoded (not discarded by reduction)
}

// tileComp is one component of a tile.
type tileComp struct {
	x0, y0, x1, y1 int
	cod            coding
	q              quant
	roi            int
	comp           component
	res            []*resolution
}

// gain of a subband kind for the nominal dynamic range.
var bandGain = [4]int{0, 1, 1, 2}

// geometry lays out the tile-components, resolutions, subbands and
// precincts of the tile at (tx, ty).
func geometry(h *header, p *params, tx, ty, reduce int) ([]*tileComp, error) {
	x0 := max(h.tx0+tx*h.tw, h.x0)
	x1 := min(h.tx0+(tx+1)*h.tw, h.x1)
	y0 := max(h.ty0+ty*h.th, h.y0)
	y1 := min(h.ty0+(ty+1)*h.th, h.y1)
	tcs := make([]*tileComp, len(h.comps))
	precincts := 0
	for c, comp := range h.comps {
		cod, q := p.cod[c], p.qnt[c]
		tc := &tileComp{x0: ceilDiv(x0, comp.dx), x1: ceilDiv(x1, comp.dx), y0: ceilDiv(y0, comp.dy), y1: ceilDiv(y1, comp.dy),
			cod: cod, q: q, roi: p.roi[c], comp: comp}
		nl := cod.levels
		for r := 0; r <= nl; r++ {
			s := nl - r
			res := &resolution{x0: ceilShift(tc.x0, s), x1: ceilShift(tc.x1, s), y0: ceilShift(tc.y0, s), y1: ceilShift(tc.y1, s),
				ppx: int(cod.precincts[r] & 0xF), ppy: int(cod.precincts[r] >> 4), keep: r <= nl-reduce || r == 0}
			if res.x1 > res.x0 && res.y1 > res.y0 {
				res.px0, res.py0 = res.x0>>res.ppx, res.y0>>res.ppy
				res.npw = ceilShift(res.x1, res.ppx) - res.px0
				res.nph = ceilShift(res.y1, res.ppy) - res.py0
			}
			precincts += res.npw * res.nph
			if precincts > maxPrecincts {
				return nil, errFormat
			}
			kinds := []int{0}
			if r > 0 {
				kinds = []int{1, 2, 3}
			}
			for k, kind := range kinds {
				b := &band{kind: kind}
				xo, yo := kind&1, kind>>1
				if r == 0 {
					b.x0, b.x1, b.y0, b.y1 = res.x0, res.x1, res.y0, res.y1
				} else {
					// ceil((tc - 2^(nb-1) xo) / 2^nb), nb = nl - r + 1.
					nb := nl - r + 1
					off := 1 << (nb - 1)
					b.x0 = ceilShift(tc.x0-off*xo+(1<<nb), nb) - 1
					b.x1 = ceilShift(tc.x1-off*xo+(1<<nb), nb) - 1
					b.y0 = ceilShift(tc.y0-off*yo+(1<<nb), nb) - 1
					b.y1 = ceilShift(tc.y1-off*yo+(1<<nb), nb) - 1
				}
				qi := 0
				if r > 0 {
					qi = 1 + 3*(r-1) + k
				}
				eps, mant, ok := q.step(qi, r)
				if !ok {
					return nil, errFormat
				}
				b.mb = q.guard + eps - 1 + tc.roi
				if b.mb > 30 || b.mb < 0 {
					return nil, errFormat
				}
				rb := comp.prec + bandGain[kind]
				b.delta = float32(pow2(rb-eps) * (1 + float64(mant)/2048))
				b.cbw, b.cbh = cod.cbw, cod.cbh
				if r == 0 {
					b.cbw, b.cbh = min(b.cbw, res.ppx), min(b.cbh, res.ppy)
				} else {
					b.cbw, b.cbh = min(b.cbw, res.ppx-1), min(b.cbh, res.ppy-1)
				}
				res.bands = append(res.bands, b)
			}
			tc.res = append(tc.res, res)
		}
		tcs[c] = tc
	}
	return tcs, nil
}

func pow2(e int) float64 {
	v := 1.0
	for ; e > 0; e-- {
		v *= 2
	}
	for ; e < 0; e++ {
		v /= 2
	}
	return v
}

// precinctAt returns precinct i of res, laying out its code-blocks the
// first time.
func (res *resolution) precinctAt(i, r int) *precinct {
	if res.prec == nil {
		res.prec = make([]*precinct, res.npw*res.nph)
	}
	if p := res.prec[i]; p != nil {
		return p
	}
	p := &precinct{bands: make([]precBand, len(res.bands))}
	px, py := res.px0+i%res.npw, res.py0+i/res.npw
	sx, sy := res.ppx, res.ppy
	if r > 0 {
		sx, sy = sx-1, sy-1
	}
	for k, b := range res.bands {
		// The precinct in subband coordinates, clipped to the subband.
		x0, x1 := max(px<<sx, b.x0), min((px+1)<<sx, b.x1)
		y0, y1 := max(py<<sy, b.y0), min((py+1)<<sy, b.y1)
		if x1 <= x0 || y1 <= y0 {
			continue
		}
		cx0, cx1 := x0>>b.cbw, ceilShift(x1, b.cbw)
		cy0, cy1 := y0>>b.cbh, ceilShift(y1, b.cbh)
		pb := &p.bands[k]
		pb.cw, pb.ch = cx1-cx0, cy1-cy0
		pb.blocks = make([]*codeblock, 0, pb.cw*pb.ch)
		for cy := cy0; cy < cy1; cy++ {
			for cx := cx0; cx < cx1; cx++ {
				pb.blocks = append(pb.blocks, &codeblock{
					x0: max(cx<<b.cbw, x0), x1: min((cx+1)<<b.cbw, x1),
					y0: max(cy<<b.cbh, y0), y1: min((cy+1)<<b.cbh, y1)})
			}
		}
		pb.incl, pb.zero = newTagTree(pb.cw, pb.ch), newTagTree(pb.cw, pb.ch)
	}
	res.prec[i] = p
	return p
}

// bits reads packet headers: most significant bit first, with a 0 bit
// stuffed after every 0xFF byte (B.10.1).
type bits struct {
	b     []byte
	pos   int
	cur   byte
	n     int
	prevF bool
	err   bool
}

func (r *bits) start(pos int) {
	r.pos, r.n, r.prevF, r.err = pos, 0, false, false
}

func (r *bits) bit() int {
	if r.n == 0 {
		if r.pos >= len(r.b) {
			r.err = true
			return 0
		}
		r.cur = r.b[r.pos]
		r.pos++
		r.n = 8
		if r.prevF {
			r.n = 7
		}
		r.prevF = r.cur == 0xFF
	}
	r.n--
	return int(r.cur>>uint(r.n)) & 1
}

func (r *bits) read(n int) int {
	v := 0
	for ; n > 0; n-- {
		v = v<<1 | r.bit()
	}
	return v
}

// align ends a header: the rest of the byte is padding, and a final
// 0xFF is followed by the byte its stuffed bit lives in.
func (r *bits) align() {
	r.n = 0
	if r.prevF {
		r.pos++
		r.prevF = false
	}
}

// tagTree is a tag tree (B.10.2): a quadtree of minima over a grid of
// code-block values, read incrementally against rising thresholds.
type tagTree struct {
	w, h  []int
	offs  []int
	low   []int32
	known []bool
}

func newTagTree(w, h int) *tagTree {
	t := &tagTree{}
	n := 0
	for {
		t.w, t.h, t.offs = append(t.w, w), append(t.h, h), append(t.offs, n)
		n += w * h
		if w <= 1 && h <= 1 {
			break
		}
		w, h = (w+1)/2, (h+1)/2
	}
	t.low, t.known = make([]int32, n), make([]bool, n)
	return t
}

// below reads the tree for leaf (x, y) until its value is known to be
// at or above threshold, or known; it reports whether the value is
// below threshold.
func (t *tagTree) below(r *bits, x, y, threshold int) bool {
	low := int32(0)
	th := int32(threshold)
	for lev := len(t.w) - 1; lev >= 0; lev-- {
		i := t.offs[lev] + (y>>lev)*t.w[lev] + (x >> lev)
		if t.low[i] < low {
			t.low[i] = low
		}
		for !t.known[i] && t.low[i] < th {
			if r.bit() == 1 {
				t.known[i] = true
			} else {
				t.low[i]++
			}
			if r.err {
				return false
			}
		}
		low = t.low[i]
		if !t.known[i] {
			return false
		}
	}
	return low < th
}

// value reads the full value of leaf (x, y).
func (t *tagTree) value(r *bits, x, y int) (int, bool) {
	if !t.below(r, x, y, 64) {
		return 0, false
	}
	return int(t.low[t.offs[0]+y*t.w[0]+x]), true
}

// passCount reads the number of coding passes (Table B.4).
func passCount(r *bits) int {
	if r.bit() == 0 {
		return 1
	}
	if r.bit() == 0 {
		return 2
	}
	if v := r.read(2); v < 3 {
		return 3 + v
	}
	if v := r.read(5); v < 31 {
		return 6 + v
	}
	return 37 + r.read(7)
}

func floorLog2(n int) int {
	l := 0
	for n > 1 {
		n >>= 1
		l++
	}
	return l
}

// segPasses is how many passes from pass i on the codeword segment
// holding pass i may still take.
func segPasses(style byte, i int) int {
	switch {
	case style&cbTermAll != 0:
		return 1
	case style&cbBypass != 0:
		if i < 10 {
			return 10 - i
		}
		if (i-10)%3 == 0 {
			return 2
		}
		return 1
	}
	return 1 << 30
}

// segRaw reports whether the segment starting at pass i is coded raw.
func segRaw(style byte, i int) bool {
	return style&cbBypass != 0 && i >= 10 && (i-10)%3 != 2
}

// contribution is the data a packet carries for one code-block.
type contribution struct {
	cb      *codeblock
	lengths []int
	passes  []int
	keep    bool
}

// packets walks a tile's packets in progression order and gathers each
// code-block's coded data.
type packets struct {
	tcs    []*tileComp
	p      *params
	data   []byte
	pos    int
	hdr    *bits // packed headers, when the codestream has them
	body   bits
	layers []map[[2]int]int // per component: next layer of (r, precinct)
	tx0    int
	ty0    int
	buf    []contribution
}

func (pk *packets) nextLayer(c, r, p int) int {
	return pk.layers[c][[2]int{r, p}]
}

// packet reads the packet of layer l of precinct pi of resolution r of
// component c.
func (pk *packets) packet(c, r, pi, l int) error {
	tc := pk.tcs[c]
	res := tc.res[r]
	pk.layers[c][[2]int{r, pi}] = l + 1
	if pk.p.sop && pk.pos+6 <= len(pk.data) && pk.data[pk.pos] == 0xFF && pk.data[pk.pos+1] == 0x91 {
		pk.pos += 6
	}
	hb := pk.hdr
	if hb == nil {
		hb = &pk.body
		hb.b = pk.data
		hb.start(pk.pos)
	} else {
		hb.n, hb.prevF = 0, false
	}
	if hb.bit() == 0 {
		hb.align()
		if hb.err {
			return errTruncated
		}
		pk.eph(hb)
		if pk.hdr == nil {
			pk.pos = hb.pos
		}
		return nil
	}
	prec := res.precinctAt(pi, r)
	style := tc.cod.style
	pk.buf = pk.buf[:0]
	for k := range prec.bands {
		pb := &prec.bands[k]
		for i, cb := range pb.blocks {
			x, y := i%pb.cw, i/pb.cw
			var in bool
			if !cb.included {
				in = pb.incl.below(hb, x, y, l+1)
			} else {
				in = hb.bit() == 1
			}
			if hb.err {
				return errTruncated
			}
			if !in {
				continue
			}
			if !cb.included {
				zb, ok := pb.zero.value(hb, x, y)
				if !ok {
					return errTruncated
				}
				cb.zb, cb.lblock, cb.included = zb, 3, true
			}
			n := passCount(hb)
			for hb.bit() == 1 && !hb.err {
				cb.lblock++
			}
			if hb.err || cb.lblock > 32 {
				return errTruncated
			}
			ct := contribution{cb: cb, keep: res.keep}
			for i, left := cb.passes, n; left > 0; {
				// The passes of this packet that fall into the segment
				// holding pass i.
				take := min(left, segPasses(style, i))
				ct.lengths = append(ct.lengths, hb.read(cb.lblock+floorLog2(take)))
				ct.passes = append(ct.passes, take)
				i += take
				left -= take
			}
			if hb.err {
				return errTruncated
			}
			pk.buf = append(pk.buf, ct)
		}
	}
	hb.align()
	if hb.err {
		return errTruncated
	}
	pk.eph(hb)
	if pk.hdr == nil {
		pk.pos = hb.pos
	}
	for _, ct := range pk.buf {
		cb := ct.cb
		for j, n := range ct.lengths {
			if pk.pos+n > len(pk.data) {
				return errTruncated
			}
			chunk := pk.data[pk.pos : pk.pos+n]
			pk.pos += n
			passes := ct.passes[j]
			if !ct.keep {
				cb.passes += passes
				continue
			}
			if cb.passes == 0 || segBoundary(style, cb.passes) {
				cb.segs = append(cb.segs, segment{raw: segRaw(style, cb.passes)})
			}
			s := &cb.segs[len(cb.segs)-1]
			s.data = append(s.data, chunk...)
			s.passes += passes
			cb.passes += passes
		}
	}
	return nil
}

// segBoundary reports whether a new codeword segment starts at pass i.
func segBoundary(style byte, i int) bool {
	switch {
	case i == 0:
		return true
	case style&cbTermAll != 0:
		return true
	case style&cbBypass != 0:
		return i == 10 || (i > 10 && (i-10)%3 != 1)
	}
	return false
}

func (pk *packets) eph(hb *bits) {
	if pk.p.eph && hb.pos+2 <= len(hb.b) && hb.b[hb.pos] == 0xFF && hb.b[hb.pos+1] == 0x92 {
		hb.pos += 2
	}
}

// pkt names one packet.
type pkt struct{ c, r, p int }

// posItem is a precinct with the reference-grid point at which a
// position-driven progression reaches it.
type posItem struct {
	y, x int
	pkt
}

// run reads every packet of the tile in its progression order.
func (pk *packets) run() error {
	p := pk.p
	nc := len(pk.tcs)
	maxRes := 0
	for _, tc := range pk.tcs {
		maxRes = max(maxRes, len(tc.res))
	}
	pk.layers = make([]map[[2]int]int, nc)
	for i := range pk.layers {
		pk.layers[i] = map[[2]int]int{}
	}
	vols := p.pocs
	if len(vols) == 0 {
		vols = []poc{{rs: 0, cs: 0, lye: p.layers, re: maxRes, ce: nc, order: p.order}}
	}
	for _, v := range vols {
		if err := pk.volume(v, nc, maxRes); err != nil {
			return err
		}
	}
	return nil
}

func (pk *packets) volume(v poc, nc, maxRes int) error {
	ly := min(v.lye, pk.p.layers)
	re, ce := min(v.re, maxRes), min(v.ce, nc)
	emit := func(c, r, pi, l int) error {
		if l != pk.nextLayer(c, r, pi) {
			return nil
		}
		return pk.packet(c, r, pi, l)
	}
	nprec := func(c, r int) int {
		if r >= len(pk.tcs[c].res) {
			return 0
		}
		res := pk.tcs[c].res[r]
		return res.npw * res.nph
	}
	switch v.order {
	case 0: // LRCP
		for l := 0; l < ly; l++ {
			for r := v.rs; r < re; r++ {
				for c := v.cs; c < ce; c++ {
					for pi := 0; pi < nprec(c, r); pi++ {
						if err := emit(c, r, pi, l); err != nil {
							return err
						}
					}
				}
			}
		}
	case 1: // RLCP
		for r := v.rs; r < re; r++ {
			for l := 0; l < ly; l++ {
				for c := v.cs; c < ce; c++ {
					for pi := 0; pi < nprec(c, r); pi++ {
						if err := emit(c, r, pi, l); err != nil {
							return err
						}
					}
				}
			}
		}
	default: // RPCL, PCRL, CPRL
		var items []posItem
		for c := v.cs; c < ce; c++ {
			tc := pk.tcs[c]
			for r := v.rs; r < re && r < len(tc.res); r++ {
				res := tc.res[r]
				s := tc.cod.levels - r
				for pi := 0; pi < res.npw*res.nph; pi++ {
					kx, ky := pi%res.npw, pi/res.npw
					x := max(pk.tx0, (res.px0+kx)*tc.comp.dx<<(res.ppx+s))
					y := max(pk.ty0, (res.py0+ky)*tc.comp.dy<<(res.ppy+s))
					items = append(items, posItem{y: y, x: x, pkt: pkt{c, r, pi}})
				}
			}
		}
		less := func(a, b posItem) bool {
			switch v.order {
			case 2: // RPCL
				if a.r != b.r {
					return a.r < b.r
				}
			case 4: // CPRL
				if a.c != b.c {
					return a.c < b.c
				}
			}
			if a.y != b.y {
				return a.y < b.y
			}
			if a.x != b.x {
				return a.x < b.x
			}
			if v.order == 3 { // PCRL
				if a.c != b.c {
					return a.c < b.c
				}
				return a.r < b.r
			}
			if a.c != b.c {
				return a.c < b.c
			}
			return a.r < b.r
		}
		sort.SliceStable(items, func(i, j int) bool { return less(items[i], items[j]) })
		for _, it := range items {
			for l := pk.nextLayer(it.c, it.r, it.p); l < ly; l++ {
				if err := pk.packet(it.c, it.r, it.p, l); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
