package sfnt

import "sort"

// KernTable applies the pair kerning of the font's 'kern' table
// (OpenType 'kern', version 0, format 0 horizontal subtables) to pos: the
// advance of each glyph is adjusted by the value for it and the next
// glyph that is not a mark. Fonts keep kerning there instead of in GPOS,
// often for some scripts only; callers use it when GPOS has no kerning
// for the script.
func (f *Font) KernTable(buf []Glyph, pos []Position) {
	t := tbl(f.tables["kern"])
	if t == nil || t.u16(0) != 0 {
		return
	}
	l := f.otl()
	off := 4
	for n := t.u16(2); n > 0; n-- {
		sub := t[min(off, len(t)):]
		length, coverage := sub.u16(2), sub.u16(4)
		if length < 6 {
			return
		}
		off += length
		// Horizontal (bit 0), format 0 (high byte), not minimum values
		// (bit 1) nor cross-stream (bit 2).
		if coverage&0x0007 != 0x0001 || coverage>>8 != 0 {
			continue
		}
		pairs := sub.u16(6)
		if 14+6*pairs > len(sub) {
			pairs = (len(sub) - 14) / 6
		}
		override := coverage&0x0008 != 0
		for i := 0; i < len(buf); i++ {
			if l.classOf(buf[i]) == classMark {
				continue
			}
			j := i + 1
			for j < len(buf) && l.classOf(buf[j]) == classMark {
				j++
			}
			if j == len(buf) {
				break
			}
			key := uint32(buf[i].ID)<<16 | uint32(buf[j].ID)
			k := sort.Search(pairs, func(k int) bool {
				return uint32(sub.u16(14+6*k))<<16|uint32(sub.u16(16+6*k)) >= key
			})
			if k < pairs && uint32(sub.u16(14+6*k))<<16|uint32(sub.u16(16+6*k)) == key {
				v := sub.i16(18 + 6*k)
				if override {
					pos[i].XAdvance = f.Advance(buf[i].ID) + v
				} else {
					pos[i].XAdvance += v
				}
			}
		}
	}
}
