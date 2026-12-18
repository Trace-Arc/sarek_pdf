package jbig2

import "github.com/Trace-Arc/sarek_pdf/internal/mq"

// intDecoder is one arithmetic integer decoding procedure (A.2), with
// its own 512 contexts.
type intDecoder struct {
	cx [512]mq.Context
}

// decode returns the next integer, or ok false for out-of-band.
func (d *intDecoder) decode(dec *mq.Decoder) (int, bool) {
	prev := 1
	bit := func() int {
		v := dec.Decode(&d.cx[prev])
		if prev < 256 {
			prev = prev<<1 | v
		} else {
			prev = (prev<<1|v)&511 | 256
		}
		return v
	}
	s := bit()
	var n, off int
	switch {
	case bit() == 0:
		n, off = 2, 0
	case bit() == 0:
		n, off = 4, 4
	case bit() == 0:
		n, off = 6, 20
	case bit() == 0:
		n, off = 8, 84
	case bit() == 0:
		n, off = 12, 340
	default:
		n, off = 32, 4436
	}
	v := 0
	for i := 0; i < n; i++ {
		v = v<<1 | bit()
	}
	v += off
	if s == 1 {
		if v == 0 {
			return 0, false
		}
		return -v, true
	}
	return v, true
}

// idDecoder is the symbol ID decoding procedure (A.3).
type idDecoder struct {
	bits int
	cx   []mq.Context
}

func newIDDecoder(bits int) *idDecoder {
	return &idDecoder{bits: bits, cx: make([]mq.Context, 1<<uint(bits+1))}
}

func (d *idDecoder) decode(dec *mq.Decoder) int {
	prev := 1
	for i := 0; i < d.bits; i++ {
		prev = prev<<1 | dec.Decode(&d.cx[prev])
	}
	return prev - 1<<uint(d.bits)
}

// textDecoders are the integer decoders a text region uses (6.4.5),
// shared with the refinement and aggregate coding of a symbol
// dictionary.
type textDecoders struct {
	iadt, iafs, iads, iait, iari, iardw, iardh, iardx, iardy intDecoder
	iaid                                                     *idDecoder
}
