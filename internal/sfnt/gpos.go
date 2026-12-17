package sfnt

import "sort"

// Position is the placement of a glyph, in font units.
type Position struct {
	XAdvance int // how far the pen moves after the glyph
	// XOffset and YOffset move the glyph from its pen position or, when
	// Attach is set, from the origin of the glyph it is attached to.
	XOffset, YOffset int
	Attach           int // index of the glyph a mark is attached to, or -1
}

// PositionGlyphs applies the GPOS lookups of features to buf and returns
// each glyph's placement (OpenType Layout, GPOS): adjustments of single
// glyphs and pairs (kerning), and the attachment of marks to bases,
// ligature components and other marks by anchor points. Cursive
// attachment is not applied.
func (f *Font) PositionGlyphs(script, lang Tag, features []Feature, buf []Glyph) []Position {
	return f.PositionGlyphsInto(script, lang, features, buf, nil)
}

// PositionGlyphsInto is PositionGlyphs, reusing pos's storage when it is
// large enough.
func (f *Font) PositionGlyphsInto(script, lang Tag, features []Feature, buf []Glyph, pos []Position) []Position {
	if cap(pos) < len(buf) {
		pos = make([]Position, len(buf))
	}
	pos = pos[:len(buf)]
	for i, g := range buf {
		pos[i] = Position{XAdvance: f.Advance(g.ID), Attach: -1}
	}
	l := f.otl()
	if l.gpos == nil {
		return pos
	}
	for _, p := range l.plan(true, script, lang, features) {
		lk, d := p.lk, p.digest
		for i := 0; i < len(buf); {
			g := buf[i]
			if g.Mask&p.mask != 0 && inDigest(d, g.ID) && !l.skip(&lk, g) {
				if next := l.posAt(&lk, buf, pos, i, 0); next > i {
					i = next
					continue
				}
			}
			i++
		}
	}
	return pos
}

func valueSize(format int) int {
	n := 0
	for f := format & 0xFF; f != 0; f &= f - 1 {
		n++
	}
	return 2 * n
}

// applyValue adds a ValueRecord to p (device tables are not applied).
func applyValue(p *Position, t tbl, off, format int) {
	if format&1 != 0 {
		p.XOffset += t.i16(off)
		off += 2
	}
	if format&2 != 0 {
		p.YOffset += t.i16(off)
		off += 2
	}
	if format&4 != 0 {
		p.XAdvance += t.i16(off)
	}
}

func anchor(a tbl) (x, y int, ok bool) {
	if a == nil {
		return 0, 0, false
	}
	return a.i16(2), a.i16(4), true
}

// posAt applies the first subtable of lk that matches at i, and returns
// the position to continue from, or i when nothing matched.
func (l *layout) posAt(lk *lookup, buf []Glyph, pos []Position, i, depth int) int {
	g := buf[i].ID
	for _, s := range lk.subs {
		switch lk.typ {
		case 1: // single adjustment
			ci := s.at(s.u16(2)).coverage(g)
			if ci < 0 {
				continue
			}
			vf := s.u16(4)
			if s.u16(0) == 1 {
				applyValue(&pos[i], s, 6, vf)
			} else if ci < s.u16(6) {
				applyValue(&pos[i], s, 8+ci*valueSize(vf), vf)
			} else {
				continue
			}
			return i + 1
		case 2: // pair adjustment
			ci := s.at(s.u16(2)).coverage(g)
			if ci < 0 {
				continue
			}
			j := l.next(lk, buf, i)
			if j < 0 {
				continue
			}
			vf1, vf2 := s.u16(4), s.u16(6)
			s1, s2 := valueSize(vf1), valueSize(vf2)
			matched := false
			if s.u16(0) == 1 {
				if ci >= s.u16(8) {
					continue
				}
				set := s.at(s.u16(10 + 2*ci))
				n, size := set.u16(0), 2+s1+s2
				k := sort.Search(n, func(k int) bool { return set.u16(2+k*size) >= int(buf[j].ID) })
				if k < n && set.u16(2+k*size) == int(buf[j].ID) {
					rec := 2 + k*size
					applyValue(&pos[i], set, rec+2, vf1)
					applyValue(&pos[j], set, rec+2+s1, vf2)
					matched = true
				}
			} else {
				c1 := s.at(s.u16(8)).class(g)
				c2 := s.at(s.u16(10)).class(buf[j].ID)
				n1, n2 := s.u16(12), s.u16(14)
				if c1 < n1 && c2 < n2 {
					rec := 16 + (c1*n2+c2)*(s1+s2)
					applyValue(&pos[i], s, rec, vf1)
					applyValue(&pos[j], s, rec+s1, vf2)
					matched = true
				}
			}
			if !matched {
				continue
			}
			if vf2 != 0 {
				return j // the second glyph's value was used up
			}
			return i + 1
		case 4, 5, 6: // mark to base, to ligature, to mark
			if l.attach(lk, s, buf, pos, i) {
				return i + 1
			}
		case 7, 8: // contextual, chained contextual
			ps, recs := l.context(lk, s, lk.typ == 8, buf, i)
			if ps == nil {
				continue
			}
			for _, r := range recs {
				if r.seq >= len(ps) || depth >= maxNesting {
					continue
				}
				if nested, ok := l.lookup(true, r.lookup); ok {
					l.posAt(&nested, buf, pos, ps[r.seq], depth+1)
				}
			}
			return ps[len(ps)-1] + 1
		}
	}
	return i
}

// attach positions mark i on the glyph it attaches to: the preceding
// non-mark glyph (mark to base, mark to ligature) or the preceding mark
// (mark to mark), placing the mark's anchor on the matching anchor.
func (l *layout) attach(lk *lookup, s tbl, buf []Glyph, pos []Position, i int) bool {
	mi := s.at(s.u16(2)).coverage(buf[i].ID)
	if mi < 0 {
		return false
	}
	classes := s.u16(6)
	marks := s.at(s.u16(8))
	if mi >= marks.u16(0) {
		return false
	}
	class := marks.u16(2 + 4*mi)
	mx, my, ok := anchor(marks.at(marks.u16(4 + 4*mi)))
	if !ok || class >= classes {
		return false
	}
	var j int
	var target tbl
	switch lk.typ {
	case 4, 5:
		for j = i - 1; j >= 0 && l.classOf(buf[j]) == classMark; j-- {
		}
		if j < 0 {
			return false
		}
		bi := s.at(s.u16(4)).coverage(buf[j].ID)
		arr := s.at(s.u16(10))
		if bi < 0 || bi >= arr.u16(0) {
			return false
		}
		if lk.typ == 4 {
			target = arr.at(arr.u16(2 + 2*(bi*classes+class)))
		} else {
			att := arr.at(arr.u16(2 + 2*bi))
			comps := att.u16(0)
			comp := comps
			if buf[i].ligID != 0 && buf[i].ligID == buf[j].ligID && buf[i].ligComp > 0 {
				comp = min(buf[i].ligComp, comps)
			}
			if comp == 0 {
				return false
			}
			target = att.at(att.u16(2 + 2*((comp-1)*classes+class)))
		}
	case 6:
		j = l.prev(lk, buf, i)
		if j < 0 || l.classOf(buf[j]) != classMark {
			return false
		}
		bi := s.at(s.u16(4)).coverage(buf[j].ID)
		arr := s.at(s.u16(10))
		if bi < 0 || bi >= arr.u16(0) {
			return false
		}
		target = arr.at(arr.u16(2 + 2*(bi*classes+class)))
	}
	bx, by, ok := anchor(target)
	if !ok {
		return false
	}
	pos[i].XOffset, pos[i].YOffset, pos[i].Attach = bx-mx, by-my, j
	return true
}
