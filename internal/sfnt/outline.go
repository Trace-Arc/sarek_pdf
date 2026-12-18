package sfnt

import (
	"errors"
	"fmt"
)

// OutlineSink receives a glyph's outline, in font units, y up.
type OutlineSink interface {
	MoveTo(x, y float64)
	LineTo(x, y float64)
	QuadTo(cx, cy, x, y float64)
	Close()
}

// ParseOutlines reads a TrueType font for drawing its glyphs, as fonts
// embedded in PDF files are: often a subset without the tables a font
// installed for text needs (cmap, hhea, hmtx, name). Only head, maxp,
// loca and glyf are required; the cmap subtables are kept when present,
// for CmapLookup. An OpenType font with PostScript outlines needs head,
// maxp and CFF instead; its outlines are read from CFF.
func ParseOutlines(data []byte, index int) (*Font, error) {
	off := 0
	if len(data) >= 12 && string(data[:4]) == "ttcf" {
		n := int(be.Uint32(data[8:]))
		if index < 0 || index >= n || 12+4*(index+1) > len(data) {
			return nil, fmt.Errorf("sfnt: font %d not in collection of %d", index, n)
		}
		off = int(be.Uint32(data[12+4*index:]))
	}
	if off+12 > len(data) {
		return nil, errors.New("sfnt: truncated font")
	}
	switch v := be.Uint32(data[off:]); v {
	case 0x00010000, 0x74727565:
	case 0x4F54544F:
	default:
		return nil, fmt.Errorf("sfnt: not a TrueType font (version %#x)", v)
	}
	f := &Font{tables: map[string][]byte{}}
	n := int(be.Uint16(data[off+4:]))
	for i := 0; i < n; i++ {
		rec := off + 12 + 16*i
		if rec+16 > len(data) {
			break
		}
		to, tl := uint64(be.Uint32(data[rec+8:])), uint64(be.Uint32(data[rec+12:]))
		if to > uint64(len(data)) {
			continue
		}
		// A table running past the end of a damaged file keeps what is there.
		f.tables[string(data[rec:rec+4])] = data[to:min(to+tl, uint64(len(data)))]
	}
	head, maxp := f.tables["head"], f.tables["maxp"]
	if len(head) < 54 || len(maxp) < 6 || (f.tables["CFF "] == nil && (f.tables["glyf"] == nil || f.tables["loca"] == nil)) {
		return nil, errors.New("sfnt: missing head, maxp, loca or glyf table")
	}
	f.unitsPerEm = int(be.Uint16(head[18:]))
	if f.unitsPerEm < 16 || f.unitsPerEm > 16384 {
		f.unitsPerEm = 1000
	}
	f.longLoca = be.Uint16(head[50:]) == 1
	f.numGlyphs = int(be.Uint16(maxp[4:]))
	if hhea, hmtx := f.tables["hhea"], f.tables["hmtx"]; len(hhea) >= 36 {
		nh := int(be.Uint16(hhea[34:]))
		if nh > 0 && nh <= f.numGlyphs && len(hmtx) >= 4*nh {
			f.advances = make([]uint16, f.numGlyphs)
			for g := range f.advances {
				f.advances[g] = be.Uint16(hmtx[4*min(g, nh-1):])
			}
		}
	}
	return f, nil
}

// CFF returns the font's CFF table: its outlines when it has PostScript
// outlines, or nil.
func (f *Font) CFF() []byte { return f.tables["CFF "] }

// UnitsPerEm and the cmap subtables of an outline font are read by
// ParseOutlines; CmapLookup maps a character code to a glyph through the
// subtable for platform pid and encoding eid (formats 0, 4, 6 and 12).
func (f *Font) CmapLookup(pid, eid uint16, code uint32) (uint16, bool) {
	sub := f.cmapSubtable(pid, eid)
	if sub == nil {
		return 0, false
	}
	g := cmapGlyph(sub, code)
	return g, g != 0 && int(g) < f.numGlyphs
}

// HasCmap reports whether the font has a cmap subtable for pid and eid.
func (f *Font) HasCmap(pid, eid uint16) bool { return f.cmapSubtable(pid, eid) != nil }

func (f *Font) cmapSubtable(pid, eid uint16) []byte {
	cmap := f.tables["cmap"]
	if len(cmap) < 4 {
		return nil
	}
	n := int(be.Uint16(cmap[2:]))
	for i := 0; i < n; i++ {
		rec := 4 + 8*i
		if rec+8 > len(cmap) {
			break
		}
		if be.Uint16(cmap[rec:]) == pid && be.Uint16(cmap[rec+2:]) == eid {
			if off := int(be.Uint32(cmap[rec+4:])); off+4 <= len(cmap) {
				return cmap[off:]
			}
		}
	}
	return nil
}

// cmapGlyph looks code up in one cmap subtable.
func cmapGlyph(t []byte, code uint32) uint16 {
	if len(t) < 6 {
		return 0
	}
	switch be.Uint16(t) {
	case 0:
		if code < 256 && 6+int(code) < len(t) {
			return uint16(t[6+code])
		}
	case 4:
		if len(t) < 14 || code > 0xFFFF {
			return 0
		}
		segX2 := int(be.Uint16(t[6:]))
		if 16+4*segX2 > len(t) {
			return 0
		}
		c := int(code)
		for s := 0; s < segX2/2; s++ {
			end := int(be.Uint16(t[14+2*s:]))
			if c > end {
				continue
			}
			start := int(be.Uint16(t[16+segX2+2*s:]))
			if c < start {
				return 0
			}
			delta := be.Uint16(t[16+2*segX2+2*s:])
			ro := int(be.Uint16(t[16+3*segX2+2*s:]))
			if ro == 0 {
				return uint16(c) + delta
			}
			at := 16 + 3*segX2 + 2*s + ro + 2*(c-start)
			if at+2 > len(t) {
				return 0
			}
			if g := be.Uint16(t[at:]); g != 0 {
				return g + delta
			}
			return 0
		}
	case 6:
		if len(t) < 10 {
			return 0
		}
		first, count := uint32(be.Uint16(t[6:])), uint32(be.Uint16(t[8:]))
		if code >= first && code-first < count && 10+2*int(code-first)+2 <= len(t) {
			return be.Uint16(t[10+2*(code-first):])
		}
	case 12:
		if len(t) < 16 {
			return 0
		}
		ng := int(be.Uint32(t[12:]))
		for i := 0; i < ng && 16+12*i+12 <= len(t); i++ {
			g := t[16+12*i:]
			if s, e := be.Uint32(g), be.Uint32(g[4:]); code >= s && code <= e {
				return uint16(be.Uint32(g[8:]) + code - s)
			}
		}
	}
	return 0
}

// Outline sends glyph g's outline to sink. Composite glyphs are
// assembled from their components, to a limited depth.
func (f *Font) Outline(g uint16, sink OutlineSink) error {
	f.locaOnce.Do(func() { f.loca, f.locaErr = f.locations() })
	if f.locaErr != nil {
		return f.locaErr
	}
	return f.outline(g, sink, [6]float64{1, 0, 0, 1, 0, 0}, 0)
}

func (f *Font) glyphData(g uint16) []byte {
	if int(g) >= f.numGlyphs || int(g)+1 >= len(f.loca) {
		return nil
	}
	glyf := f.tables["glyf"]
	a, b := f.loca[g], f.loca[g+1]
	if a >= b || int(b) > len(glyf) {
		return nil
	}
	return glyf[a:b]
}

func (f *Font) outline(g uint16, sink OutlineSink, m [6]float64, depth int) error {
	if depth > 8 {
		return errors.New("sfnt: composite glyphs nested too deep")
	}
	d := f.glyphData(g)
	if len(d) < 10 {
		return nil // an empty glyph (a space)
	}
	nc := int(int16(be.Uint16(d)))
	if nc >= 0 {
		return simpleOutline(d, nc, sink, m)
	}
	// Composite: components, each with an offset or a transformation.
	const (
		argsWords = 0x0001
		argsXY    = 0x0002
		scale     = 0x0008
		more      = 0x0020
		xyScale   = 0x0040
		twoByTwo  = 0x0080
	)
	p := 10
	for {
		if p+4 > len(d) {
			return nil
		}
		flags, comp := be.Uint16(d[p:]), be.Uint16(d[p+2:])
		p += 4
		var dx, dy float64
		if flags&argsWords != 0 {
			if p+4 > len(d) {
				return nil
			}
			dx, dy = float64(int16(be.Uint16(d[p:]))), float64(int16(be.Uint16(d[p+2:])))
			p += 4
		} else {
			if p+2 > len(d) {
				return nil
			}
			dx, dy = float64(int8(d[p])), float64(int8(d[p+1]))
			p += 2
		}
		if flags&argsXY == 0 {
			dx, dy = 0, 0 // anchor points matched: rare; placed at the origin
		}
		f2 := func() float64 { v := float64(int16(be.Uint16(d[p:]))) / 16384; p += 2; return v }
		a, b, c, e := 1.0, 0.0, 0.0, 1.0
		switch {
		case flags&scale != 0 && p+2 <= len(d):
			a = f2()
			e = a
		case flags&xyScale != 0 && p+4 <= len(d):
			a, e = f2(), f2()
		case flags&twoByTwo != 0 && p+8 <= len(d):
			a, b, c, e = f2(), f2(), f2(), f2()
		}
		// Component transformation, then the parent's.
		cm := [6]float64{a, b, c, e, dx, dy}
		mm := [6]float64{
			cm[0]*m[0] + cm[1]*m[2], cm[0]*m[1] + cm[1]*m[3],
			cm[2]*m[0] + cm[3]*m[2], cm[2]*m[1] + cm[3]*m[3],
			cm[4]*m[0] + cm[5]*m[2] + m[4], cm[4]*m[1] + cm[5]*m[3] + m[5],
		}
		if err := f.outline(comp, sink, mm, depth+1); err != nil {
			return err
		}
		if flags&more == 0 {
			return nil
		}
	}
}

// simpleOutline decodes a simple glyph: contours of on- and off-curve
// points, an off-curve point between two others implying an on-curve
// point midway.
func simpleOutline(d []byte, nc int, sink OutlineSink, m [6]float64) error {
	p := 10
	if p+2*nc+2 > len(d) {
		return nil
	}
	ends := make([]int, nc)
	for i := range ends {
		ends[i] = int(be.Uint16(d[p+2*i:]))
	}
	p += 2 * nc
	if nc == 0 {
		return nil
	}
	np := ends[nc-1] + 1
	if np > 1<<16 {
		return nil
	}
	il := int(be.Uint16(d[p:]))
	p += 2 + il
	flags := make([]byte, 0, np)
	for len(flags) < np && p < len(d) {
		fl := d[p]
		p++
		flags = append(flags, fl)
		if fl&8 != 0 && p < len(d) {
			for r := int(d[p]); r > 0 && len(flags) < np; r-- {
				flags = append(flags, fl)
			}
			p++
		}
	}
	if len(flags) < np {
		return nil
	}
	xs, ys := make([]float64, np), make([]float64, np)
	var v int
	for i := 0; i < np; i++ {
		fl := flags[i]
		switch {
		case fl&2 != 0:
			if p >= len(d) {
				return nil
			}
			if fl&16 != 0 {
				v += int(d[p])
			} else {
				v -= int(d[p])
			}
			p++
		case fl&16 == 0:
			if p+2 > len(d) {
				return nil
			}
			v += int(int16(be.Uint16(d[p:])))
			p += 2
		}
		xs[i] = float64(v)
	}
	v = 0
	for i := 0; i < np; i++ {
		fl := flags[i]
		switch {
		case fl&4 != 0:
			if p >= len(d) {
				return nil
			}
			if fl&32 != 0 {
				v += int(d[p])
			} else {
				v -= int(d[p])
			}
			p++
		case fl&32 == 0:
			if p+2 > len(d) {
				return nil
			}
			v += int(int16(be.Uint16(d[p:])))
			p += 2
		}
		ys[i] = float64(v)
	}
	tr := func(i int) (float64, float64) {
		x, y := xs[i], ys[i]
		return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
	}
	start := 0
	for _, end := range ends {
		if end < start || end >= np {
			return nil
		}
		n := end - start + 1
		on := func(k int) bool { return flags[start+(k%n)]&1 != 0 }
		pt := func(k int) (float64, float64) { return tr(start + (k % n)) }
		// Start at an on-curve point, or midway between two off-curve ones.
		first := -1
		for k := 0; k < n; k++ {
			if on(k) {
				first = k
				break
			}
		}
		// The points after the start, around to it: all n when the start
		// is a midpoint, the n-1 others when it is a point of the contour.
		var sx, sy float64
		count := n
		if first < 0 {
			x0, y0 := pt(0)
			x1, y1 := pt(1)
			sx, sy = (x0+x1)/2, (y0+y1)/2
			first = 1
		} else {
			sx, sy = pt(first)
			first++
			count = n - 1
		}
		sink.MoveTo(sx, sy)
		var cx, cy float64
		pending := false
		for k := first; k < first+count; k++ {
			x, y := pt(k)
			if on(k) {
				if pending {
					sink.QuadTo(cx, cy, x, y)
					pending = false
				} else {
					sink.LineTo(x, y)
				}
				continue
			}
			if pending {
				mx, my := (cx+x)/2, (cy+y)/2
				sink.QuadTo(cx, cy, mx, my)
			}
			cx, cy, pending = x, y, true
		}
		if pending {
			sink.QuadTo(cx, cy, sx, sy)
		}
		sink.Close()
		start = end + 1
	}
	return nil
}
