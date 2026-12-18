package jbig2

import (
	"encoding/binary"

	"github.com/Trace-Arc/sarek_pdf/internal/mq"
)

// A JBIG2 encoder for the tests: the arithmetic encoder of T.88 Annex E
// and writers for the segments the decoder reads.

type qe struct {
	qe         uint32
	nmps, nlps uint8
	swap       bool
}

// encTable repeats the probability estimation table (Table E.1).
var encTable = [47]qe{
	{0x5601, 1, 1, true}, {0x3401, 2, 6, false}, {0x1801, 3, 9, false}, {0x0AC1, 4, 12, false},
	{0x0521, 5, 29, false}, {0x0221, 38, 33, false}, {0x5601, 7, 6, true}, {0x5401, 8, 14, false},
	{0x4801, 9, 14, false}, {0x3801, 10, 14, false}, {0x3001, 11, 17, false}, {0x2401, 12, 18, false},
	{0x1C01, 13, 20, false}, {0x1601, 29, 21, false}, {0x5601, 15, 14, true}, {0x5401, 16, 14, false},
	{0x5101, 17, 15, false}, {0x4801, 18, 16, false}, {0x3801, 19, 17, false}, {0x3401, 20, 18, false},
	{0x3001, 21, 19, false}, {0x2801, 22, 19, false}, {0x2401, 23, 20, false}, {0x2201, 24, 21, false},
	{0x1C01, 25, 22, false}, {0x1801, 26, 23, false}, {0x1601, 27, 24, false}, {0x1401, 28, 25, false},
	{0x1201, 29, 26, false}, {0x1101, 30, 27, false}, {0x0AC1, 31, 28, false}, {0x09C1, 32, 29, false},
	{0x08A1, 33, 30, false}, {0x0521, 34, 31, false}, {0x0441, 35, 32, false}, {0x02A1, 36, 33, false},
	{0x0221, 37, 34, false}, {0x0141, 38, 35, false}, {0x0111, 39, 36, false}, {0x0085, 40, 37, false},
	{0x0049, 41, 38, false}, {0x0025, 42, 39, false}, {0x0015, 43, 40, false}, {0x0009, 44, 41, false},
	{0x0005, 45, 42, false}, {0x0001, 45, 43, false}, {0x5601, 46, 46, false},
}

type mqEncoder struct {
	a, c    uint32
	ct      int
	b       int
	started bool
	out     []byte
}

func newEncoder() *mqEncoder { return &mqEncoder{a: 0x8000, ct: 12} }

func (e *mqEncoder) push(b int) {
	if e.started {
		e.out = append(e.out, byte(e.b))
	}
	e.started = true
	e.b = b
}

func (e *mqEncoder) byteOut() {
	if e.started && e.b == 0xFF {
		e.push(int(e.c >> 20))
		e.c &= 0xFFFFF
		e.ct = 7
		return
	}
	if e.c < 0x8000000 {
		e.push(int(e.c >> 19))
		e.c &= 0x7FFFF
		e.ct = 8
		return
	}
	e.b++
	if e.b == 0xFF {
		e.c &= 0x7FFFFFF
		e.push(int(e.c >> 20))
		e.c &= 0xFFFFF
		e.ct = 7
		return
	}
	e.push(int(e.c >> 19))
	e.c &= 0x7FFFF
	e.ct = 8
}

func (e *mqEncoder) renorm() {
	for {
		e.a <<= 1
		e.c <<= 1
		e.ct--
		if e.ct == 0 {
			e.byteOut()
		}
		if e.a&0x8000 != 0 {
			break
		}
	}
}

func (e *mqEncoder) encode(cx *mq.Context, d int) {
	s := encTable[cx.I]
	if d == int(cx.MPS) {
		e.a -= s.qe
		if e.a&0x8000 == 0 {
			if e.a < s.qe {
				e.a = s.qe
			} else {
				e.c += s.qe
			}
			cx.I = s.nmps
			e.renorm()
		} else {
			e.c += s.qe
		}
		return
	}
	e.a -= s.qe
	if e.a < s.qe {
		e.c += s.qe
	} else {
		e.a = s.qe
	}
	if s.swap {
		cx.MPS = 1 - cx.MPS
	}
	cx.I = s.nlps
	e.renorm()
}

func (e *mqEncoder) flush() []byte {
	t := e.c + e.a
	e.c |= 0xFFFF
	if e.c >= t {
		e.c -= 0x8000
	}
	e.c <<= uint(e.ct)
	e.byteOut()
	e.c <<= uint(e.ct)
	e.byteOut()
	// The end marker: 0xFF (unless the last byte already is), 0xAC.
	if e.b != 0xFF {
		e.push(0xFF)
	}
	e.push(0xAC)
	return append(e.out, byte(e.b))
}

// encodeInt writes v with an integer procedure (A.2); oob writes OOB.
func (e *mqEncoder) encodeInt(d *intDecoder, v int, oob bool) {
	prev := 1
	bit := func(b int) {
		e.encode(&d.cx[prev], b)
		if prev < 256 {
			prev = prev<<1 | b
		} else {
			prev = (prev<<1|b)&511 | 256
		}
	}
	if oob {
		bit(1)
		bit(0)
		bit(0)
		bit(0)
		return
	}
	s, m := 0, v
	if v < 0 {
		s, m = 1, -v
	}
	bit(s)
	type rng struct {
		prefix []int
		n, off int
	}
	ranges := []rng{{[]int{0}, 2, 0}, {[]int{1, 0}, 4, 4}, {[]int{1, 1, 0}, 6, 20}, {[]int{1, 1, 1, 0}, 8, 84},
		{[]int{1, 1, 1, 1, 0}, 12, 340}, {[]int{1, 1, 1, 1, 1}, 32, 4436}}
	for _, r := range ranges {
		if m < r.off+1<<uint(r.n) || r.n == 32 {
			for _, p := range r.prefix {
				bit(p)
			}
			x := m - r.off
			for i := r.n - 1; i >= 0; i-- {
				bit(x >> uint(i) & 1)
			}
			return
		}
	}
}

func (e *mqEncoder) encodeID(d *idDecoder, v int) {
	prev := 1
	for i := d.bits - 1; i >= 0; i-- {
		b := v >> uint(i) & 1
		e.encode(&d.cx[prev], b)
		prev = prev<<1 | b
	}
}

// encodeGeneric codes bm with the generic procedure, matching
// decodeGeneric.
func (e *mqEncoder) encodeGeneric(bm *Bitmap, template int, at [4]point, tpgdon bool, cx []mq.Context) {
	e.encodeGenericAT(bm, template, at[:], tpgdon, cx)
}

// encodeGenericAT codes bm with any template, its adaptive pixels at.
func (e *mqEncoder) encodeGenericAT(bm *Bitmap, template int, at []point, tpgdon bool, cx []mq.Context) {
	tmpl := genericTemplates[template]
	ltp := 0
	for y := 0; y < bm.H; y++ {
		if tpgdon {
			same := 1
			if y == 0 {
				for x := 0; x < bm.W; x++ {
					if bm.At(x, 0) != 0 {
						same = 0
						break
					}
				}
			} else {
				for x := 0; x < bm.W; x++ {
					if bm.At(x, y) != bm.At(x, y-1) {
						same = 0
						break
					}
				}
			}
			e.encode(&cx[sltpContext[template]], same^ltp)
			ltp = same
			if ltp == 1 {
				continue
			}
		}
		for x := 0; x < bm.W; x++ {
			ctx := 0
			for i, t := range tmpl {
				p := t
				if t.x == 100 {
					p = at[t.y]
				}
				ctx |= bm.At(x+p.x, y+p.y) << uint(i)
			}
			e.encode(&cx[ctx], bm.At(x, y))
		}
	}
}

// encodeRefine codes bm against ref with the refinement procedure.
func (e *mqEncoder) encodeRefine(bm, ref *Bitmap, template, dx, dy int, at [2]point, cx []mq.Context) {
	e.encodeRefineTP(bm, ref, template, dx, dy, at, false, cx)
}

// encodeRefineTP codes bm against ref, with typical prediction when
// tpgron: a row is typical when every pixel whose reference
// neighbourhood is uniform has the neighbourhood's value.
func (e *mqEncoder) encodeRefineTP(bm, ref *Bitmap, template, dx, dy int, at [2]point, tpgron bool, cx []mq.Context) {
	t := refineTemplates[template]
	pick := func(q point) point {
		if q.x == 100 {
			return at[q.y]
		}
		return q
	}
	sltp := 1 << 8
	if template == 1 {
		sltp = 1 << 7
	}
	ltp := 0
	for y := 0; y < bm.H; y++ {
		if tpgron {
			typical := 1
			for x := 0; x < bm.W; x++ {
				if v, ok := uniform(ref, x-dx, y-dy); ok && v != bm.At(x, y) {
					typical = 0
				}
			}
			e.encode(&cx[sltp], typical^ltp)
			ltp = typical
		}
		for x := 0; x < bm.W; x++ {
			if ltp == 1 {
				if _, ok := uniform(ref, x-dx, y-dy); ok {
					continue
				}
			}
			ctx := 0
			for i, q := range t.cur {
				p := pick(q)
				ctx |= bm.At(x+p.x, y+p.y) << uint(i)
			}
			for i, q := range t.ref {
				p := pick(q)
				ctx |= ref.At(x-dx+p.x, y-dy+p.y) << uint(len(t.cur)+i)
			}
			e.encode(&cx[ctx], bm.At(x, y))
		}
	}
}

// segWriter assembles segments in the sequential organisation.
type segWriter struct {
	out []byte
	num int
}

func (w *segWriter) add(typ int, refs []int, data []byte) int {
	n := w.num
	w.num++
	var h []byte
	h = binary.BigEndian.AppendUint32(h, uint32(n))
	h = append(h, byte(typ))
	h = append(h, byte(len(refs)<<5))
	for _, r := range refs {
		h = append(h, byte(r))
	}
	h = append(h, 1) // page 1
	h = binary.BigEndian.AppendUint32(h, uint32(len(data)))
	w.out = append(w.out, h...)
	w.out = append(w.out, data...)
	return n
}

func pageInfo(w, h int, defPixel int) []byte {
	var b []byte
	b = binary.BigEndian.AppendUint32(b, uint32(w))
	b = binary.BigEndian.AppendUint32(b, uint32(h))
	b = binary.BigEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = append(b, byte(defPixel<<2))
	b = binary.BigEndian.AppendUint16(b, 0)
	return b
}

func regionInfoBytes(w, h, x, y, op int) []byte {
	var b []byte
	b = binary.BigEndian.AppendUint32(b, uint32(w))
	b = binary.BigEndian.AppendUint32(b, uint32(h))
	b = binary.BigEndian.AppendUint32(b, uint32(int32(x)))
	b = binary.BigEndian.AppendUint32(b, uint32(int32(y)))
	return append(b, byte(op))
}

func atBytes(at []point) []byte {
	var b []byte
	for _, p := range at {
		b = append(b, byte(int8(p.x)), byte(int8(p.y)))
	}
	return b
}
