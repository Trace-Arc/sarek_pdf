// Package mq is the adaptive binary arithmetic decoder shared by JPEG 2000
// (ISO/IEC 15444-1 Annex C) and JBIG2 (ITU-T T.88 Annex E).
package mq

// state is one row of the probability estimation table: the LPS
// probability estimate, the next state after an MPS and after an LPS,
// and whether an LPS swaps the sense of the MPS.
type state struct {
	qe         uint32
	nmps, nlps uint8
	swap       bool
}

var table = [47]state{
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

// Context is the adaptive state of one coding context: an index into
// the estimation table and the more probable symbol.
type Context struct {
	I   uint8
	MPS uint8
}

// Ctx returns a context starting at table index i with MPS 0.
func Ctx(i uint8) Context { return Context{I: i} }

// Decoder decodes one arithmetic-coded segment. Past the end of its
// data it reads 0xFF bytes, as the coder's termination expects.
type Decoder struct {
	data []byte
	bp   int
	a, c uint32
	ct   int
}

// NewDecoder starts decoding data.
func NewDecoder(data []byte) *Decoder {
	d := &Decoder{}
	d.Reset(data)
	return d
}

// Reset starts decoding data (INITDEC).
func (d *Decoder) Reset(data []byte) {
	d.data, d.bp = data, 0
	d.c = uint32(d.at(0)) << 16
	d.byteIn()
	d.c <<= 7
	d.ct -= 7
	d.a = 0x8000
}

func (d *Decoder) at(i int) byte {
	if i < len(d.data) {
		return d.data[i]
	}
	return 0xFF
}

// Pos is the offset of the byte the decoder is reading.
func (d *Decoder) Pos() int { return min(d.bp, len(d.data)) }

func (d *Decoder) byteIn() {
	if d.at(d.bp) == 0xFF {
		if d.at(d.bp+1) > 0x8F {
			d.c += 0xFF00
			// A marker or the end: stay on it, reading 1 bits.
			d.ct = 8
			return
		}
		d.bp++
		d.c += uint32(d.at(d.bp)) << 9
		d.ct = 7
		return
	}
	d.bp++
	d.c += uint32(d.at(d.bp)) << 8
	d.ct = 8
}

// Decode decodes one binary decision in context cx. The coder keeps the
// less probable symbol in the lower Qe of the interval and the more
// probable one above it, exchanging them when the upper part is the
// smaller.
func (d *Decoder) Decode(cx *Context) int {
	s := &table[cx.I]
	qe := s.qe
	d.a -= qe
	var bit int
	if d.c>>16 < qe {
		// LPS exchange.
		if d.a < qe {
			bit = int(cx.MPS)
			cx.I = s.nmps
		} else {
			bit = int(1 - cx.MPS)
			if s.swap {
				cx.MPS = 1 - cx.MPS
			}
			cx.I = s.nlps
		}
		d.a = qe
	} else {
		d.c -= qe << 16
		if d.a&0x8000 != 0 {
			return int(cx.MPS)
		}
		// MPS exchange.
		if d.a < qe {
			bit = int(1 - cx.MPS)
			if s.swap {
				cx.MPS = 1 - cx.MPS
			}
			cx.I = s.nlps
		} else {
			bit = int(cx.MPS)
			cx.I = s.nmps
		}
	}
	for {
		if d.ct == 0 {
			d.byteIn()
		}
		d.a <<= 1
		d.c <<= 1
		d.ct--
		if d.a&0x8000 != 0 {
			break
		}
	}
	return bit
}
