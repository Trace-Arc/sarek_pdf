// Package sfnt reads TrueType fonts (OpenType fonts with glyf outlines)
// for embedding in generated PDF files: character-to-glyph mapping,
// advance widths, vertical metrics, embedding permissions and
// subsetting. Everything follows the OpenType specification; all reads
// are bounds-checked, so hostile font files fail with an error.
package sfnt

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"sync"
)

var be = binary.BigEndian

// ErrUnsupported is wrapped by errors for valid fonts this package
// cannot embed yet (CFF outlines).
var ErrUnsupported = errors.New("sfnt: unsupported font")

// Font is a parsed font. It is immutable and safe for concurrent use.
type Font struct {
	tables     map[string][]byte
	unitsPerEm int
	numGlyphs  int
	advances   []uint16 // per glyph, from hmtx
	bmp        map[rune]uint16
	groups     []group // format 12 groups, sorted, for characters beyond the BMP
	longLoca   bool

	layoutOnce sync.Once
	lay        *layout // GSUB, GPOS, GDEF, read on first use

	locaOnce sync.Once
	loca     []uint32 // glyph offsets, read on first use
	locaErr  error

	PostScriptName string
	FamilyName     string
	// Metrics in font units.
	Ascent, Descent, LineGap, CapHeight int // Descent is negative
	XMin, YMin, XMax, YMax              int
	ItalicAngle                         float64
	Weight                              int // usWeightClass, 100..900
	FixedPitch                          bool
	// NoSubsetting: the font's licence allows embedding only the whole font.
	NoSubsetting bool
}

type group struct{ start, end, glyph uint32 }

// Parse reads the font at index of a font collection (.ttc), or the font
// in a single font file when index is 0.
func Parse(data []byte, index int) (*Font, error) {
	off := 0
	if len(data) >= 12 && string(data[:4]) == "ttcf" {
		n := int(be.Uint32(data[8:]))
		if index < 0 || index >= n || 12+4*(index+1) > len(data) {
			return nil, fmt.Errorf("sfnt: font %d not in collection of %d", index, n)
		}
		off = int(be.Uint32(data[12+4*index:]))
	} else if index != 0 {
		return nil, errors.New("sfnt: not a font collection")
	}
	if off+12 > len(data) {
		return nil, errors.New("sfnt: truncated font")
	}
	switch v := be.Uint32(data[off:]); v {
	case 0x00010000, 0x74727565: // TrueType outlines ("true")
	case 0x4F54544F: // "OTTO"
		return nil, fmt.Errorf("%w: CFF outlines", ErrUnsupported)
	default:
		return nil, fmt.Errorf("sfnt: not a TrueType font (version %#x)", v)
	}
	f := &Font{tables: map[string][]byte{}}
	n := int(be.Uint16(data[off+4:]))
	for i := 0; i < n; i++ {
		rec := off + 12 + 16*i
		if rec+16 > len(data) {
			return nil, errors.New("sfnt: truncated table directory")
		}
		to, tl := uint64(be.Uint32(data[rec+8:])), uint64(be.Uint32(data[rec+12:]))
		if to+tl > uint64(len(data)) {
			return nil, fmt.Errorf("sfnt: table %q outside the file", data[rec:rec+4])
		}
		f.tables[string(data[rec:rec+4])] = data[to : to+tl]
	}
	for _, t := range []string{"head", "hhea", "maxp", "hmtx", "cmap", "loca", "glyf"} {
		if f.tables[t] == nil {
			return nil, fmt.Errorf("sfnt: missing %s table", t)
		}
	}
	if err := f.parseMetrics(); err != nil {
		return nil, err
	}
	if err := f.parseCmap(); err != nil {
		return nil, err
	}
	f.parseNames()
	return f, nil
}

func (f *Font) parseMetrics() error {
	head, hhea, maxp := f.tables["head"], f.tables["hhea"], f.tables["maxp"]
	if len(head) < 54 || len(hhea) < 36 || len(maxp) < 6 {
		return errors.New("sfnt: truncated head, hhea or maxp table")
	}
	f.unitsPerEm = int(be.Uint16(head[18:]))
	if f.unitsPerEm < 16 || f.unitsPerEm > 16384 {
		return fmt.Errorf("sfnt: invalid unitsPerEm %d", f.unitsPerEm)
	}
	f.XMin, f.YMin = int(int16(be.Uint16(head[36:]))), int(int16(be.Uint16(head[38:])))
	f.XMax, f.YMax = int(int16(be.Uint16(head[40:]))), int(int16(be.Uint16(head[42:])))
	f.longLoca = be.Uint16(head[50:]) == 1
	f.numGlyphs = int(be.Uint16(maxp[4:]))
	if f.numGlyphs == 0 {
		return errors.New("sfnt: font has no glyphs")
	}
	f.Ascent = int(int16(be.Uint16(hhea[4:])))
	f.Descent = int(int16(be.Uint16(hhea[6:])))
	f.LineGap = int(int16(be.Uint16(hhea[8:])))
	nh := int(be.Uint16(hhea[34:]))
	hmtx := f.tables["hmtx"]
	if nh == 0 || nh > f.numGlyphs || len(hmtx) < 4*nh {
		return errors.New("sfnt: invalid horizontal metrics")
	}
	f.advances = make([]uint16, f.numGlyphs)
	for g := range f.advances {
		if g < nh {
			f.advances[g] = be.Uint16(hmtx[4*g:])
		} else {
			f.advances[g] = f.advances[nh-1] // monospaced tail shares the last advance
		}
	}
	f.Weight, f.CapHeight = 400, f.Ascent
	if os2 := f.tables["OS/2"]; len(os2) >= 78 {
		fsType := be.Uint16(os2[8:])
		if fsType&0x000F == 0x0002 { // restricted licence embedding
			return errors.New("sfnt: the font's licence does not allow embedding")
		}
		if fsType&0x0200 != 0 {
			return errors.New("sfnt: the font's licence allows embedding bitmaps only")
		}
		f.NoSubsetting = fsType&0x0100 != 0
		f.Weight = int(be.Uint16(os2[4:]))
		// The typographic metrics, when the font says to use them.
		if be.Uint16(os2[62:])&(1<<7) != 0 {
			f.Ascent = int(int16(be.Uint16(os2[68:])))
			f.Descent = int(int16(be.Uint16(os2[70:])))
			f.LineGap = int(int16(be.Uint16(os2[72:])))
		}
		if be.Uint16(os2[0:]) >= 2 && len(os2) >= 90 {
			f.CapHeight = int(int16(be.Uint16(os2[88:])))
		}
	}
	if post := f.tables["post"]; len(post) >= 16 {
		f.ItalicAngle = float64(int32(be.Uint32(post[4:]))) / 65536
		f.FixedPitch = be.Uint32(post[12:]) != 0
	}
	return nil
}

// parseCmap reads the best Unicode subtable: format 12 (all of Unicode)
// and format 4 (the Basic Multilingual Plane).
func (f *Font) parseCmap() error {
	cmap := f.tables["cmap"]
	if len(cmap) < 4 {
		return errors.New("sfnt: truncated cmap")
	}
	var f4, f12 []byte
	n := int(be.Uint16(cmap[2:]))
	for i := 0; i < n; i++ {
		rec := 4 + 8*i
		if rec+8 > len(cmap) {
			break
		}
		pid, eid, off := be.Uint16(cmap[rec:]), be.Uint16(cmap[rec+2:]), int(be.Uint32(cmap[rec+4:]))
		unicode := pid == 0 || (pid == 3 && (eid == 1 || eid == 10))
		if !unicode || off+4 > len(cmap) {
			continue
		}
		switch be.Uint16(cmap[off:]) {
		case 4:
			f4 = cmap[off:]
		case 12:
			f12 = cmap[off:]
		}
	}
	if f4 == nil && f12 == nil {
		return errors.New("sfnt: no Unicode cmap subtable")
	}
	f.bmp = map[rune]uint16{}
	if f12 != nil {
		if len(f12) < 16 {
			return errors.New("sfnt: truncated cmap format 12")
		}
		ng := int(be.Uint32(f12[12:]))
		if ng > (len(f12)-16)/12 {
			return errors.New("sfnt: truncated cmap format 12 groups")
		}
		for i := 0; i < ng; i++ {
			g := f12[16+12*i:]
			gr := group{be.Uint32(g), be.Uint32(g[4:]), be.Uint32(g[8:])}
			if gr.end < gr.start || gr.end > 0x10FFFF {
				continue
			}
			f.groups = append(f.groups, gr)
		}
		sort.Slice(f.groups, func(i, j int) bool { return f.groups[i].start < f.groups[j].start })
		return nil
	}
	if len(f4) < 14 {
		return errors.New("sfnt: truncated cmap format 4")
	}
	segX2 := int(be.Uint16(f4[6:]))
	if 16+4*segX2 > len(f4) {
		return errors.New("sfnt: truncated cmap format 4 segments")
	}
	ends, starts := f4[14:], f4[16+segX2:]
	deltas, ranges := f4[16+2*segX2:], f4[16+3*segX2:]
	// Segments are sorted and disjoint in a valid font, so at most 65,536
	// characters are mapped; a font claiming more is not read further.
	budget := 1 << 17
	for s := 0; s < segX2/2 && budget > 0; s++ {
		end, start := int(be.Uint16(ends[2*s:])), int(be.Uint16(starts[2*s:]))
		delta, ro := be.Uint16(deltas[2*s:]), int(be.Uint16(ranges[2*s:]))
		for c := start; c <= end && c != 0xFFFF && budget > 0; c++ {
			budget--
			var g uint16
			if ro == 0 {
				g = uint16(c) + delta
			} else {
				// The offset is relative to the idRangeOffset entry itself.
				at := 16 + 3*segX2 + 2*s + ro + 2*(c-start)
				if at+2 > len(f4) {
					break
				}
				if g = be.Uint16(f4[at:]); g != 0 {
					g += delta
				}
			}
			if g != 0 && int(g) < f.numGlyphs {
				f.bmp[rune(c)] = g
			}
		}
	}
	return nil
}

func (f *Font) parseNames() {
	name := f.tables["name"]
	if len(name) < 6 {
		return
	}
	n, strs := int(be.Uint16(name[2:])), int(be.Uint16(name[4:]))
	for i := 0; i < n; i++ {
		rec := 6 + 12*i
		if rec+12 > len(name) {
			return
		}
		pid, id := be.Uint16(name[rec:]), be.Uint16(name[rec+6:])
		ln, off := int(be.Uint16(name[rec+8:])), int(be.Uint16(name[rec+10:]))
		if strs+off+ln > len(name) || (id != 1 && id != 6) {
			continue
		}
		raw := name[strs+off : strs+off+ln]
		var s string
		if pid == 0 || pid == 3 { // UTF-16BE
			rs := make([]rune, 0, ln/2)
			for k := 0; k+1 < len(raw); k += 2 {
				rs = append(rs, rune(be.Uint16(raw[k:])))
			}
			s = string(rs)
		} else {
			s = string(raw)
		}
		if id == 6 && f.PostScriptName == "" {
			f.PostScriptName = psName(s)
		} else if id == 1 && f.FamilyName == "" {
			f.FamilyName = s
		}
	}
}

// psName keeps the characters a PostScript name may contain.
func psName(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s) && len(b) < 63; i++ {
		if c := s[i]; c > 0x20 && c < 0x7F && c != '(' && c != ')' && c != '[' && c != ']' &&
			c != '{' && c != '}' && c != '<' && c != '>' && c != '/' && c != '%' {
			b = append(b, c)
		}
	}
	return string(b)
}

// UnitsPerEm returns the size of the em square in font units.
func (f *Font) UnitsPerEm() int { return f.unitsPerEm }

// NumGlyphs returns the number of glyphs.
func (f *Font) NumGlyphs() int { return f.numGlyphs }

// GlyphIndex returns the glyph for r, and false when the font has none.
func (f *Font) GlyphIndex(r rune) (uint16, bool) {
	if f.groups != nil {
		i := sort.Search(len(f.groups), func(i int) bool { return f.groups[i].end >= uint32(r) })
		if i < len(f.groups) && f.groups[i].start <= uint32(r) {
			g := f.groups[i].glyph + uint32(r) - f.groups[i].start
			if g != 0 && g < uint32(f.numGlyphs) {
				return uint16(g), true
			}
		}
		return 0, false
	}
	g, ok := f.bmp[r]
	return g, ok
}

// GlyphBounds returns the horizontal extent of glyph g's outline in font
// units; ok is false for an empty glyph.
func (f *Font) GlyphBounds(g uint16) (xMin, xMax int, ok bool) {
	f.locaOnce.Do(func() { f.loca, f.locaErr = f.locations() })
	if f.locaErr != nil || int(g) >= f.numGlyphs {
		return 0, 0, false
	}
	data := f.tables["glyf"][f.loca[g]:f.loca[g+1]]
	if len(data) < 10 {
		return 0, 0, false
	}
	return int(int16(be.Uint16(data[2:]))), int(int16(be.Uint16(data[6:]))), true
}

// Advance returns the advance width of glyph g in font units.
func (f *Font) Advance(g uint16) int {
	if int(g) < len(f.advances) {
		return int(f.advances[g])
	}
	return 0
}
