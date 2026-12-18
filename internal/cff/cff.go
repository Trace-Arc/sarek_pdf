// Package cff reads Compact Font Format font programs (CFF version 1),
// as PDF files embed them (FontFile3 /Type1C and /CIDFontType0C) and as
// OpenType fonts with PostScript outlines carry them, and draws their
// glyphs from Type 2 charstrings.
package cff

import (
	"errors"
	"strconv"
)

// Sink receives a glyph's outline in glyph space, y up.
type Sink interface {
	MoveTo(x, y float64)
	LineTo(x, y float64)
	CubeTo(x1, y1, x2, y2, x, y float64)
	Close()
}

// Font is a parsed CFF font. It is read-only after Parse and safe for
// concurrent use.
type Font struct {
	charStrings index
	gsubrs      index
	strs        index
	// Per font dictionary: a name-keyed font has one, a CID-keyed font
	// one per entry of its FDArray.
	fds      []fontDict
	fdSelect []byte // glyph -> font dictionary; nil: all use fds[0]
	// charset gives each glyph its string ID (name-keyed) or CID.
	charset  []uint16
	cid      bool
	encoding [256]uint16 // code -> glyph, the font's built-in encoding
	byName   map[string]uint16
	byCID    map[uint16]uint16
}

type fontDict struct {
	subrs  index
	matrix [6]float64
}

// ErrInvalid reports a font program that cannot be read.
var ErrInvalid = errors.New("cff: invalid font")

// Parse reads a CFF font program (the first font of its set).
func Parse(data []byte) (*Font, error) {
	if len(data) < 4 || data[0] != 1 {
		return nil, ErrInvalid
	}
	p := int(data[2])
	_, p, err := readIndex(data, p) // names
	if err != nil {
		return nil, err
	}
	tops, p, err := readIndex(data, p)
	if err != nil || tops.n == 0 {
		return nil, ErrInvalid
	}
	f := &Font{}
	if f.strs, p, err = readIndex(data, p); err != nil {
		return nil, err
	}
	// A damaged global subroutine index leaves glyphs that do not use it.
	f.gsubrs, _, _ = readIndex(data, p)

	top := parseDict(tops.get(0))
	cs, ok := top.int(17)
	if !ok {
		return nil, ErrInvalid
	}
	if f.charStrings, _, err = readIndex(data, cs); err != nil || f.charStrings.n == 0 {
		return nil, ErrInvalid
	}
	n := f.charStrings.n
	topMatrix, hasTop := top.matrix()
	_, f.cid = top[1230]
	if f.cid {
		fdOff, ok := top.int(1236)
		if !ok {
			return nil, ErrInvalid
		}
		fdArray, _, err := readIndex(data, fdOff)
		if err != nil || fdArray.n == 0 {
			return nil, ErrInvalid
		}
		for i := 0; i < fdArray.n && i < 256; i++ {
			fd := parseDict(fdArray.get(i))
			m, ok := fd.matrix()
			switch {
			case ok && hasTop:
				m = mul(m, topMatrix)
			case !ok && hasTop:
				m = topMatrix
			case !ok:
				m = defaultMatrix
			}
			f.fds = append(f.fds, fontDict{subrs: privateSubrs(data, fd), matrix: m})
		}
		if off, ok := top.int(1237); ok {
			f.fdSelect = readFDSelect(data, off, n)
		}
	} else {
		m := defaultMatrix
		if hasTop {
			m = topMatrix
		}
		f.fds = []fontDict{{subrs: privateSubrs(data, top), matrix: m}}
	}
	cso, _ := top.int(15)
	f.charset = readCharset(data, cso, n, f.cid)
	if f.cid {
		f.byCID = make(map[uint16]uint16, len(f.charset))
		for g := len(f.charset) - 1; g >= 0; g-- {
			f.byCID[f.charset[g]] = uint16(g)
		}
	} else {
		f.byName = make(map[string]uint16, len(f.charset))
		for g := len(f.charset) - 1; g > 0; g-- {
			f.byName[f.str(f.charset[g])] = uint16(g)
		}
		eo, _ := top.int(16)
		f.readEncoding(data, eo)
	}
	return f, nil
}

var defaultMatrix = [6]float64{0.001, 0, 0, 0.001, 0, 0}

// mul is a times b, as PDF matrices.
func mul(a, b [6]float64) [6]float64 {
	return [6]float64{
		a[0]*b[0] + a[1]*b[2], a[0]*b[1] + a[1]*b[3],
		a[2]*b[0] + a[3]*b[2], a[2]*b[1] + a[3]*b[3],
		a[4]*b[0] + a[5]*b[2] + b[4], a[4]*b[1] + a[5]*b[3] + b[5],
	}
}

// privateSubrs reads the local subroutines of the Private DICT that
// font dictionary d points to.
func privateSubrs(data []byte, d dict) index {
	pv := d[18]
	if len(pv) != 2 {
		return index{}
	}
	size, off := int(pv[0]), int(pv[1])
	if off < 0 || size < 0 || off > len(data) || size > len(data)-off {
		return index{}
	}
	priv := parseDict(data[off : off+size])
	so, ok := priv.int(19)
	if !ok || so <= 0 || off+so > len(data) {
		return index{}
	}
	ix, _, _ := readIndex(data, off+so)
	return ix
}

func readFDSelect(data []byte, off, n int) []byte {
	if off <= 0 || off >= len(data) {
		return nil
	}
	sel := make([]byte, n)
	switch data[off] {
	case 0:
		if off+1+n > len(data) {
			return nil
		}
		copy(sel, data[off+1:off+1+n])
	case 3:
		if off+3 > len(data) {
			return nil
		}
		nr := int(data[off+1])<<8 | int(data[off+2])
		p := off + 3
		if p+3*nr+2 > len(data) {
			return nil
		}
		for i := 0; i < nr; i++ {
			first := int(data[p])<<8 | int(data[p+1])
			fd := data[p+2]
			next := int(data[p+3])<<8 | int(data[p+4])
			for g := first; g < next && g < n; g++ {
				sel[g] = fd
			}
			p += 3
		}
	default:
		return nil
	}
	return sel
}

// readCharset gives every glyph its string ID or CID (§13 of the CFF
// specification); glyph 0 is .notdef.
func readCharset(data []byte, off, n int, cid bool) []uint16 {
	cs := make([]uint16, n)
	switch {
	case off == 0 && !cid:
		// The ISOAdobe charset: glyph i is string i.
		for g := range cs {
			if g <= 228 {
				cs[g] = uint16(g)
			}
		}
		return cs
	case off <= 2 || off >= len(data):
		if cid {
			for g := range cs {
				cs[g] = uint16(g)
			}
			return cs
		}
		return nil // the expert charsets: names unknown
	}
	format, p, g := data[off], off+1, 1
	switch format {
	case 0:
		for ; g < n && p+2 <= len(data); g, p = g+1, p+2 {
			cs[g] = uint16(data[p])<<8 | uint16(data[p+1])
		}
	case 1, 2:
		for g < n {
			w := 3
			if format == 2 {
				w = 4
			}
			if p+w > len(data) {
				break
			}
			first := int(data[p])<<8 | int(data[p+1])
			left := int(data[p+2])
			if format == 2 {
				left = left<<8 | int(data[p+3])
			}
			p += w
			for k := 0; k <= left && g < n; k++ {
				cs[g] = uint16(first + k)
				g++
			}
		}
	}
	return cs
}

// readEncoding reads a name-keyed font's built-in encoding.
func (f *Font) readEncoding(data []byte, off int) {
	sidGlyph := func(sid uint16) uint16 { return f.byName[f.str(sid)] }
	switch {
	case off == 0:
		for c, sid := range standardEncoding {
			if sid != 0 {
				f.encoding[c] = sidGlyph(sid)
			}
		}
		return
	case off == 1 || off < 0 || off+2 > len(data):
		return
	}
	format, p := data[off], off+1
	switch format & 0x7f {
	case 0:
		nc := int(data[p])
		p++
		for g := 1; g <= nc && p < len(data); g, p = g+1, p+1 {
			f.encoding[data[p]] = uint16(g)
		}
	case 1:
		nr := int(data[p])
		p++
		g := 1
		for i := 0; i < nr && p+2 <= len(data); i, p = i+1, p+2 {
			first, left := int(data[p]), int(data[p+1])
			for k := 0; k <= left && first+k < 256; k++ {
				f.encoding[first+k] = uint16(g)
				g++
			}
		}
	default:
		return
	}
	if format&0x80 != 0 && p < len(data) {
		ns := int(data[p])
		p++
		for i := 0; i < ns && p+3 <= len(data); i, p = i+1, p+3 {
			sid := uint16(data[p+1])<<8 | uint16(data[p+2])
			f.encoding[data[p]] = sidGlyph(sid)
		}
	}
}

// NumGlyphs is the number of glyphs.
func (f *Font) NumGlyphs() int { return f.charStrings.n }

// CIDKeyed reports whether glyphs are selected by CID.
func (f *Font) CIDKeyed() bool { return f.cid }

// Matrix is the transformation from glyph g's space to text space.
func (f *Font) Matrix(g uint16) [6]float64 { return f.fds[f.fd(g)].matrix }

func (f *Font) fd(g uint16) int {
	if f.fdSelect != nil && int(g) < len(f.fdSelect) && int(f.fdSelect[g]) < len(f.fds) {
		return int(f.fdSelect[g])
	}
	return 0
}

// Encoding returns the glyph the font's built-in encoding gives code.
func (f *Font) Encoding(code byte) (uint16, bool) {
	g := f.encoding[code]
	return g, g != 0
}

// GlyphName returns glyph g's name in a name-keyed font, or "".
func (f *Font) GlyphName(g uint16) string {
	if f.cid || int(g) >= len(f.charset) {
		return ""
	}
	return f.str(f.charset[g])
}

func (f *Font) str(sid uint16) string {
	if int(sid) < len(standardStrings) {
		return standardStrings[sid]
	}
	return string(f.strs.get(int(sid) - len(standardStrings)))
}

// GlyphByName finds the glyph called name in a name-keyed font.
func (f *Font) GlyphByName(name string) (uint16, bool) {
	g, ok := f.byName[name]
	return g, ok
}

// GlyphByCID finds the glyph for a CID: through the charset of a
// CID-keyed font, and as the glyph index itself otherwise.
func (f *Font) GlyphByCID(cid uint32) (uint16, bool) {
	if !f.cid {
		return uint16(cid), cid < uint32(f.NumGlyphs())
	}
	if cid > 0xFFFF {
		return 0, false
	}
	g, ok := f.byCID[uint16(cid)]
	return g, ok
}

// ---- INDEX and DICT ----

// index is a CFF INDEX: count objects found by their offsets.
type index struct {
	n       int
	offSize int
	offs    []byte
	data    []byte // from the byte before the first object
}

func readIndex(b []byte, p int) (index, int, error) {
	if p < 0 || p+2 > len(b) {
		return index{}, p, ErrInvalid
	}
	n := int(b[p])<<8 | int(b[p+1])
	if n == 0 {
		return index{}, p + 2, nil
	}
	if p+3 > len(b) {
		return index{}, p, ErrInvalid
	}
	os := int(b[p+2])
	if os < 1 || os > 4 {
		return index{}, p, ErrInvalid
	}
	start := p + 3
	end := start + (n+1)*os
	if end > len(b) {
		return index{}, p, ErrInvalid
	}
	ix := index{n: n, offSize: os, offs: b[start:end]}
	last := ix.off(n)
	if last < 1 || last > len(b)-(end-1) {
		return index{}, p, ErrInvalid
	}
	ix.data = b[end-1 : end-1+last]
	return ix, end - 1 + last, nil
}

func (ix index) off(i int) int {
	v := 0
	for _, c := range ix.offs[i*ix.offSize : (i+1)*ix.offSize] {
		v = v<<8 | int(c)
	}
	return v
}

func (ix index) get(i int) []byte {
	if i < 0 || i >= ix.n {
		return nil
	}
	a, b := ix.off(i), ix.off(i+1)
	if a < 1 || b < a || b > len(ix.data) {
		return nil
	}
	return ix.data[a:b]
}

// dict is a parsed DICT: operands by operator (two-byte operators are
// 1200 plus their second byte).
type dict map[int][]float64

func (d dict) int(op int) (int, bool) {
	v := d[op]
	if len(v) == 0 {
		return 0, false
	}
	x := v[len(v)-1]
	if x < 0 || x > 1<<30 {
		return 0, false
	}
	return int(x), true
}

func (d dict) matrix() ([6]float64, bool) {
	v := d[1207]
	if len(v) != 6 {
		return [6]float64{}, false
	}
	return [6]float64(v), true
}

func parseDict(b []byte) dict {
	d := dict{}
	var ops []float64
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c <= 21:
			op := int(c)
			i++
			if c == 12 {
				if i >= len(b) {
					return d
				}
				op = 1200 + int(b[i])
				i++
			}
			d[op] = ops
			ops = nil
			continue
		case c == 28:
			if i+3 > len(b) {
				return d
			}
			ops = append(ops, float64(int16(uint16(b[i+1])<<8|uint16(b[i+2]))))
			i += 3
		case c == 29:
			if i+5 > len(b) {
				return d
			}
			ops = append(ops, float64(int32(uint32(b[i+1])<<24|uint32(b[i+2])<<16|uint32(b[i+3])<<8|uint32(b[i+4]))))
			i += 5
		case c == 30:
			v, n := realNumber(b[i+1:])
			ops = append(ops, v)
			i += 1 + n
		case c >= 32 && c <= 246:
			ops = append(ops, float64(int(c)-139))
			i++
		case c >= 247 && c <= 250:
			if i+2 > len(b) {
				return d
			}
			ops = append(ops, float64((int(c)-247)*256+int(b[i+1])+108))
			i += 2
		case c >= 251 && c <= 254:
			if i+2 > len(b) {
				return d
			}
			ops = append(ops, float64(-(int(c)-251)*256-int(b[i+1])-108))
			i += 2
		default:
			i++
		}
		if len(ops) > 48 {
			ops = ops[len(ops)-48:]
		}
	}
	return d
}

// realNumber reads a DICT real (packed decimal nibbles); n is the bytes
// read.
func realNumber(b []byte) (v float64, n int) {
	var s []byte
	for n < len(b) {
		c := b[n]
		n++
		for _, nib := range [2]byte{c >> 4, c & 15} {
			switch {
			case nib <= 9:
				s = append(s, '0'+nib)
			case nib == 0xa:
				s = append(s, '.')
			case nib == 0xb:
				s = append(s, 'E')
			case nib == 0xc:
				s = append(s, 'E', '-')
			case nib == 0xe:
				s = append(s, '-')
			case nib == 0xf:
				v, _ = strconv.ParseFloat(string(s), 64)
				return v, n
			}
		}
	}
	v, _ = strconv.ParseFloat(string(s), 64)
	return v, n
}
