package sfnt

import (
	"errors"
	"sort"
)

// Composite glyph component flags (OpenType 'glyf').
const (
	argsAreWords    = 0x0001
	haveScale       = 0x0008
	moreComponents  = 0x0020
	haveXYScale     = 0x0040
	haveTwoByTwo    = 0x0080
	maxCompositeOps = 1 << 20 // bound on component records read for one subset
)

// Subset returns a TrueType font program holding the outlines of glyphs,
// of glyph 0 (.notdef) and of every component of a composite glyph among
// them. Other glyphs keep their index but are empty, so glyph indices,
// and the text that uses them, stay valid. The program has the tables a
// PDF needs for a TrueType font (ISO 32000-2 §9.9): head, hhea, maxp,
// hmtx, loca, glyf and, when present, cvt, fpgm and prep.
//
// When the font's licence forbids subsetting, all glyphs are kept.
func (f *Font) Subset(glyphs []uint16) ([]byte, error) {
	loca, err := f.locations()
	if err != nil {
		return nil, err
	}
	glyf := f.tables["glyf"]
	keep := make([]bool, f.numGlyphs)
	work := []uint16{0}
	if f.NoSubsetting {
		work = work[:0]
		for i := range keep {
			keep[i] = true
		}
	}
	for _, g := range glyphs {
		if int(g) < f.numGlyphs && !keep[g] {
			work = append(work, g)
		}
	}
	ops := 0
	for len(work) > 0 {
		g := work[len(work)-1]
		work = work[:len(work)-1]
		if keep[g] {
			continue
		}
		keep[g] = true
		data := glyf[loca[g]:loca[g+1]]
		if len(data) < 10 || int16(be.Uint16(data)) >= 0 {
			continue // empty or simple glyph
		}
		// A composite glyph: keep its components too.
		for p := 10; p+4 <= len(data); {
			if ops++; ops > maxCompositeOps {
				return nil, errors.New("sfnt: composite glyphs nest too deeply")
			}
			flags, comp := be.Uint16(data[p:]), be.Uint16(data[p+2:])
			if int(comp) < f.numGlyphs && !keep[comp] {
				work = append(work, comp)
			}
			p += 4
			if flags&argsAreWords != 0 {
				p += 4
			} else {
				p += 2
			}
			switch {
			case flags&haveScale != 0:
				p += 2
			case flags&haveXYScale != 0:
				p += 4
			case flags&haveTwoByTwo != 0:
				p += 8
			}
			if flags&moreComponents == 0 {
				break
			}
		}
	}

	// glyf and loca: kept glyphs copied, 4-byte aligned; long offsets.
	var newGlyf []byte
	newLoca := make([]byte, 4*(f.numGlyphs+1))
	for g := 0; g < f.numGlyphs; g++ {
		be.PutUint32(newLoca[4*g:], uint32(len(newGlyf)))
		if keep[g] {
			newGlyf = append(newGlyf, glyf[loca[g]:loca[g+1]]...)
			for len(newGlyf)%4 != 0 {
				newGlyf = append(newGlyf, 0)
			}
		}
	}
	be.PutUint32(newLoca[4*f.numGlyphs:], uint32(len(newGlyf)))

	// hmtx with one full record per glyph; unused glyphs are zero, which
	// compresses to almost nothing.
	hmtx, nh := f.tables["hmtx"], int(be.Uint16(f.tables["hhea"][34:]))
	newHmtx := make([]byte, 4*f.numGlyphs)
	for g := 0; g < f.numGlyphs; g++ {
		if !keep[g] {
			continue
		}
		be.PutUint16(newHmtx[4*g:], f.advances[g])
		lsb := 4*nh + 2*(g-nh) // left side bearing of a glyph past the long records
		if g < nh {
			lsb = 4*g + 2
		}
		if lsb+2 <= len(hmtx) {
			copy(newHmtx[4*g+2:], hmtx[lsb:lsb+2])
		}
	}

	head := append([]byte(nil), f.tables["head"]...)
	be.PutUint32(head[8:], 0)  // checkSumAdjustment, set below
	be.PutUint16(head[50:], 1) // long loca offsets
	hhea := append([]byte(nil), f.tables["hhea"]...)
	be.PutUint16(hhea[34:], uint16(f.numGlyphs))

	tables := map[string][]byte{
		"head": head, "hhea": hhea, "maxp": f.tables["maxp"], "hmtx": newHmtx,
		"loca": newLoca, "glyf": newGlyf,
	}
	for _, t := range []string{"cvt ", "fpgm", "prep"} {
		if d := f.tables[t]; d != nil {
			tables[t] = d
		}
	}
	return assemble(tables), nil
}

// locations returns the glyph offsets from loca, checked against glyf.
func (f *Font) locations() ([]uint32, error) {
	loca, glyf := f.tables["loca"], f.tables["glyf"]
	out := make([]uint32, f.numGlyphs+1)
	for i := range out {
		var v uint32
		if f.longLoca {
			if 4*i+4 > len(loca) {
				return nil, errors.New("sfnt: truncated loca")
			}
			v = be.Uint32(loca[4*i:])
		} else {
			if 2*i+2 > len(loca) {
				return nil, errors.New("sfnt: truncated loca")
			}
			v = 2 * uint32(be.Uint16(loca[2*i:]))
		}
		if v > uint32(len(glyf)) || (i > 0 && v < out[i-1]) {
			return nil, errors.New("sfnt: invalid loca offsets")
		}
		out[i] = v
	}
	return out, nil
}

// assemble writes a font file: the table directory sorted by tag, each
// table 4-byte aligned with its checksum, and the whole-file checksum
// adjustment in head.
func assemble(tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	n := len(tags)
	es := 0
	for 1<<(es+1) <= n {
		es++
	}
	size := 12 + 16*n
	for _, t := range tags {
		size += (len(tables[t]) + 3) &^ 3
	}
	out := make([]byte, 12+16*n, size)
	be.PutUint32(out, 0x00010000)
	be.PutUint16(out[4:], uint16(n))
	be.PutUint16(out[6:], uint16(16<<es))
	be.PutUint16(out[8:], uint16(es))
	be.PutUint16(out[10:], uint16(16*n-16<<es))
	headAt := 0
	for i, t := range tags {
		d := tables[t]
		rec := out[12+16*i:]
		copy(rec, t)
		be.PutUint32(rec[4:], checksum(d))
		be.PutUint32(rec[8:], uint32(len(out)))
		be.PutUint32(rec[12:], uint32(len(d)))
		if t == "head" {
			headAt = len(out)
		}
		out = append(out, d...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	be.PutUint32(out[headAt+8:], 0xB1B0AFBA-checksum(out))
	return out
}

func checksum(b []byte) uint32 {
	var s uint32
	for i := 0; i < len(b); i += 4 {
		var w [4]byte
		copy(w[:], b[i:])
		s += be.Uint32(w[:])
	}
	return s
}
