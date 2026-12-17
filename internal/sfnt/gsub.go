package sfnt

// Glyph is one glyph of a shaping buffer.
type Glyph struct {
	ID uint16
	// Char is the index, in the text being shaped, of the character the
	// glyph stands for; More lists further characters when it stands for
	// several (a ligature).
	Char int
	More []int
	Mask uint32 // the features that apply to this glyph
	// Mark is set for combining marks; it classifies the glyph when the
	// font's GDEF table does not.
	Mark bool
	// Subst is set when a substitution has replaced the glyph, alone or
	// as a component of a ligature.
	Subst bool
	// Aux is the shaper's data about the glyph, kept by substitutions (a
	// ligature keeps its first component's).
	Aux uint32
	// Part marks a further glyph of a multiple substitution: it draws part
	// of the character the first glyph of the sequence stands for (the
	// dots of an Arabic letter drawn apart, say), and stands for no text
	// of its own.
	Part bool

	ligID   int // a ligature, and the marks that followed its components
	ligComp int // for such a mark, the component (from 1) it followed
}

// maxNesting bounds lookups applied from within contextual lookups.
const maxNesting = 8

// Substitute applies the GSUB lookups of the features to buf, one stage
// after another; within a stage, lookups apply in the font's lookup order
// (OpenType Layout, GSUB). Each lookup applies only to glyphs whose mask
// has a bit of one of the features that use it.
func (f *Font) Substitute(script, lang Tag, stages [][]Feature, buf []Glyph) []Glyph {
	l := f.otl()
	if l.gsub == nil {
		return buf
	}
	lig := 0
	for _, stage := range stages {
		for _, p := range l.plan(false, script, lang, stage) {
			lk, d := p.lk, p.digest
			want := func(g Glyph) bool { return g.Mask&p.mask != 0 && inDigest(d, g.ID) && !l.skip(&lk, g) }
			if lk.typ == 8 { // reverse chaining: from the end, one glyph at a time
				for i := len(buf) - 1; i >= 0; i-- {
					if want(buf[i]) {
						l.reverseChain(&lk, buf, i)
					}
				}
				continue
			}
			for i := 0; i < len(buf); {
				if want(buf[i]) {
					var next int
					if buf, next = l.substAt(&lk, buf, i, &lig, 0); next > i {
						i = next
						continue
					}
				}
				i++
			}
		}
	}
	return buf
}

// substAt applies the first subtable of lk that matches at i. It returns
// the buffer and the position after the glyphs it produced, or i when no
// subtable matched.
func (l *layout) substAt(lk *lookup, buf []Glyph, i int, lig *int, depth int) ([]Glyph, int) {
	g := buf[i].ID
	for _, s := range lk.subs {
		switch lk.typ {
		case 1: // single
			ci := s.at(s.u16(2)).coverage(g)
			if ci < 0 {
				continue
			}
			if s.u16(0) == 1 {
				buf[i].ID, buf[i].Subst = uint16(int(g)+s.i16(4)), true
			} else if ci < s.u16(4) {
				buf[i].ID, buf[i].Subst = uint16(s.u16(6+2*ci)), true
			} else {
				continue
			}
			return buf, i + 1
		case 2: // multiple
			ci := s.at(s.u16(2)).coverage(g)
			if ci < 0 || ci >= s.u16(4) {
				continue
			}
			seq := s.at(s.u16(6 + 2*ci))
			n := seq.u16(0)
			if n == 0 || n > 64 {
				continue
			}
			out := make([]Glyph, n)
			for k := range out {
				out[k] = buf[i]
				out[k].ID, out[k].Subst = uint16(seq.u16(2+2*k)), true
				if k > 0 {
					out[k].More = nil // the characters stay with the first glyph
					out[k].Part = true
				}
			}
			buf = append(buf[:i], append(out, buf[i+1:]...)...)
			return buf, i + n
		case 4: // ligature
			ci := s.at(s.u16(2)).coverage(g)
			if ci < 0 || ci >= s.u16(4) {
				continue
			}
			set := s.at(s.u16(6 + 2*ci))
			for k, n := 0, set.u16(0); k < n; k++ {
				lt := set.at(set.u16(2 + 2*k))
				comps := lt.u16(2)
				if comps == 0 || comps > 32 {
					continue
				}
				pos := l.match(lk, buf, i, comps-1, func(c int, g uint16) bool { return int(g) == lt.u16(4+2*c) })
				if pos == nil {
					continue
				}
				return l.ligate(buf, pos, uint16(lt.u16(0)), lig), i + 1
			}
		case 5, 6: // contextual, chained contextual
			pos, recs := l.context(lk, s, lk.typ == 6, buf, i)
			if pos == nil {
				continue
			}
			end := pos[len(pos)-1] + 1
			for _, r := range recs {
				if r.seq >= len(pos) || depth >= maxNesting {
					continue
				}
				nested, ok := l.lookup(false, r.lookup)
				if !ok || pos[r.seq] >= len(buf) {
					continue
				}
				before := len(buf)
				buf, _ = l.substAt(&nested, buf, pos[r.seq], lig, depth+1)
				if d := len(buf) - before; d != 0 {
					at := pos[r.seq]
					for k := range pos {
						if pos[k] > at {
							pos[k] += d
						}
					}
					end += d
				}
			}
			return buf, max(end, i+1)
		}
	}
	return buf, i
}

// ligate replaces the glyphs at pos with a ligature glyph. Glyphs that
// were skipped between the components (marks) stay, after the ligature;
// each remembers the component it followed, for mark positioning.
func (l *layout) ligate(buf []Glyph, pos []int, id uint16, lig *int) []Glyph {
	*lig++
	first := &buf[pos[0]]
	first.ID, first.Subst = id, true
	first.ligID = *lig
	for k := 1; k < len(pos); k++ {
		c := buf[pos[k]]
		first.More = append(first.More, c.Char)
		first.More = append(first.More, c.More...)
		for j := pos[k-1] + 1; j < pos[k]; j++ {
			buf[j].ligID, buf[j].ligComp = *lig, k
		}
	}
	// Marks after the last component belong to it.
	for j := pos[len(pos)-1] + 1; j < len(buf) && l.classOf(buf[j]) == classMark; j++ {
		buf[j].ligID, buf[j].ligComp = *lig, len(pos)
	}
	for k := len(pos) - 1; k >= 1; k-- {
		buf = append(buf[:pos[k]], buf[pos[k]+1:]...)
	}
	return buf
}

// reverseChain applies a reverse chaining single substitution at i.
func (l *layout) reverseChain(lk *lookup, buf []Glyph, i int) {
	for _, s := range lk.subs {
		ci := s.at(s.u16(2)).coverage(buf[i].ID)
		if ci < 0 {
			continue
		}
		nb := s.u16(4)
		na := s.u16(6 + 2*nb)
		if !l.matchBack(lk, buf, i, nb, func(k int, g uint16) bool { return s.at(s.u16(6+2*k)).coverage(g) >= 0 }) {
			continue
		}
		if !l.matches(lk, buf, i, na, func(k int, g uint16) bool { return s.at(s.u16(8+2*nb+2*k)).coverage(g) >= 0 }) {
			continue
		}
		gc := s.u16(8 + 2*nb + 2*na)
		if ci < gc {
			buf[i].ID, buf[i].Subst = uint16(s.u16(10+2*nb+2*na+2*ci)), true
		}
		return
	}
}
