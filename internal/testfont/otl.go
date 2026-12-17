package testfont

import "sort"

// This file builds OpenType Layout tables (GSUB, GPOS, GDEF) for test
// fonts. Pass them in Font.Tables.

// blob assembles a table whose sub-tables are referenced by 16-bit
// offsets from its start: Ref reserves an offset field, Put appends a
// sub-table and patches the fields that point to it.
type blob struct{ b []byte }

func (t *blob) u16(v int) { t.b = be.AppendUint16(t.b, uint16(v)) }
func (t *blob) u32(v int) { t.b = be.AppendUint32(t.b, uint32(v)) }
func (t *blob) tag(s string) {
	t.b = append(t.b, (s + "    ")[:4]...)
}

// ref reserves a 16-bit offset field and returns its position.
func (t *blob) ref() int { t.b = append(t.b, 0, 0); return len(t.b) - 2 }

// put appends sub and points the offset fields at refs to it, relative
// to base.
func (t *blob) put(sub []byte, base int, refs ...int) {
	at := len(t.b)
	t.b = append(t.b, sub...)
	for _, r := range refs {
		be.PutUint16(t.b[r:], uint16(at-base))
	}
}

// Coverage returns a format 1 Coverage table.
func Coverage(glyphs ...uint16) []byte {
	gs := append([]uint16(nil), glyphs...)
	sort.Slice(gs, func(i, j int) bool { return gs[i] < gs[j] })
	t := &blob{}
	t.u16(1)
	t.u16(len(gs))
	for _, g := range gs {
		t.u16(int(g))
	}
	return t.b
}

// ClassDef returns a format 2 ClassDef table.
func ClassDef(classes map[uint16]int) []byte {
	gs := make([]int, 0, len(classes))
	for g := range classes {
		gs = append(gs, int(g))
	}
	sort.Ints(gs)
	t := &blob{}
	t.u16(2)
	t.u16(len(gs))
	for _, g := range gs {
		t.u16(g)
		t.u16(g)
		t.u16(classes[uint16(g)])
	}
	return t.b
}

// Lookup is a lookup of a GSUB or GPOS table.
type Lookup struct {
	Type, Flag int
	Subtables  [][]byte
}

// Feature lists the lookups (indices) of a feature.
type Feature struct {
	Tag     string
	Lookups []int
}

// Layout returns a GSUB or GPOS table: every script in scripts has a
// default language system with all features.
func Layout(scripts []string, features []Feature, lookups []Lookup) []byte {
	t := &blob{}
	t.u32(0x00010000)
	sRef, fRef, lRef := t.ref(), t.ref(), t.ref()

	// ScriptList.
	sl := &blob{}
	sl.u16(len(scripts))
	var scriptRefs []int
	for _, s := range scripts {
		sl.tag(s)
		scriptRefs = append(scriptRefs, sl.ref())
	}
	for _, r := range scriptRefs {
		st := &blob{}
		dRef := st.ref() // default LangSys
		st.u16(0)        // no other languages
		ls := &blob{}
		ls.u16(0)      // lookupOrder
		ls.u16(0xFFFF) // no required feature
		ls.u16(len(features))
		for i := range features {
			ls.u16(i)
		}
		st.put(ls.b, 0, dRef)
		sl.put(st.b, 0, r)
	}
	t.put(sl.b, 0, sRef)

	// FeatureList.
	fl := &blob{}
	fl.u16(len(features))
	var featRefs []int
	for _, f := range features {
		fl.tag(f.Tag)
		featRefs = append(featRefs, fl.ref())
	}
	for i, f := range features {
		ft := &blob{}
		ft.u16(0)
		ft.u16(len(f.Lookups))
		for _, l := range f.Lookups {
			ft.u16(l)
		}
		fl.put(ft.b, 0, featRefs[i])
	}
	t.put(fl.b, 0, fRef)

	// LookupList.
	ll := &blob{}
	ll.u16(len(lookups))
	var lookRefs []int
	for range lookups {
		lookRefs = append(lookRefs, ll.ref())
	}
	for i, lk := range lookups {
		lt := &blob{}
		lt.u16(lk.Type)
		lt.u16(lk.Flag)
		lt.u16(len(lk.Subtables))
		var subRefs []int
		for range lk.Subtables {
			subRefs = append(subRefs, lt.ref())
		}
		for k, s := range lk.Subtables {
			lt.put(s, 0, subRefs[k])
		}
		ll.put(lt.b, 0, lookRefs[i])
	}
	t.put(ll.b, 0, lRef)
	return t.b
}

// GDEF returns a GDEF table with glyph classes (1 base, 2 ligature,
// 3 mark).
func GDEF(classes map[uint16]int) []byte {
	t := &blob{}
	t.u32(0x00010000)
	cRef := t.ref()
	t.u16(0) // attachList
	t.u16(0) // ligCaretList
	t.u16(0) // markAttachClassDef
	t.put(ClassDef(classes), 0, cRef)
	return t.b
}

// SingleSubst returns a format 2 single substitution.
func SingleSubst(m map[uint16]uint16) []byte {
	from := make([]uint16, 0, len(m))
	for g := range m {
		from = append(from, g)
	}
	sort.Slice(from, func(i, j int) bool { return from[i] < from[j] })
	t := &blob{}
	t.u16(2)
	cRef := t.ref()
	t.u16(len(from))
	for _, g := range from {
		t.u16(int(m[g]))
	}
	t.put(Coverage(from...), 0, cRef)
	return t.b
}

// MultipleSubst returns a multiple substitution: each glyph of the map
// becomes its sequence of glyphs.
func MultipleSubst(m map[uint16][]uint16) []byte {
	from := make([]uint16, 0, len(m))
	for g := range m {
		from = append(from, g)
	}
	sort.Slice(from, func(i, j int) bool { return from[i] < from[j] })
	t := &blob{}
	t.u16(1)
	cRef := t.ref()
	t.u16(len(from))
	var refs []int
	for range from {
		refs = append(refs, t.ref())
	}
	t.put(Coverage(from...), 0, cRef)
	for i, g := range from {
		seq := &blob{}
		seq.u16(len(m[g]))
		for _, o := range m[g] {
			seq.u16(int(o))
		}
		t.put(seq.b, 0, refs[i])
	}
	return t.b
}

// Ligature is a ligature glyph and its components.
type Ligature struct {
	Glyph      uint16
	Components []uint16 // the first one included
}

// LigatureSubst returns a ligature substitution.
func LigatureSubst(ligs ...Ligature) []byte {
	byFirst := map[uint16][]Ligature{}
	var firsts []uint16
	for _, l := range ligs {
		if _, ok := byFirst[l.Components[0]]; !ok {
			firsts = append(firsts, l.Components[0])
		}
		byFirst[l.Components[0]] = append(byFirst[l.Components[0]], l)
	}
	sort.Slice(firsts, func(i, j int) bool { return firsts[i] < firsts[j] })
	t := &blob{}
	t.u16(1)
	cRef := t.ref()
	t.u16(len(firsts))
	var setRefs []int
	for range firsts {
		setRefs = append(setRefs, t.ref())
	}
	t.put(Coverage(firsts...), 0, cRef)
	for i, g := range firsts {
		set := &blob{}
		set.u16(len(byFirst[g]))
		var lRefs []int
		for range byFirst[g] {
			lRefs = append(lRefs, set.ref())
		}
		for k, l := range byFirst[g] {
			lt := &blob{}
			lt.u16(int(l.Glyph))
			lt.u16(len(l.Components))
			for _, c := range l.Components[1:] {
				lt.u16(int(c))
			}
			set.put(lt.b, 0, lRefs[k])
		}
		t.put(set.b, 0, setRefs[i])
	}
	return t.b
}

// ChainContext returns a format 3 chained contextual subtable (GSUB 6 or
// GPOS 8): one coverage per backtrack (nearest first), input and
// lookahead position, and (sequence index, lookup index) records.
func ChainContext(back, input, ahead [][]uint16, records [][2]int) []byte {
	t := &blob{}
	t.u16(3)
	var refs [][]int
	var covs [][]uint16
	for _, group := range [][][]uint16{back, input, ahead} {
		t.u16(len(group))
		for _, c := range group {
			refs = append(refs, []int{t.ref()})
			covs = append(covs, c)
		}
	}
	t.u16(len(records))
	for _, r := range records {
		t.u16(r[0])
		t.u16(r[1])
	}
	for i, c := range covs {
		t.put(Coverage(c...), 0, refs[i]...)
	}
	return t.b
}

// PairPos returns a format 1 pair adjustment of the first glyph's
// advance.
func PairPos(pairs map[[2]uint16]int) []byte {
	byFirst := map[uint16][][2]int{}
	var firsts []uint16
	for p, v := range pairs {
		if _, ok := byFirst[p[0]]; !ok {
			firsts = append(firsts, p[0])
		}
		byFirst[p[0]] = append(byFirst[p[0]], [2]int{int(p[1]), v})
	}
	sort.Slice(firsts, func(i, j int) bool { return firsts[i] < firsts[j] })
	t := &blob{}
	t.u16(1)
	cRef := t.ref()
	t.u16(0x0004) // valueFormat1: XAdvance
	t.u16(0)      // valueFormat2: none
	t.u16(len(firsts))
	var setRefs []int
	for range firsts {
		setRefs = append(setRefs, t.ref())
	}
	t.put(Coverage(firsts...), 0, cRef)
	for i, g := range firsts {
		recs := byFirst[g]
		sort.Slice(recs, func(a, b int) bool { return recs[a][0] < recs[b][0] })
		set := &blob{}
		set.u16(len(recs))
		for _, r := range recs {
			set.u16(r[0])
			set.u16(r[1])
		}
		t.put(set.b, 0, setRefs[i])
	}
	return t.b
}

func anchorTable(x, y int) []byte {
	t := &blob{}
	t.u16(1)
	t.u16(x)
	t.u16(y)
	return t.b
}

// MarkAttach returns a mark-to-base (GPOS 4) or mark-to-mark (GPOS 6)
// subtable with one mark class: marks and bases map glyphs to anchors.
func MarkAttach(marks, bases map[uint16][2]int) []byte {
	sorted := func(m map[uint16][2]int) []uint16 {
		gs := make([]uint16, 0, len(m))
		for g := range m {
			gs = append(gs, g)
		}
		sort.Slice(gs, func(i, j int) bool { return gs[i] < gs[j] })
		return gs
	}
	ms, bs := sorted(marks), sorted(bases)
	t := &blob{}
	t.u16(1)
	mcRef, bcRef := t.ref(), t.ref()
	t.u16(1) // one mark class
	maRef, baRef := t.ref(), t.ref()
	t.put(Coverage(ms...), 0, mcRef)
	t.put(Coverage(bs...), 0, bcRef)

	ma := &blob{}
	ma.u16(len(ms))
	var mRefs []int
	for range ms {
		ma.u16(0) // class
		mRefs = append(mRefs, ma.ref())
	}
	for i, g := range ms {
		ma.put(anchorTable(marks[g][0], marks[g][1]), 0, mRefs[i])
	}
	t.put(ma.b, 0, maRef)

	ba := &blob{}
	ba.u16(len(bs))
	var bRefs []int
	for range bs {
		bRefs = append(bRefs, ba.ref())
	}
	for i, g := range bs {
		ba.put(anchorTable(bases[g][0], bases[g][1]), 0, bRefs[i])
	}
	t.put(ba.b, 0, baRef)
	return t.b
}
