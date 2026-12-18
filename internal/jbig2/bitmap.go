// Package jbig2 decodes JBIG2 bi-level images (ITU-T T.88) as PDF embeds
// them: a page's segments, with optional global segments beside them.
package jbig2

import "errors"

var (
	errFormat = errors.New("jbig2: malformed data")
	// ErrUnsupported is returned for valid data this decoder does not
	// read: Huffman-coded symbol and text regions, and extended
	// templates.
	ErrUnsupported = errors.New("jbig2: unsupported coding")
)

// maxPixelsAll bounds one bitmap.
const maxPixelsAll = 1 << 30

// Bitmap is a bi-level image, one bit a pixel, most significant bit
// first, 1 black.
type Bitmap struct {
	W, H, Stride int
	Data         []byte
}

func newBitmap(w, h int) (*Bitmap, error) {
	if w < 0 || h < 0 || w > 1<<24 || h > 1<<24 || (h > 0 && w > maxPixelsAll/h) {
		return nil, errFormat
	}
	s := (w + 7) / 8
	return &Bitmap{W: w, H: h, Stride: s, Data: make([]byte, s*h)}, nil
}

// At returns the pixel at (x, y), 0 outside the bitmap.
func (b *Bitmap) At(x, y int) int {
	if x < 0 || y < 0 || x >= b.W || y >= b.H {
		return 0
	}
	return int(b.Data[y*b.Stride+x>>3]>>uint(7-x&7)) & 1
}

func (b *Bitmap) set(x, y, v int) {
	if x < 0 || y < 0 || x >= b.W || y >= b.H {
		return
	}
	i := y*b.Stride + x>>3
	m := byte(0x80) >> uint(x&7)
	if v != 0 {
		b.Data[i] |= m
	} else {
		b.Data[i] &^= m
	}
}

func (b *Bitmap) fill(v int) {
	f := byte(0)
	if v != 0 {
		f = 0xFF
	}
	for i := range b.Data {
		b.Data[i] = f
	}
}

// Combination operators (7.4.3.1.1, 7.4.8.5).
const (
	opOr = iota
	opAnd
	opXor
	opXnor
	opReplace
)

func combine(d, s byte, op int) byte {
	switch op {
	case opAnd:
		return d & s
	case opXor:
		return d ^ s
	case opXnor:
		return ^(d ^ s)
	case opReplace:
		return s
	}
	return d | s
}

// compose draws src onto b with its top left corner at (x, y).
func (b *Bitmap) compose(src *Bitmap, x, y, op int) {
	x0, y0 := max(x, 0), max(y, 0)
	x1, y1 := min(x+src.W, b.W), min(y+src.H, b.H)
	if x0 >= x1 || y0 >= y1 {
		return
	}
	if x&7 == 0 {
		// Whole bytes, but for the last partial one.
		for yy := y0; yy < y1; yy++ {
			d := b.Data[yy*b.Stride:]
			s := src.Data[(yy-y)*src.Stride:]
			for xx := x0; xx < x1; xx += 8 {
				n := min(8, x1-xx)
				mask := byte(0xFF) << uint(8-n)
				di, si := xx>>3, (xx-x)>>3
				v := combine(d[di], s[si], op)
				d[di] = d[di]&^mask | v&mask
			}
		}
		return
	}
	for yy := y0; yy < y1; yy++ {
		for xx := x0; xx < x1; xx++ {
			s := src.At(xx-x, yy-y)
			dv := b.At(xx, yy)
			v := int(combine(byte(dv), byte(s), op) & 1)
			b.set(xx, yy, v)
		}
	}
}
