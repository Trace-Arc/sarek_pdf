package sfnt

import (
	"sort"
	"sync"
)

// This file holds the parts of OpenType Layout common to glyph
// substitution (GSUB) and positioning (GPOS): script, language and
// feature selection, lookups, coverage and class tables, and the glyph
// classes of GDEF. Tables are read in place with bounds-checked reads; a
// malformed table makes a lookup not match, never a crash.

// Tag is an OpenType tag such as "arab" or "liga".
type Tag uint32

// MakeTag returns the tag of a four-character string.
func MakeTag(s string) Tag {
	var t Tag
	for i := 0; i < 4; i++ {
		c := byte(' ')
		if i < len(s) {
			c = s[i]
		}
		t = t<<8 | Tag(c)
	}
	return t
}

// tbl is a table read with bounds checks: out-of-range reads return 0.
type tbl []byte

func (t tbl) u16(off int) int {
	if off < 0 || off+2 > len(t) {
		return 0
	}
	return int(be.Uint16(t[off:]))
}

func (t tbl) i16(off int) int { return int(int16(t.u16(off))) }

func (t tbl) u32(off int) int {
	if off < 0 || off+4 > len(t) {
		return 0
	}
	return int(be.Uint32(t[off:]))
}

// at returns the sub-table at off, or nil when off is outside t.
func (t tbl) at(off int) tbl {
	if off <= 0 || off >= len(t) {
		return nil
	}
	return t[off:]
}

// coverage returns the coverage index of g in a Coverage table, or -1.
func (t tbl) coverage(g uint16) int {
	switch t.u16(0) {
	case 1:
		n := t.u16(2)
		i := sort.Search(n, func(i int) bool { return t.u16(4+2*i) >= int(g) })
		if i < n && t.u16(4+2*i) == int(g) {
			return i
		}
	case 2:
		n := t.u16(2)
		i := sort.Search(n, func(i int) bool { return t.u16(4+6*i+2) >= int(g) })
		if i < n && t.u16(4+6*i) <= int(g) {
			return t.u16(4+6*i+4) + int(g) - t.u16(4+6*i)
		}
	}
	return -1
}

// coverageGlyphs calls fn with every glyph a Coverage table lists.
func (t tbl) coverageGlyphs(fn func(g int)) {
	switch t.u16(0) {
	case 1:
		for i, n := 0, t.u16(2); i < n; i++ {
			fn(t.u16(4 + 2*i))
		}
	case 2:
		for i, n := 0, t.u16(2); i < n; i++ {
			for g, end := t.u16(4+6*i), t.u16(4+6*i+2); g <= end && g < 1<<16; g++ {
				fn(g)
			}
		}
	}
}

// class returns the class of g in a ClassDef table (0 when absent).
func (t tbl) class(g uint16) int {
	switch t.u16(0) {
	case 1:
		start := t.u16(2)
		if i := int(g) - start; i >= 0 && i < t.u16(4) {
			return t.u16(6 + 2*i)
		}
	case 2:
		n := t.u16(2)
		i := sort.Search(n, func(i int) bool { return t.u16(4+6*i+2) >= int(g) })
		if i < n && t.u16(4+6*i) <= int(g) {
			return t.u16(4 + 6*i + 4)
		}
	}
	return 0
}

// Glyph classes of GDEF.
const (
	classBase      = 1
	classLigature  = 2
	classMark      = 3
	classComponent = 4
)

// Lookup flags.
const (
	flagRightToLeft      = 0x0001
	flagIgnoreBase       = 0x0002
	flagIgnoreLigatures  = 0x0004
	flagIgnoreMarks      = 0x0008
	flagUseMarkFilterSet = 0x0010
)

// layout holds a font's GSUB, GPOS and GDEF tables, read on first use.
type layout struct {
	gsub, gpos, gdef tbl
	glyphClass       tbl
	markAttachClass  tbl
	markSets         tbl

	mu       sync.Mutex
	digests  map[digestKey][]uint64 // per lookup: the glyphs it can start on
	plans    map[planKey][]planned
	features map[featureKey]bool
	would    map[wouldKey]bool
}

type wouldKey struct {
	script, feature Tag
	a, b            uint16
}

type digestKey struct {
	gpos   bool
	lookup int
}

func (f *Font) otl() *layout {
	f.layoutOnce.Do(func() {
		l := &layout{gsub: tbl(f.tables["GSUB"]), gpos: tbl(f.tables["GPOS"]), gdef: tbl(f.tables["GDEF"]),
			digests: map[digestKey][]uint64{}, plans: map[planKey][]planned{}, features: map[featureKey]bool{},
			would: map[wouldKey]bool{}}
		if l.gdef != nil {
			l.glyphClass = l.gdef.at(l.gdef.u16(4))
			l.markAttachClass = l.gdef.at(l.gdef.u16(10))
			if l.gdef.u32(0) >= 0x00010002 {
				l.markSets = l.gdef.at(l.gdef.u16(12))
			}
		}
		f.lay = l
	})
	return f.lay
}

// Feature is a feature to apply to the glyphs whose mask has a bit in
// Mask.
type Feature struct {
	Tag  Tag
	Mask uint32
}

// maxPlanFeatures is the most features one plan can hold; a key of
// fixed size needs no allocation to look up.
const maxPlanFeatures = 8

type planKey struct {
	gpos         bool
	script, lang Tag
	n            int
	features     [maxPlanFeatures]Feature
}

// planned is a lookup to apply, parsed, with the glyph mask it applies
// to and the glyphs it can start on.
type planned struct {
	index  int
	mask   uint32
	lk     lookup
	digest []uint64
}

// plan returns the lookups of features, for script and language, in
// lookup list order (OpenType applies the lookups of features applied
// together in that order), each with the union of the masks of the
// features that use it.
func (l *layout) plan(gpos bool, script, lang Tag, features []Feature) []planned {
	key := planKey{gpos: gpos, script: script, lang: lang, n: min(len(features), maxPlanFeatures)}
	copy(key.features[:], features)
	l.mu.Lock()
	defer l.mu.Unlock()
	if p, ok := l.plans[key]; ok {
		return p
	}
	t := l.gsub
	if gpos {
		t = l.gpos
	}
	var out []planned
	if t != nil {
		masks := map[int]uint32{}
		for _, fi := range langSysFeatures(t, script, lang) {
			rec := 6*fi + 2
			list := t.at(t.u16(6))
			tag := Tag(list.u32(rec))
			for _, want := range features {
				if want.Tag != tag {
					continue
				}
				feat := list.at(list.u16(rec + 4))
				for k, n := 0, feat.u16(2); k < n; k++ {
					masks[feat.u16(4+2*k)] |= want.Mask
				}
			}
		}
		for idx, m := range masks {
			if lk, ok := l.lookup(gpos, idx); ok {
				out = append(out, planned{index: idx, mask: m, lk: lk, digest: l.digestLocked(gpos, idx, lk)})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].index < out[j].index })
	}
	l.plans[key] = out
	return out
}

// HasFeatures reports whether GSUB (or GPOS) has any of the features
// for script, in the default language.
func (f *Font) HasFeatures(gpos bool, script Tag, tags ...Tag) bool {
	l := f.otl()
	for _, tag := range tags {
		key := featureKey{gpos, script, tag}
		l.mu.Lock()
		has, ok := l.features[key]
		if !ok {
			has = l.hasFeature(gpos, script, tag)
			l.features[key] = has
		}
		l.mu.Unlock()
		if has {
			return true
		}
	}
	return false
}

type featureKey struct {
	gpos        bool
	script, tag Tag
}

func (l *layout) hasFeature(gpos bool, script, tag Tag) bool {
	t := l.gsub
	if gpos {
		t = l.gpos
	}
	if t == nil {
		return false
	}
	list := t.at(t.u16(6))
	for _, fi := range langSysFeatures(t, script, 0) {
		if Tag(list.u32(6*fi+2)) == tag {
			return true
		}
	}
	return false
}

// WouldSubstitute reports whether the GSUB lookups of feature, for
// script, change the glyph pair a, b on its own, with no context: whether
// the pair has the form the feature makes (a consonant's half form or
// below-base form, say). Answers are cached.
func (f *Font) WouldSubstitute(script, feature Tag, a, b uint16) bool {
	l := f.otl()
	if l.gsub == nil {
		return false
	}
	key := wouldKey{script, feature, a, b}
	l.mu.Lock()
	v, ok := l.would[key]
	l.mu.Unlock()
	if ok {
		return v
	}
	buf := f.Substitute(script, 0, [][]Feature{{{Tag: feature, Mask: 1}}},
		[]Glyph{{ID: a, Char: 0, Mask: 1}, {ID: b, Char: 1, Mask: 1}})
	v = len(buf) != 2 || buf[0].Subst || buf[1].Subst
	l.mu.Lock()
	if len(l.would) < 1<<16 {
		l.would[key] = v
	}
	l.mu.Unlock()
	return v
}

// HasScript reports whether the font's GSUB (or GPOS) table has a
// script table for tag.
func (f *Font) HasScript(gpos bool, tag Tag) bool {
	l := f.otl()
	t := l.gsub
	if gpos {
		t = l.gpos
	}
	if t == nil {
		return false
	}
	scripts := t.at(t.u16(4))
	for i, n := 0, scripts.u16(0); i < n; i++ {
		if Tag(scripts.u32(2+6*i)) == tag {
			return true
		}
	}
	return false
}

// langSysFeatures returns the feature indices of the language system for
// script and lang, falling back to the default language and to the
// DFLT script.
func langSysFeatures(t tbl, script, lang Tag) []int {
	scripts := t.at(t.u16(4))
	find := func(tag Tag) tbl {
		for i, n := 0, scripts.u16(0); i < n; i++ {
			if Tag(scripts.u32(2+6*i)) == tag {
				return scripts.at(scripts.u16(2 + 6*i + 4))
			}
		}
		return nil
	}
	s := find(script)
	if s == nil {
		s = find(MakeTag("DFLT"))
	}
	if s == nil {
		return nil
	}
	ls := s.at(s.u16(0)) // default language system
	for i, n := 0, s.u16(2); i < n && lang != 0; i++ {
		if Tag(s.u32(4+6*i)) == lang {
			ls = s.at(s.u16(4 + 6*i + 4))
		}
	}
	if ls == nil {
		return nil
	}
	var out []int
	if req := ls.u16(2); req != 0xFFFF {
		out = append(out, req)
	}
	for i, n := 0, ls.u16(4); i < n; i++ {
		out = append(out, ls.u16(6+2*i))
	}
	return out
}

// lookup is a parsed Lookup table header.
type lookup struct {
	typ     int
	flag    int
	subs    []tbl
	markSet int
	gpos    bool
}

func (l *layout) lookup(gpos bool, index int) (lookup, bool) {
	t := l.gsub
	if gpos {
		t = l.gpos
	}
	list := t.at(t.u16(8))
	if index >= list.u16(0) {
		return lookup{}, false
	}
	lt := list.at(list.u16(2 + 2*index))
	lk := lookup{typ: lt.u16(0), flag: lt.u16(2), gpos: gpos}
	n := lt.u16(4)
	for i := 0; i < n; i++ {
		sub := lt.at(lt.u16(6 + 2*i))
		ext := 7
		if gpos {
			ext = 9
		}
		if lk.typ == ext { // extension: the real type and a 32-bit offset
			lk.typ = sub.u16(2)
			sub = sub.at(sub.u32(4))
		}
		if sub != nil {
			lk.subs = append(lk.subs, sub)
		}
	}
	if lk.flag&flagUseMarkFilterSet != 0 {
		lk.markSet = lt.u16(6 + 2*n)
	}
	return lk, true
}

// digest returns the glyphs lookup index can start matching on, as a
// bitset, so the lookup can skip all other glyphs at once.
// The caller holds l.mu.
func (l *layout) digestLocked(gpos bool, index int, lk lookup) []uint64 {
	key := digestKey{gpos, index}
	if d, ok := l.digests[key]; ok {
		return d
	}
	d := make([]uint64, 1<<16/64)
	add := func(g int) { d[g>>6] |= 1 << (g & 63) }
	all := func() {
		for i := range d {
			d[i] = ^uint64(0)
		}
	}
	for _, s := range lk.subs {
		var cov tbl
		switch {
		case lk.typ == 5 && s.u16(0) == 3, lk.typ == 7 && gpos && s.u16(0) == 3:
			cov = s.at(s.u16(6)) // first input coverage
		case (lk.typ == 6 && !gpos || lk.typ == 8 && gpos) && s.u16(0) == 3:
			nb := s.u16(2)
			cov = s.at(s.u16(4 + 2*nb + 2))
		case gpos && (lk.typ == 4 || lk.typ == 5 || lk.typ == 6):
			cov = s.at(s.u16(2)) // the mark coverage
		default:
			cov = s.at(s.u16(2))
		}
		if cov == nil {
			all()
			break
		}
		cov.coverageGlyphs(add)
	}
	l.digests[key] = d
	return d
}

func inDigest(d []uint64, g uint16) bool { return d[g>>6]&(1<<(g&63)) != 0 }

// glyphClass returns the GDEF class of g, or fallback when GDEF has none.
//
// A font with a glyph class table decides alone: a glyph it does not list
// has no class, and no lookup flag skips it (OpenType GDEF). The Unicode
// category (Glyph.Mark) classifies glyphs only in fonts without one.
func (l *layout) classOf(g Glyph) int {
	if l.glyphClass != nil {
		return l.glyphClass.class(g.ID)
	}
	if g.Mark {
		return classMark
	}
	return classBase
}

// skip reports whether lookup lk ignores glyph g.
func (l *layout) skip(lk *lookup, g Glyph) bool {
	switch l.classOf(g) {
	case classBase:
		return lk.flag&flagIgnoreBase != 0
	case classLigature:
		return lk.flag&flagIgnoreLigatures != 0
	case classMark:
		if lk.flag&flagIgnoreMarks != 0 {
			return true
		}
		if lk.flag&flagUseMarkFilterSet != 0 {
			sets := l.markSets
			if sets == nil {
				return true
			}
			return sets.at(sets.u32(4+4*lk.markSet)).coverage(g.ID) < 0
		}
		if t := lk.flag >> 8; t != 0 && l.markAttachClass != nil {
			return l.markAttachClass.class(g.ID) != t
		}
	}
	return false
}

// next returns the index of the first glyph after i that lk does not
// skip, or -1.
func (l *layout) next(lk *lookup, buf []Glyph, i int) int {
	for j := i + 1; j < len(buf); j++ {
		if !l.skip(lk, buf[j]) {
			return j
		}
	}
	return -1
}

func (l *layout) prev(lk *lookup, buf []Glyph, i int) int {
	for j := i - 1; j >= 0; j-- {
		if !l.skip(lk, buf[j]) {
			return j
		}
	}
	return -1
}

// match matches the glyphs after position i against n values with test
// (which receives the k-th value index and the glyph), skipping glyphs lk
// ignores. It returns the positions of the matched glyphs, starting with
// i itself, or nil.
//
// Most attempts fail, so the glyphs are tested before the positions are
// stored: a failed match allocates nothing.
func (l *layout) match(lk *lookup, buf []Glyph, i, n int, test func(k int, g uint16) bool) []int {
	if !l.matches(lk, buf, i, n, test) {
		return nil
	}
	pos := make([]int, 1, n+1)
	pos[0] = i
	j := i
	for k := 0; k < n; k++ {
		j = l.next(lk, buf, j)
		pos = append(pos, j)
	}
	return pos
}

// matches reports whether the n glyphs after position i (skipping those
// lk ignores) pass test.
func (l *layout) matches(lk *lookup, buf []Glyph, i, n int, test func(k int, g uint16) bool) bool {
	j := i
	for k := 0; k < n; k++ {
		j = l.next(lk, buf, j)
		if j < 0 || !test(k, buf[j].ID) {
			return false
		}
	}
	return true
}

// matchBack matches the glyphs before position i, nearest first.
func (l *layout) matchBack(lk *lookup, buf []Glyph, i, n int, test func(k int, g uint16) bool) bool {
	j := i
	for k := 0; k < n; k++ {
		j = l.prev(lk, buf, j)
		if j < 0 || !test(k, buf[j].ID) {
			return false
		}
	}
	return true
}

// seqLookup is a lookup to apply at one position of a matched context.
type seqLookup struct{ seq, lookup int }

func readSeqLookups(t tbl, off, n int) []seqLookup {
	out := make([]seqLookup, n)
	for i := range out {
		out[i] = seqLookup{t.u16(off + 4*i), t.u16(off + 4*i + 2)}
	}
	return out
}

// context matches a contextual (GSUB 5, GPOS 7) or chained contextual
// (GSUB 6, GPOS 8) subtable at position i, and returns the matched input
// positions and the lookups to apply at them.
func (l *layout) context(lk *lookup, s tbl, chained bool, buf []Glyph, i int) ([]int, []seqLookup) {
	g := buf[i].ID
	switch s.u16(0) {
	case 1: // rules of glyphs
		ci := s.at(s.u16(2)).coverage(g)
		if ci < 0 || ci >= s.u16(4) {
			return nil, nil
		}
		set := s.at(s.u16(6 + 2*ci))
		for r, n := 0, set.u16(0); r < n; r++ {
			rule := set.at(set.u16(2 + 2*r))
			if pos, sl := l.rule(lk, rule, chained, buf, i,
				func(_ tbl, v int, g uint16) bool { return int(g) == v }, nil, nil, nil); pos != nil {
				return pos, sl
			}
		}
	case 2: // rules of classes
		if s.at(s.u16(2)).coverage(g) < 0 {
			return nil, nil
		}
		var back, in, ahead tbl
		off := 4
		if chained {
			back, in, ahead = s.at(s.u16(4)), s.at(s.u16(6)), s.at(s.u16(8))
			off = 10
		} else {
			in = s.at(s.u16(4))
			off = 6
		}
		c := in.class(g)
		if c >= s.u16(off) {
			return nil, nil
		}
		set := s.at(s.u16(off + 2 + 2*c))
		for r, n := 0, set.u16(0); r < n; r++ {
			rule := set.at(set.u16(2 + 2*r))
			if pos, sl := l.rule(lk, rule, chained, buf, i,
				func(cd tbl, v int, g uint16) bool { return cd.class(g) == v }, back, in, ahead); pos != nil {
				return pos, sl
			}
		}
	case 3: // one coverage table per position
		if !chained {
			n, m := s.u16(2), s.u16(4)
			if n == 0 || s.at(s.u16(6)).coverage(g) < 0 {
				return nil, nil
			}
			pos := l.match(lk, buf, i, n-1, func(k int, g uint16) bool { return s.at(s.u16(8+2*k)).coverage(g) >= 0 })
			if pos == nil {
				return nil, nil
			}
			return pos, readSeqLookups(s, 6+2*n, m)
		}
		nb := s.u16(2)
		ni := s.u16(4 + 2*nb)
		na := s.u16(6 + 2*nb + 2*ni)
		m := s.u16(8 + 2*nb + 2*ni + 2*na)
		if ni == 0 || s.at(s.u16(6+2*nb)).coverage(g) < 0 {
			return nil, nil
		}
		pos := l.match(lk, buf, i, ni-1, func(k int, g uint16) bool { return s.at(s.u16(8+2*nb+2*k)).coverage(g) >= 0 })
		if pos == nil {
			return nil, nil
		}
		if !l.matchBack(lk, buf, i, nb, func(k int, g uint16) bool { return s.at(s.u16(4+2*k)).coverage(g) >= 0 }) {
			return nil, nil
		}
		if !l.matches(lk, buf, pos[len(pos)-1], na, func(k int, g uint16) bool {
			return s.at(s.u16(8+2*nb+2*ni+2*k)).coverage(g) >= 0
		}) {
			return nil, nil
		}
		return pos, readSeqLookups(s, 10+2*nb+2*ni+2*na, m)
	}
	return nil, nil
}

// rule matches one rule of a format 1 or 2 context subtable; test checks
// a value (a glyph, or a class in the given ClassDef) against a glyph.
func (l *layout) rule(lk *lookup, r tbl, chained bool, buf []Glyph, i int,
	test func(cd tbl, v int, g uint16) bool, back, in, ahead tbl) ([]int, []seqLookup) {
	if !chained {
		n, m := r.u16(0), r.u16(2)
		if n == 0 {
			return nil, nil
		}
		pos := l.match(lk, buf, i, n-1, func(k int, g uint16) bool { return test(in, r.u16(4+2*k), g) })
		if pos == nil {
			return nil, nil
		}
		return pos, readSeqLookups(r, 4+2*(n-1), m)
	}
	nb := r.u16(0)
	ni := r.u16(2 + 2*nb)
	if ni == 0 {
		return nil, nil
	}
	na := r.u16(4 + 2*nb + 2*(ni-1))
	m := r.u16(6 + 2*nb + 2*(ni-1) + 2*na)
	pos := l.match(lk, buf, i, ni-1, func(k int, g uint16) bool { return test(in, r.u16(4+2*nb+2*k), g) })
	if pos == nil {
		return nil, nil
	}
	if !l.matchBack(lk, buf, i, nb, func(k int, g uint16) bool { return test(back, r.u16(2+2*k), g) }) {
		return nil, nil
	}
	if !l.matches(lk, buf, pos[len(pos)-1], na, func(k int, g uint16) bool {
		return test(ahead, r.u16(6+2*nb+2*(ni-1)+2*k), g)
	}) {
		return nil, nil
	}
	return pos, readSeqLookups(r, 8+2*nb+2*(ni-1)+2*na, m)
}
