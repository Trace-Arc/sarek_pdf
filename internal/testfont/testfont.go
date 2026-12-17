// Package testfont builds small TrueType fonts for tests. Test-only.
//
// Glyph 0 is .notdef; glyph i+1 is Glyphs[i]. Simple glyphs are filled
// rectangles; composite glyphs reference other glyphs by index.
package testfont

import (
	"encoding/binary"
	"sort"
	"unicode/utf16"
)

var be = binary.BigEndian

// Glyph describes one glyph.
type Glyph struct {
	Runes      []rune // characters mapped to the glyph
	Advance    int    // in units of 1/1000 em
	Components []int  // glyph indices; non-empty makes a composite glyph
	// Box is the outline (x0, y0, x1, y1) when set; otherwise the
	// outline spans the advance less 50 units on each side.
	Box *[4]int
}

// Font describes a font to build.
type Font struct {
	Name         string
	Glyphs       []Glyph
	FsType       uint16 // OS/2 embedding permissions
	ItalicAngle  float64
	Monospaced   bool
	ShortLoca    bool // write a short loca table
	Ascent       int  // default 800
	Descent      int  // default -200 (negative)
	CapHeight    int  // default 700
	Weight       int  // default 400
	OmitFormat12 bool // only a format 4 cmap even for characters beyond the BMP
	// Tables adds tables, such as GSUB, GPOS and GDEF built with the
	// helpers of otl.go.
	Tables map[string][]byte
}

// Build returns the font file.
func Build(f Font) []byte {
	if f.Ascent == 0 {
		f.Ascent, f.Descent = 800, -200
	}
	if f.CapHeight == 0 {
		f.CapHeight = 700
	}
	if f.Weight == 0 {
		f.Weight = 400
	}
	n := len(f.Glyphs) + 1
	glyphs := append([]Glyph{{Advance: 500}}, f.Glyphs...)

	var glyf []byte
	offsets := make([]int, n+1)
	for i, g := range glyphs {
		offsets[i] = len(glyf)
		if g.Box != nil {
			glyf = append(glyf, rectangle(g.Box[0], g.Box[1], g.Box[2], g.Box[3])...)
		} else if len(g.Components) == 0 {
			glyf = append(glyf, rectangle(50, 0, g.Advance-50, 700)...)
		} else {
			glyf = append(glyf, composite(g.Components)...)
		}
		for len(glyf)%4 != 0 {
			glyf = append(glyf, 0)
		}
	}
	offsets[n] = len(glyf)
	var loca []byte
	for _, o := range offsets {
		if f.ShortLoca {
			loca = be.AppendUint16(loca, uint16(o/2))
		} else {
			loca = be.AppendUint32(loca, uint32(o))
		}
	}
	var hmtx []byte
	for _, g := range glyphs {
		hmtx = be.AppendUint16(hmtx, uint16(g.Advance))
		hmtx = be.AppendUint16(hmtx, 50)
	}

	head := make([]byte, 54)
	be.PutUint32(head[0:], 0x00010000)
	be.PutUint32(head[12:], 0x5F0F3CF5) // magic
	be.PutUint16(head[18:], 1000)       // unitsPerEm
	be.PutUint16(head[36:], 0)
	be.PutUint16(head[38:], uint16(int16(f.Descent)))
	be.PutUint16(head[40:], 1000)
	be.PutUint16(head[42:], uint16(f.Ascent))
	if !f.ShortLoca {
		be.PutUint16(head[50:], 1)
	}

	hhea := make([]byte, 36)
	be.PutUint32(hhea[0:], 0x00010000)
	be.PutUint16(hhea[4:], uint16(f.Ascent))
	be.PutUint16(hhea[6:], uint16(int16(f.Descent)))
	be.PutUint16(hhea[34:], uint16(n))

	maxp := make([]byte, 32)
	be.PutUint32(maxp[0:], 0x00010000)
	be.PutUint16(maxp[4:], uint16(n))

	os2 := make([]byte, 96)
	be.PutUint16(os2[0:], 4)
	be.PutUint16(os2[4:], uint16(f.Weight))
	be.PutUint16(os2[8:], f.FsType)
	be.PutUint16(os2[62:], 1<<7) // USE_TYPO_METRICS
	be.PutUint16(os2[68:], uint16(f.Ascent))
	be.PutUint16(os2[70:], uint16(int16(f.Descent)))
	be.PutUint16(os2[88:], uint16(f.CapHeight))

	post := make([]byte, 32)
	be.PutUint32(post[0:], 0x00030000)
	be.PutUint32(post[4:], uint32(int32(f.ItalicAngle*65536)))
	if f.Monospaced {
		be.PutUint32(post[12:], 1)
	}

	tables := map[string][]byte{
		"head": head, "hhea": hhea, "maxp": maxp, "OS/2": os2, "post": post,
		"hmtx": hmtx, "loca": loca, "glyf": glyf, "cmap": cmap(glyphs, f.OmitFormat12),
		"name": name(f.Name),
	}
	for tag, t := range f.Tables {
		tables[tag] = t
	}
	return assemble(tables)
}

func rectangle(x0, y0, x1, y1 int) []byte {
	b := make([]byte, 0, 40)
	for _, v := range []int{1, x0, y0, x1, y1} { // one contour, then the bounding box
		b = be.AppendUint16(b, uint16(int16(v)))
	}
	b = be.AppendUint16(b, 3) // last point of the contour
	b = be.AppendUint16(b, 0) // no instructions
	b = append(b, 1, 1, 1, 1) // four on-curve points; coordinates are 2-byte deltas
	for _, d := range []int{x0, x1 - x0, 0, x0 - x1} {
		b = be.AppendUint16(b, uint16(int16(d)))
	}
	for _, d := range []int{y0, 0, y1 - y0, 0} {
		b = be.AppendUint16(b, uint16(int16(d)))
	}
	return b
}

func composite(comps []int) []byte {
	b := make([]byte, 0, 10+8*len(comps))
	for _, v := range []int{-1, 0, 0, 1000, 700} {
		b = be.AppendUint16(b, uint16(int16(v)))
	}
	for i, c := range comps {
		flags := uint16(0x0001 | 0x0002) // word arguments, x/y offsets
		if i < len(comps)-1 {
			flags |= 0x0020 // more components
		}
		b = be.AppendUint16(b, flags)
		b = be.AppendUint16(b, uint16(c))
		b = be.AppendUint16(b, 0)
		b = be.AppendUint16(b, uint16(100*i))
	}
	return b
}

type entry struct {
	r rune
	g uint16
}

func cmap(glyphs []Glyph, omit12 bool) []byte {
	var es []entry
	beyond := false
	for g, gl := range glyphs {
		for _, r := range gl.Runes {
			es = append(es, entry{r, uint16(g)})
			beyond = beyond || r > 0xFFFF
		}
	}
	sort.Slice(es, func(i, j int) bool { return es[i].r < es[j].r })

	// Format 4: one segment per BMP character, plus the final 0xFFFF one.
	var bmp []entry
	for _, e := range es {
		if e.r <= 0xFFFE {
			bmp = append(bmp, e)
		}
	}
	segs := len(bmp) + 1
	f4 := make([]byte, 16+8*segs)
	be.PutUint16(f4[0:], 4)
	be.PutUint16(f4[2:], uint16(len(f4)))
	be.PutUint16(f4[6:], uint16(2*segs))
	for i := 0; i < segs; i++ {
		r, delta := uint16(0xFFFF), uint16(1)
		if i < len(bmp) {
			r, delta = uint16(bmp[i].r), bmp[i].g-uint16(bmp[i].r)
		}
		be.PutUint16(f4[14+2*i:], r)            // end
		be.PutUint16(f4[16+2*segs+2*i:], r)     // start
		be.PutUint16(f4[16+4*segs+2*i:], delta) // delta
	}

	subtables := [][]byte{f4}
	ids := [][2]uint16{{3, 1}}
	if beyond && !omit12 {
		f12 := make([]byte, 16+12*len(es))
		be.PutUint16(f12[0:], 12)
		be.PutUint32(f12[4:], uint32(len(f12)))
		be.PutUint32(f12[12:], uint32(len(es)))
		for i, e := range es {
			be.PutUint32(f12[16+12*i:], uint32(e.r))
			be.PutUint32(f12[20+12*i:], uint32(e.r))
			be.PutUint32(f12[24+12*i:], uint32(e.g))
		}
		subtables = append(subtables, f12)
		ids = append(ids, [2]uint16{3, 10})
	}
	out := make([]byte, 4+8*len(subtables))
	be.PutUint16(out[2:], uint16(len(subtables)))
	for i, st := range subtables {
		be.PutUint16(out[4+8*i:], ids[i][0])
		be.PutUint16(out[6+8*i:], ids[i][1])
		be.PutUint32(out[8+8*i:], uint32(len(out)))
		out = append(out, st...)
	}
	return out
}

func name(family string) []byte {
	type rec struct {
		id uint16
		s  []uint16
	}
	ps := []rune(family)
	for i := range ps {
		if ps[i] == ' ' {
			ps[i] = '-'
		}
	}
	recs := []rec{{1, utf16.Encode([]rune(family))}, {6, utf16.Encode(ps)}}
	out := make([]byte, 6+12*len(recs))
	be.PutUint16(out[2:], uint16(len(recs)))
	be.PutUint16(out[4:], uint16(len(out)))
	var strs []byte
	for i, r := range recs {
		at := 6 + 12*i
		be.PutUint16(out[at:], 3)
		be.PutUint16(out[at+2:], 1)
		be.PutUint16(out[at+4:], 0x409)
		be.PutUint16(out[at+6:], r.id)
		be.PutUint16(out[at+8:], uint16(2*len(r.s)))
		be.PutUint16(out[at+10:], uint16(len(strs)))
		for _, u := range r.s {
			strs = be.AppendUint16(strs, u)
		}
	}
	return append(out, strs...)
}

func assemble(tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	out := make([]byte, 12+16*len(tags))
	be.PutUint32(out, 0x00010000)
	be.PutUint16(out[4:], uint16(len(tags)))
	for i, t := range tags {
		rec := out[12+16*i:]
		copy(rec, t)
		be.PutUint32(rec[8:], uint32(len(out)))
		be.PutUint32(rec[12:], uint32(len(tables[t])))
		out = append(out, tables[t]...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	return out
}

// Collection wraps fonts in a TrueType collection (.ttc).
func Collection(fonts ...[]byte) []byte {
	hdr := 12 + 4*len(fonts)
	out := make([]byte, hdr)
	copy(out, "ttcf")
	be.PutUint32(out[4:], 0x00010000)
	be.PutUint32(out[8:], uint32(len(fonts)))
	for i, f := range fonts {
		base := len(out)
		be.PutUint32(out[12+4*i:], uint32(base))
		// Table offsets in a collection are from the start of the file.
		g := append([]byte(nil), f...)
		n := int(be.Uint16(g[4:]))
		for k := 0; k < n; k++ {
			rec := g[12+16*k:]
			be.PutUint32(rec[8:], be.Uint32(rec[8:])+uint32(base))
		}
		out = append(out, g...)
	}
	return out
}
