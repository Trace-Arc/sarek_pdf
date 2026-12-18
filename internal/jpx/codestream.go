package jpx

import (
	"encoding/binary"
	"errors"
)

// Codestream markers (ISO/IEC 15444-1 Annex A).
const (
	mSOC = 0xFF4F
	mSIZ = 0xFF51
	mCOD = 0xFF52
	mCOC = 0xFF53
	mQCD = 0xFF5C
	mQCC = 0xFF5D
	mRGN = 0xFF5E
	mPOC = 0xFF5F
	mPPM = 0xFF60
	mPPT = 0xFF61
	mSOT = 0xFF90
	mSOP = 0xFF91
	mEPH = 0xFF92
	mSOD = 0xFF93
	mEOC = 0xFFD9
)

// Limits on what one codestream may ask for.
const (
	maxComps     = 256
	maxLevels    = 32
	maxTiles     = 1 << 16
	maxLayers    = 1 << 16
	maxCodeBlock = 4096 // samples in one code-block
)

var errFormat = errors.New("jpx: malformed codestream")

// component is one image component as SIZ declares it.
type component struct {
	prec   int // bits
	signed bool
	dx, dy int // subsampling
}

// coding is the coding style of a tile-component (COD/COC SPcod).
type coding struct {
	levels     int
	cbw, cbh   int // code-block size exponents
	style      byte
	reversible bool
	precincts  []byte // per resolution: PPx | PPy << 4
}

// Code-block style bits.
const (
	cbBypass   = 0x01
	cbReset    = 0x02
	cbTermAll  = 0x04
	cbCausal   = 0x08
	cbSegSymbs = 0x20
)

// quant is the quantization of a tile-component (QCD/QCC).
type quant struct {
	style int // 0 none, 1 scalar derived, 2 scalar expounded
	guard int
	eps   []int
	mant  []int
}

// step returns the exponent and mantissa for subband k (0 is LL, then
// HL, LH, HH for each resolution from the lowest).
func (q *quant) step(k, r int) (eps, mant int, ok bool) {
	if q.style == 1 {
		if len(q.eps) == 0 {
			return 0, 0, false
		}
		// Derived from the LL value: one less exponent per level.
		if r == 0 {
			return q.eps[0], q.mant[0], true
		}
		return q.eps[0] - r + 1, q.mant[0], true
	}
	if k >= len(q.eps) {
		return 0, 0, false
	}
	return q.eps[k], q.mant[k], true
}

// poc is one progression order change.
type poc struct {
	rs, cs, lye, re, ce, order int
}

// params are the coding parameters in force for a tile.
type params struct {
	order    int
	layers   int
	mct      bool
	sop, eph bool
	cod      []coding
	qnt      []quant
	roi      []int
	pocs     []poc
}

func (p *params) clone() *params {
	q := *p
	q.cod = append([]coding(nil), p.cod...)
	q.qnt = append([]quant(nil), p.qnt...)
	q.roi = append([]int(nil), p.roi...)
	q.pocs = append([]poc(nil), p.pocs...)
	return &q
}

// header is what the main header declares.
type header struct {
	x0, y0, x1, y1   int // image area
	tw, th, tx0, ty0 int // tile size and origin
	ntx, nty         int
	comps            []component
	gdx, gdy         int // subsampling of the output grid
	main             *params
	ppm              []byte // packed packet headers, all tile-parts
	ppmParts         [][]byte
	ppmNext          int
	hasPPM           bool
}

type reader struct {
	b   []byte
	pos int
	bad bool
}

func (r *reader) u8() int {
	if r.pos+1 > len(r.b) {
		r.bad = true
		return 0
	}
	v := r.b[r.pos]
	r.pos++
	return int(v)
}

func (r *reader) u16() int {
	if r.pos+2 > len(r.b) {
		r.bad = true
		return 0
	}
	v := binary.BigEndian.Uint16(r.b[r.pos:])
	r.pos += 2
	return int(v)
}

func (r *reader) u32() int {
	if r.pos+4 > len(r.b) {
		r.bad = true
		return 0
	}
	v := binary.BigEndian.Uint32(r.b[r.pos:])
	r.pos += 4
	return int(v)
}

func (r *reader) left() int { return len(r.b) - r.pos }

// segment returns the body of a marker segment and moves past it.
func (r *reader) segment() ([]byte, bool) {
	n := r.u16()
	if r.bad || n < 2 || r.pos+n-2 > len(r.b) {
		r.bad = true
		return nil, false
	}
	s := r.b[r.pos : r.pos+n-2]
	r.pos += n - 2
	return s, true
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// ceilShift is ceil(a / 2^s) for a >= 0.
func ceilShift(a, s int) int { return (a + (1 << s) - 1) >> s }

func parseSIZ(s []byte, h *header) error {
	r := &reader{b: s}
	r.u16() // Rsiz
	h.x1, h.y1, h.x0, h.y0 = r.u32(), r.u32(), r.u32(), r.u32()
	h.tw, h.th, h.tx0, h.ty0 = r.u32(), r.u32(), r.u32(), r.u32()
	n := r.u16()
	if r.bad || n < 1 || n > maxComps || r.left() < 3*n {
		return errFormat
	}
	if h.x1 <= h.x0 || h.y1 <= h.y0 || h.tw <= 0 || h.th <= 0 || h.tx0 > h.x0 || h.ty0 > h.y0 ||
		h.tx0+h.tw <= h.x0 || h.ty0+h.th <= h.y0 || h.x1 > 1<<30 || h.y1 > 1<<30 {
		return errFormat
	}
	h.ntx = ceilDiv(h.x1-h.tx0, h.tw)
	h.nty = ceilDiv(h.y1-h.ty0, h.th)
	if h.ntx*h.nty > maxTiles {
		return errFormat
	}
	for i := 0; i < n; i++ {
		ss, dx, dy := r.u8(), r.u8(), r.u8()
		c := component{prec: ss&0x7F + 1, signed: ss&0x80 != 0, dx: dx, dy: dy}
		if c.prec > 31 || dx == 0 || dy == 0 {
			return errFormat
		}
		h.comps = append(h.comps, c)
	}
	return nil
}

// spcod reads the coding style of a component (SPcod / SPcoc).
func spcod(r *reader, custom bool) (coding, error) {
	c := coding{levels: r.u8(), cbw: r.u8() + 2, cbh: r.u8() + 2, style: byte(r.u8())}
	c.reversible = r.u8() == 1
	if r.bad || c.levels > maxLevels || c.cbw > 10 || c.cbh > 10 || c.cbw+c.cbh > 12 {
		return c, errFormat
	}
	c.precincts = make([]byte, c.levels+1)
	for i := range c.precincts {
		c.precincts[i] = 0xFF // 2^15 in both directions
		if custom {
			c.precincts[i] = byte(r.u8())
			if i > 0 && (c.precincts[i]&0xF == 0 || c.precincts[i]>>4 == 0) {
				return c, errFormat
			}
		}
	}
	if r.bad {
		return c, errFormat
	}
	return c, nil
}

func sqcd(r *reader) (quant, error) {
	s := r.u8()
	q := quant{style: s & 0x1F, guard: s >> 5}
	switch q.style {
	case 0:
		for r.left() > 0 {
			q.eps = append(q.eps, r.u8()>>3)
			q.mant = append(q.mant, 0)
		}
	case 1, 2:
		for r.left() >= 2 {
			v := r.u16()
			q.eps = append(q.eps, v>>11)
			q.mant = append(q.mant, v&0x7FF)
		}
	default:
		return q, errFormat
	}
	if len(q.eps) == 0 {
		return q, errFormat
	}
	return q, nil
}

// compIndex reads a component index: one byte, or two with more than
// 256 components.
func compIndex(r *reader, n int) int {
	if n < 257 {
		return r.u8()
	}
	return r.u16()
}

// markers accumulates the coding markers of one header.
type markers struct {
	cod    *coding
	codSet bool
	order  int
	layers int
	mct    bool
	sop    bool
	eph    bool
	coc    map[int]coding
	qcd    *quant
	qcc    map[int]quant
	roi    map[int]int
	pocs   []poc
}

func (m *markers) read(marker int, s []byte, h *header) error {
	r := &reader{b: s}
	nc := len(h.comps)
	switch marker {
	case mCOD:
		sc := r.u8()
		m.order, m.layers, m.mct = r.u8(), r.u16(), r.u8() != 0
		m.sop, m.eph = sc&2 != 0, sc&4 != 0
		c, err := spcod(r, sc&1 != 0)
		if err != nil || m.layers == 0 || m.order > 4 {
			return errFormat
		}
		m.cod, m.codSet = &c, true
	case mCOC:
		i := compIndex(r, nc)
		sc := r.u8()
		c, err := spcod(r, sc&1 != 0)
		if err != nil || i >= nc {
			return errFormat
		}
		if m.coc == nil {
			m.coc = map[int]coding{}
		}
		m.coc[i] = c
	case mQCD:
		q, err := sqcd(r)
		if err != nil {
			return err
		}
		m.qcd = &q
	case mQCC:
		i := compIndex(r, nc)
		q, err := sqcd(r)
		if err != nil || i >= nc {
			return errFormat
		}
		if m.qcc == nil {
			m.qcc = map[int]quant{}
		}
		m.qcc[i] = q
	case mRGN:
		i := compIndex(r, nc)
		style, shift := r.u8(), r.u8()
		if r.bad || i >= nc || style != 0 {
			return errFormat
		}
		if m.roi == nil {
			m.roi = map[int]int{}
		}
		m.roi[i] = shift
	case mPOC:
		for r.left() > 0 {
			p := poc{rs: r.u8(), cs: compIndex(r, nc), lye: r.u16(), re: r.u8(), ce: compIndex(r, nc), order: r.u8()}
			if r.bad || p.order > 4 {
				return errFormat
			}
			if p.ce == 0 {
				p.ce = 256
			}
			m.pocs = append(m.pocs, p)
		}
	}
	return nil
}

// apply folds the markers into p: a header's COD gives way to its own
// COC, and both override what p held.
func (m *markers) apply(p *params) {
	if m.codSet {
		p.order, p.layers, p.mct, p.sop, p.eph = m.order, m.layers, m.mct, m.sop, m.eph
		for i := range p.cod {
			p.cod[i] = *m.cod
		}
	}
	for i, c := range m.coc {
		p.cod[i] = c
	}
	if m.qcd != nil {
		for i := range p.qnt {
			p.qnt[i] = *m.qcd
		}
	}
	for i, q := range m.qcc {
		p.qnt[i] = q
	}
	for i, s := range m.roi {
		p.roi[i] = s
	}
	if m.pocs != nil {
		p.pocs = m.pocs
	}
}

// tileData collects a tile's tile-parts.
type tileData struct {
	p     *params
	data  []byte
	ppt   []byte
	ppm   []byte
	parts int
}

// parse reads a codestream: its main header and every tile's data.
func parse(b []byte) (*header, []*tileData, error) {
	r := &reader{b: b}
	if r.u16() != mSOC || r.u16() != mSIZ {
		return nil, nil, errFormat
	}
	h := &header{}
	s, ok := r.segment()
	if !ok {
		return nil, nil, errFormat
	}
	if err := parseSIZ(s, h); err != nil {
		return nil, nil, err
	}
	nc := len(h.comps)
	var mm markers
	for {
		m := r.u16()
		if r.bad {
			return nil, nil, errFormat
		}
		if m == mSOT {
			break
		}
		s, ok := r.segment()
		if !ok {
			return nil, nil, errFormat
		}
		if m == mPPM {
			if len(s) < 1 {
				return nil, nil, errFormat
			}
			h.ppm = append(h.ppm, s[1:]...)
			h.hasPPM = true
			continue
		}
		if err := mm.read(m, s, h); err != nil {
			return nil, nil, err
		}
	}
	if !mm.codSet || mm.qcd == nil {
		return nil, nil, errFormat
	}
	h.main = &params{cod: make([]coding, nc), qnt: make([]quant, nc), roi: make([]int, nc)}
	mm.apply(h.main)
	if h.hasPPM {
		// Nppm-prefixed packet headers, one run per tile-part.
		pr := &reader{b: h.ppm}
		for pr.left() >= 4 {
			n := pr.u32()
			if n > pr.left() {
				n = pr.left()
			}
			h.ppmParts = append(h.ppmParts, h.ppm[pr.pos:pr.pos+n])
			pr.pos += n
		}
	}
	tiles := make([]*tileData, h.ntx*h.nty)
	r.pos -= 2
	for r.left() >= 2 {
		m := r.u16()
		if m == mEOC {
			break
		}
		if m != mSOT {
			// Garbage after the last tile-part ends the codestream.
			break
		}
		start := r.pos - 2
		s, ok := r.segment()
		if !ok || len(s) < 8 {
			return nil, nil, errFormat
		}
		sr := &reader{b: s}
		idx, psot, _ := sr.u16(), sr.u32(), sr.u8()
		if idx >= len(tiles) {
			return nil, nil, errFormat
		}
		end := start + psot
		if psot == 0 || end > len(b) {
			end = len(b)
			if len(b) >= 2 && b[len(b)-2] == 0xFF && b[len(b)-1] == 0xD9 {
				end = len(b) - 2
			}
		}
		t := tiles[idx]
		if t == nil {
			t = &tileData{}
			tiles[idx] = t
		}
		first := t.parts == 0
		var tm markers
		for {
			m := r.u16()
			if r.bad {
				return nil, nil, errFormat
			}
			if m == mSOD {
				break
			}
			s, ok := r.segment()
			if !ok {
				return nil, nil, errFormat
			}
			switch {
			case m == mPPT:
				if len(s) >= 1 {
					t.ppt = append(t.ppt, s[1:]...)
				}
			case first:
				if err := tm.read(m, s, h); err != nil {
					return nil, nil, err
				}
			case m == mPOC:
				// A later tile-part may add progression changes.
				if err := tm.read(m, s, h); err != nil {
					return nil, nil, err
				}
			}
		}
		if first {
			t.p = h.main.clone()
			tm.apply(t.p)
		} else if tm.pocs != nil {
			t.p.pocs = append(t.p.pocs, tm.pocs...)
		}
		if h.hasPPM && h.ppmNext < len(h.ppmParts) {
			t.ppm = append(t.ppm, h.ppmParts[h.ppmNext]...)
			h.ppmNext++
		}
		if r.pos > end {
			return nil, nil, errFormat
		}
		if t.data == nil {
			t.data = b[r.pos:end:end]
		} else {
			t.data = append(t.data, b[r.pos:end]...)
		}
		t.parts++
		r.pos = end
	}
	return h, tiles, nil
}
