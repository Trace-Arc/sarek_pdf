package sarekpdf

import (
	"sort"

	"github.com/Trace-Arc/sarek_pdf/internal/sfnt"
	"github.com/Trace-Arc/sarek_pdf/internal/shape"
)

// Shaping of the Indic scripts: Devanagari, Bengali, Gurmukhi, Gujarati,
// Oriya, Tamil, Telugu, Kannada and Malayalam, following the OpenType
// script development specifications for them (the "Indic2" model, script
// tags dev2, bng2 and so on, with the older tags as a fallback).
//
// Text is cut into syllables. In each, the base consonant is found; the
// consonants before it take half forms, those after it below-base or
// post-base forms; an initial Ra with a virama becomes a reph; vowel signs
// drawn before the base are moved there. The font's basic forms are
// applied one feature at a time, each to the glyphs it is meant for, then
// the reph and the pre-base signs move to their final places, and the
// presentation forms and mark positioning finish the job.

// indic classes of characters, for syllables.
type icat uint8

const (
	icOther icat = iota
	icC          // consonant
	icRa         // the script's Ra
	icV          // independent vowel
	icM          // dependent vowel sign
	icH          // virama
	icN          // nukta
	icZWJ
	icZWNJ
	icSM // syllable modifier: bindu, visarga, and so on
	icVD // Vedic sign
	icPlaceholder
	icDead  // a consonant that stands alone (chillu, khanda ta)
	icRepha // a reph encoded as a character of its own (Malayalam dot reph)
)

// Positions of the glyphs of a syllable, in the order they are put in
// before the basic forms apply.
const (
	posStart = iota // the reph (Ra and virama)
	posPreM         // vowel sign drawn before the base
	posPreC         // consonant before the base
	posBase
	posAfterMain
	posBeforeSub
	posBelowC
	posAfterSub
	posBeforePost
	posPostC
	posAfterPost
	posEnd // syllable modifiers and Vedic signs
)

type rephPos uint8

const (
	rephAfterMain rephPos = iota
	rephBeforeSub
	rephAfterSub
	rephBeforePost
	rephAfterPost
)

// indicScript is one script's rules.
type indicScript struct {
	v2, v1             sfnt.Tag
	ra, ra2            rune
	reph               rephPos
	top, bottom, right int          // where vowel signs of each kind go
	signs              map[rune]int // vowel signs that go elsewhere
}

var indicScripts = map[sfnt.Tag]*indicScript{
	tagDeva: {sfnt.MakeTag("dev2"), sfnt.MakeTag("deva"), 0x0930, 0, rephBeforePost, posAfterSub, posAfterSub, posAfterSub, nil},
	tagBeng: {sfnt.MakeTag("bng2"), sfnt.MakeTag("beng"), 0x09B0, 0x09F0, rephAfterSub, posAfterSub, posAfterSub, posAfterPost, nil},
	tagGuru: {sfnt.MakeTag("gur2"), sfnt.MakeTag("guru"), 0x0A30, 0, rephBeforeSub, posAfterSub, posAfterPost, posAfterPost, nil},
	tagGujr: {sfnt.MakeTag("gjr2"), sfnt.MakeTag("gujr"), 0x0AB0, 0, rephBeforePost, posAfterSub, posAfterSub, posAfterPost, nil},
	tagOrya: {sfnt.MakeTag("ory2"), sfnt.MakeTag("orya"), 0x0B30, 0, rephAfterMain, posAfterMain, posAfterSub, posAfterPost, nil},
	tagTaml: {sfnt.MakeTag("tml2"), sfnt.MakeTag("taml"), 0x0BB0, 0, rephAfterPost, posAfterSub, posAfterPost, posAfterPost, nil},
	tagTelu: {sfnt.MakeTag("tel2"), sfnt.MakeTag("telu"), 0x0C30, 0, rephAfterPost, posBeforeSub, posBeforeSub, posBeforeSub,
		map[rune]int{0x0C43: posAfterSub, 0x0C44: posAfterSub}},
	tagKnda: {sfnt.MakeTag("knd2"), sfnt.MakeTag("knda"), 0x0CB0, 0, rephAfterPost, posBeforeSub, posBeforeSub, posBeforeSub,
		map[rune]int{0x0CC3: posAfterSub, 0x0CC4: posAfterSub, 0x0CD5: posAfterSub, 0x0CD6: posAfterSub}},
	tagMlym: {sfnt.MakeTag("mlm2"), sfnt.MakeTag("mlym"), 0x0D30, 0, rephAfterMain, posAfterPost, posAfterPost, posAfterPost, nil},
}

var (
	tagDeva = sfnt.MakeTag("deva")
	tagBeng = sfnt.MakeTag("beng")
	tagGuru = sfnt.MakeTag("guru")
	tagGujr = sfnt.MakeTag("gujr")
	tagOrya = sfnt.MakeTag("orya")
	tagTaml = sfnt.MakeTag("taml")
	tagTelu = sfnt.MakeTag("telu")
	tagKnda = sfnt.MakeTag("knda")
	tagMlym = sfnt.MakeTag("mlym")
)

// Masks of the Indic features (after the Arabic ones).
const (
	maskRphf = 1 << (iota + 5)
	maskHalf
	maskPref
	maskBlwf
	maskPstf
	maskIndicInit
)

func mt(s string) sfnt.Tag { return sfnt.MakeTag(s) }

var (
	// The basic forms, each applied on its own, in this order.
	indicBasic = []sfnt.Feature{
		{Tag: mt("nukt"), Mask: maskGlobal}, {Tag: mt("akhn"), Mask: maskGlobal},
		{Tag: mt("rphf"), Mask: maskRphf}, {Tag: mt("rkrf"), Mask: maskGlobal},
		{Tag: mt("pref"), Mask: maskPref}, {Tag: mt("blwf"), Mask: maskBlwf},
		{Tag: mt("abvf"), Mask: maskGlobal}, {Tag: mt("half"), Mask: maskHalf},
		{Tag: mt("pstf"), Mask: maskPstf}, {Tag: mt("vatu"), Mask: maskGlobal},
		{Tag: mt("cjct"), Mask: maskGlobal},
	}
	indicPresentation = [][]sfnt.Feature{
		{{Tag: mt("init"), Mask: maskIndicInit}, {Tag: mt("pres"), Mask: maskGlobal},
			{Tag: mt("abvs"), Mask: maskGlobal}, {Tag: mt("blws"), Mask: maskGlobal},
			{Tag: mt("psts"), Mask: maskGlobal}, {Tag: mt("haln"), Mask: maskGlobal}},
		{{Tag: mt("rlig"), Mask: maskGlobal}, {Tag: mt("calt"), Mask: maskGlobal},
			{Tag: mt("clig"), Mask: maskGlobal}},
	}
	indicPositioning = []sfnt.Feature{{Tag: mt("kern"), Mask: maskGlobal}, {Tag: mt("dist"), Mask: maskGlobal},
		{Tag: mt("abvm"), Mask: maskGlobal}, {Tag: mt("blwm"), Mask: maskGlobal},
		{Tag: mt("mark"), Mask: maskGlobal}, {Tag: mt("mkmk"), Mask: maskGlobal}}
)

const dottedCircle = 0x25CC

// classify returns the class of r in script s.
func (s *indicScript) classify(r rune) (icat, shape.IndicPosition) {
	switch r {
	case 0x200D:
		return icZWJ, 0
	case 0x200C:
		return icZWNJ, 0
	case 0x00A0, dottedCircle:
		return icPlaceholder, 0
	}
	if r == s.ra || (s.ra2 != 0 && r == s.ra2) {
		return icRa, 0
	}
	cat, pos := shape.Indic(r)
	switch {
	case shape.IsConsonant(cat):
		return icC, pos
	case shape.IsDeadConsonant(cat):
		return icDead, pos
	case shape.IsPrecedingRepha(cat):
		return icRepha, pos
	case shape.IsVowelIndependent(cat):
		return icV, pos
	case shape.IsVowelSign(cat):
		return icM, pos
	case shape.IsVirama(cat):
		return icH, pos
	case shape.IsNukta(cat):
		return icN, pos
	case shape.IsSyllableModifier(cat):
		return icSM, pos
	case shape.IsCantillation(cat):
		return icVD, pos
	case shape.IsPlaceholder(cat):
		return icPlaceholder, pos
	}
	return icOther, pos
}

// iglyph is a glyph of the run with what the shaper knows of it.
type iglyph struct {
	cat icat
	pos int
	syl int
}

// aux packs the shaper's data into sfnt.Glyph.Aux.
func aux(cat icat, pos, syl int) uint32 { return uint32(syl)<<16 | uint32(pos)<<8 | uint32(cat) }
func unaux(a uint32) iglyph {
	return iglyph{cat: icat(a & 0xFF), pos: int(a >> 8 & 0xFF), syl: int(a >> 16)}
}

// syllable is a span of the glyph buffer.
type syllable struct{ start, end int }

// shapeIndic substitutes the glyphs of text[start:end], set in font, for
// script st, and returns the glyphs and the script tag the font knows.
func shapeIndic(font *Font, st *indicScript, text []rune, start, end int, fontOf []int, buf []sfnt.Glyph) ([]sfnt.Glyph, sfnt.Tag) {
	f := font.f
	tag := st.v2
	v2 := f.HasScript(false, tag) || f.HasScript(true, tag)
	if !v2 {
		tag = st.v1
	}
	dotted, hasDotted := f.GlyphIndex(dottedCircle)

	// Characters in classes, cut into syllables.
	type ch struct {
		i   int // index in text
		r   rune
		cat icat
		pos shape.IndicPosition
	}
	var chars []ch
	for i := start; i < end; i++ {
		r := text[i]
		if fontOf[i] < 0 && r != 0x200C && r != 0x200D {
			continue // joiners shape the syllable though they are not drawn
		}
		// A vowel sign written in parts is shaped as its parts; the first
		// part stands for the character.
		if parts := splitVowel(r); len(parts) > 0 {
			for _, p := range parts {
				c, pos := st.classify(p)
				chars = append(chars, ch{i, p, c, pos})
			}
			continue
		}
		c, pos := st.classify(r)
		chars = append(chars, ch{i, r, c, pos})
	}

	var syls []syllable
	var rs []rune // the character (or vowel part) of each glyph
	buf = buf[:0]
	add := func(c ch, part bool) {
		g, _ := f.GlyphIndex(c.r)
		buf = append(buf, sfnt.Glyph{ID: g, Char: c.i, Mask: maskGlobal, Mark: isMark(c.r), Part: part,
			Aux: aux(c.cat, 0, len(syls))})
		rs = append(rs, c.r)
	}
	cat := func(c ch) icat { return c.cat }
	for k := 0; k < len(chars); {
		s := syllable{start: len(buf)}
		n := syllableLength(chars, k, cat)
		if n == 0 {
			// Signs with no base: on a dotted circle, which stands for no
			// text, or alone when the font has none.
			n = max(syllableTail(chars, k, cat), 1)
			if hasDotted && isSign(chars[k].cat) {
				buf = append(buf, sfnt.Glyph{ID: dotted, Char: chars[k].i, Mask: maskGlobal, Part: true,
					Aux: aux(icPlaceholder, 0, len(syls))})
				rs = append(rs, dottedCircle)
			}
		}
		for j := k; j < k+n; j++ {
			// The second part of a split vowel stands for no text.
			add(chars[j], j > k && chars[j].i == chars[j-1].i)
		}
		s.end = len(buf)
		syls = append(syls, s)
		k += n
	}

	// Initial analysis and reordering of each syllable.
	bases := make([]int, len(syls))
	for si, s := range syls {
		bases[si] = initialReorder(f, tag, st, buf[s.start:s.end], si, rs[s.start:s.end])
	}
	// The first syllable of a word takes initial forms (Bengali).
	for _, s := range syls {
		if s.start >= s.end {
			continue
		}
		c := buf[s.start].Char
		for _, g := range buf[s.start:s.end] {
			c = min(c, g.Char)
		}
		if c == start || !isLetter(text[c-1]) {
			buf[s.start].Mask |= maskIndicInit // the syllable's first glyph, after reordering
		}
	}

	stages := [][]sfnt.Feature{{{Tag: mt("locl"), Mask: maskGlobal}, {Tag: mt("ccmp"), Mask: maskGlobal}}}
	buf = f.Substitute(tag, 0, stages, buf)
	for i := range buf {
		buf[i].Subst = false // from here, Subst says a basic form was made
	}
	for _, feat := range indicBasic {
		buf = f.Substitute(tag, 0, [][]sfnt.Feature{{feat}}, buf)
	}
	buf = finalReorder(buf, st, bases)
	buf = f.Substitute(tag, 0, indicPresentation, buf)
	// Joiners have done their work; they are not drawn.
	out := buf[:0]
	for _, g := range buf {
		if c := unaux(g.Aux).cat; (c == icZWJ || c == icZWNJ) && len(g.More) == 0 {
			continue
		}
		out = append(out, g)
	}
	return out, tag
}

func isSign(c icat) bool {
	return c == icM || c == icH || c == icN || c == icSM || c == icVD || c == icZWJ || c == icZWNJ
}

// splitVowel returns the parts of a vowel sign written in parts, fully
// decomposed.
func splitVowel(r rune) []rune {
	parts := shape.SplitVowel(r)
	if len(parts) == 0 {
		return nil
	}
	var out []rune
	for _, p := range parts {
		if sub := splitVowel(p); len(sub) > 0 {
			out = append(out, sub...)
		} else {
			out = append(out, p)
		}
	}
	return out
}

// syllableLength returns how many characters from k form a syllable
// (OpenType Indic syllable patterns), or 0 when chars[k] cannot start one.
func syllableLength[T any](chars []T, k int, cat func(T) icat) int {
	at := func(j int) icat {
		if j < len(chars) {
			return cat(chars[j])
		}
		return icOther
	}
	j := k
	switch at(j) {
	case icC, icRa, icPlaceholder:
		// Consonants joined by viramas: {C N? (H (ZWJ|ZWNJ)? | (ZWJ|ZWNJ) H)} C N?
		for {
			j++
			if at(j) == icN {
				j++
			}
			switch {
			case at(j) == icH && isConsonant(at(j+1)):
				j++
			case at(j) == icH && (at(j+1) == icZWJ || at(j+1) == icZWNJ) && isConsonant(at(j+2)):
				j += 2
			case (at(j) == icZWJ || at(j) == icZWNJ) && at(j+1) == icH && isConsonant(at(j+2)):
				j += 2
			default:
				return j - k + syllableTail(chars, j, cat)
			}
		}
	case icV:
		// V N? ((ZWJ|ZWNJ)? H C N? | ZWJ C N?)*
		j++
		if at(j) == icN {
			j++
		}
		for {
			switch {
			case (at(j) == icZWJ || at(j) == icZWNJ) && at(j+1) == icH && isConsonant(at(j+2)):
				j += 3
			case at(j) == icH && isConsonant(at(j+1)):
				j += 2
			case at(j) == icZWJ && isConsonant(at(j+1)):
				j += 2
			default:
				return j - k + syllableTail(chars, j, cat)
			}
			if at(j) == icN {
				j++
			}
		}
	case icRepha:
		if n := syllableLength(chars, k+1, cat); n > 0 && isConsonant(at(k+1)) {
			return 1 + n
		}
		return 1 + syllableTail(chars, j+1, cat)
	case icDead:
		return 1 + syllableTail(chars, j+1, cat)
	}
	return 0
}

func isConsonant(c icat) bool { return c == icC || c == icRa || c == icPlaceholder }

// syllableTail returns how many characters from j end a syllable: a
// final virama (with a joiner), or vowel signs with their nuktas and
// viramas, then syllable modifiers and Vedic signs.
func syllableTail[T any](chars []T, j int, cat func(T) icat) int {
	at := func(i int) icat {
		if i < len(chars) {
			return cat(chars[i])
		}
		return icOther
	}
	k := j
	if at(k) == icH {
		k++
		if at(k) == icZWJ || at(k) == icZWNJ {
			k++
		}
	} else {
		for at(k) == icM || (at(k) == icZWJ && at(k+1) == icM) {
			if at(k) == icZWJ {
				k++
			}
			k++
			if at(k) == icN {
				k++
			}
			if at(k) == icH {
				k++
			}
		}
	}
	for at(k) == icSM || at(k) == icN {
		k++
	}
	for at(k) == icVD {
		k++
	}
	return k - j
}

// initialReorder finds the base consonant of one syllable, gives every
// glyph its position and the masks of the basic forms it may take, and
// sorts the glyphs by position.
//
// It returns the index of the base consonant's character in the text, or
// -1 for a syllable without one.
func initialReorder(f *sfnt.Font, tag sfnt.Tag, st *indicScript, gs []sfnt.Glyph, si int, rs []rune) int {
	n := len(gs)
	if n == 0 {
		return -1
	}
	cat := func(i int) icat { return unaux(gs[i].Aux).cat }
	setPos := func(i, p int) { gs[i].Aux = aux(cat(i), p, si) }
	for i := range gs {
		setPos(i, posEnd)
	}
	first := cat(0)
	if !isConsonant(first) && first != icV && first != icDead && first != icRepha {
		for i := range gs {
			setPos(i, posBase)
		}
		return -1
	}
	lead := 0 // the glyphs of the reph, at the start
	if first == icRepha {
		lead = 1
	}
	virama := uint16(0)
	for i := range gs {
		if cat(i) == icH {
			virama = gs[i].ID
			break
		}
	}
	if virama == 0 {
		if g, ok := f.GlyphIndex(viramaOf(st)); ok {
			virama = g
		}
	}

	// The consonants, and the reph: Ra and virama starting a syllable of
	// more than one consonant, not followed by a joiner, forming a reph.
	var cons []int
	for i := 0; i < n; i++ {
		if cat(i) == icM || cat(i) == icSM || cat(i) == icVD {
			break
		}
		if isConsonant(cat(i)) {
			cons = append(cons, i)
		}
	}
	if len(cons) > 1 && cat(0) == icRa && n > 2 && cat(1) == icH && cat(2) != icZWJ && cat(2) != icZWNJ &&
		f.WouldSubstitute(tag, mt("rphf"), gs[0].ID, gs[1].ID) {
		lead = 2
	}

	// The base: from the end, the first consonant without a below-base
	// or post-base form; a post-base form cannot come before a below-base
	// one.
	base := -1
	if first == icV || first == icDead {
		base = 0
	} else {
		lo := lead
		seenBelow := false
		for k := len(cons) - 1; k >= 0; k-- {
			c := cons[k]
			if c < lo {
				break
			}
			if k == 0 || c == lo {
				base = c
				break
			}
			// The consonant before this one must end with a virama,
			// with no joiner breaking the pair.
			h := c - 1
			if cat(h) != icH {
				base = c
				break
			}
			below := f.WouldSubstitute(tag, mt("blwf"), virama, gs[c].ID)
			post := !seenBelow && f.WouldSubstitute(tag, mt("pstf"), virama, gs[c].ID)
			pref := f.WouldSubstitute(tag, mt("pref"), virama, gs[c].ID)
			if !below && !post && !pref {
				base = c
				break
			}
			seenBelow = seenBelow || below
		}
		if base < 0 && len(cons) == 0 {
			// A reph with nothing to stand on: the syllable has no base.
			for i := range gs {
				setPos(i, posBase)
			}
			return -1
		}
		if base < 0 {
			base = cons[0]
			if lead == 2 && len(cons) > 1 {
				base = cons[1]
			}
		}
	}

	// Positions.
	for i := 0; i < lead; i++ {
		setPos(i, posStart)
		if lead == 2 {
			gs[i].Mask |= maskRphf
		}
	}
	from := lead
	for i := from; i < base; i++ {
		setPos(i, posPreC)
	}
	setPos(base, posBase)
	// After the base: consonants by their form, each with the virama
	// before it; signs by their kind.
	last := posBase
	for i := base + 1; i < n; i++ {
		switch c := cat(i); c {
		case icC, icRa, icPlaceholder:
			p := posBelowC
			switch {
			case f.WouldSubstitute(tag, mt("blwf"), virama, gs[i].ID):
				gs[i].Mask |= maskBlwf
			case f.WouldSubstitute(tag, mt("pstf"), virama, gs[i].ID):
				p = posPostC
				gs[i].Mask |= maskPstf
			case f.WouldSubstitute(tag, mt("pref"), virama, gs[i].ID):
				p = posPostC
				gs[i].Mask |= maskPref
			}
			setPos(i, p)
			// The virama (and joiner) before it goes with it.
			for j := i - 1; j > base && (cat(j) == icH || cat(j) == icZWJ || cat(j) == icZWNJ); j-- {
				setPos(j, p)
				gs[j].Mask |= gs[i].Mask & (maskBlwf | maskPstf | maskPref)
			}
			last = p
		case icM:
			setPos(i, st.vowelPos(rs[i]))
		case icN, icH, icZWJ, icZWNJ:
			setPos(i, last)
		default:
			setPos(i, posEnd)
		}
	}
	// Signs before the base consonant in the text but after it in a
	// vowel syllable keep theirs; nuktas and viramas follow their
	// consonant.
	for i := from; i < base; i++ {
		if cat(i) == icN {
			setPos(i, posPreC)
		}
	}
	// Half forms: every consonant before the base with its virama,
	// unless a ZWNJ follows the virama.
	for i := from; i < base; i++ {
		gs[i].Mask |= maskHalf
	}
	for i := from; i+1 < base; i++ {
		if cat(i) == icH && cat(i+1) == icZWNJ {
			gs[i].Mask &^= maskHalf
			if i > 0 {
				gs[i-1].Mask &^= maskHalf
			}
		}
	}
	baseChar := gs[base].Char
	// A stable sort keeps the text order within each position.
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return unaux(gs[order[a]].Aux).pos < unaux(gs[order[b]].Aux).pos })
	sorted := make([]sfnt.Glyph, n)
	for k, i := range order {
		sorted[k] = gs[i]
	}
	copy(gs, sorted)
	return baseChar
}

// vowelPos is where a vowel sign of script st goes.
func (st *indicScript) vowelPos(r rune) int {
	if p, ok := st.signs[r]; ok {
		return p
	}
	_, pos := shape.Indic(r)
	switch {
	case shape.IsLeft(pos):
		return posPreM
	case shape.IsTop(pos):
		return st.top
	case shape.IsBottom(pos):
		return st.bottom
	}
	return st.right
}

func viramaOf(st *indicScript) rune {
	// Every script of the block has its virama at offset 0x4D.
	return st.ra&^0x7F | 0x4D
}

// finalReorder moves, in each syllable, the pre-base vowel signs and
// pre-base forms after the last virama left standing before the base,
// and the reph to its script's place.
func finalReorder(buf []sfnt.Glyph, st *indicScript, bases []int) []sfnt.Glyph {
	for s := 0; s < len(buf); {
		e := s + 1
		syl := unaux(buf[s].Aux).syl
		for e < len(buf) && unaux(buf[e].Aux).syl == syl {
			e++
		}
		if syl < len(bases) && bases[syl] >= 0 {
			reorderSyllable(buf[s:e], st, bases[syl])
		}
		s = e
	}
	return buf
}

func reorderSyllable(gs []sfnt.Glyph, st *indicScript, baseChar int) {
	n := len(gs)
	// The base is the glyph that shows the base consonant, alone or in a
	// ligature.
	base := -1
	for i := range gs {
		if gs[i].Char == baseChar {
			base = i
		}
		for _, c := range gs[i].More {
			if c == baseChar {
				base = i
			}
		}
		if base >= 0 {
			break
		}
	}
	if base < 0 {
		return
	}
	isHalant := func(i int) bool {
		return unaux(gs[i].Aux).cat == icH && len(gs[i].More) == 0 && !gs[i].Subst
	}
	// move puts the glyph at from at index to, shifting those between.
	move := func(from, to int) {
		g := gs[from]
		if from < to {
			copy(gs[from:to], gs[from+1:to+1])
		} else {
			copy(gs[to+1:from+1], gs[to:from])
		}
		gs[to] = g
	}
	// Where pre-base signs go: after the last virama left standing before
	// the base (and a joiner after it), at or after index from.
	target := func(from int) int {
		t := -1
		for i := from; i < base; i++ {
			if isHalant(i) {
				t = i
				if i+1 < base && (unaux(gs[i+1].Aux).cat == icZWJ || unaux(gs[i+1].Aux).cat == icZWNJ) {
					t = i + 1
				}
			}
		}
		return t
	}
	// Pre-base vowel signs: they move together, never leftwards.
	{
		i := 0
		for i < base && unaux(gs[i].Aux).pos != posPreM {
			i++
		}
		j := i
		for j < base && unaux(gs[j].Aux).pos == posPreM {
			j++
		}
		if j > i {
			if t := target(j); t >= j {
				for k := 0; k < j-i; k++ {
					move(i, t) // the first of the run goes to the end, j-i times
				}
			}
		}
	}
	// A pre-base form made after the base: to the same place, or just
	// before the base.
	for i := base + 1; i < n; i++ {
		// The pre-base form is the virama and consonant ligated, which
		// keeps the virama's class, or the consonant alone substituted.
		if g := &gs[i]; g.Mask&maskPref != 0 && g.Subst && (unaux(g.Aux).cat != icH || len(g.More) > 0) {
			t := target(0)
			if t < 0 {
				t = base - 1
			}
			move(i, t+1)
			base++
			break
		}
	}
	// The reph.
	formed := gs[0].Mask&maskRphf != 0 && gs[0].Subst // Ra and virama became a reph
	if (!formed && unaux(gs[0].Aux).cat != icRepha) || unaux(gs[0].Aux).pos != posStart || base == 0 {
		return
	}
	to := -1
	// After the first virama left standing between the reph and the
	// base (a conjunct without half forms).
	for i := 1; i < base; i++ {
		if isHalant(i) {
			to = i
			if i+1 < n && (unaux(gs[i+1].Aux).cat == icZWJ || unaux(gs[i+1].Aux).cat == icZWNJ) {
				to = i + 1
			}
			break
		}
	}
	if to < 0 {
		var limit int
		switch st.reph {
		case rephAfterMain:
			limit = posAfterMain
		case rephBeforeSub:
			limit = posBelowC
		case rephAfterSub:
			limit = posBeforePost
		case rephBeforePost:
			limit = posPostC
		case rephAfterPost:
			limit = posEnd
		}
		to = base
		for i := base + 1; i < n && unaux(gs[i].Aux).pos < limit; i++ {
			to = i // after the glyphs that come before the reph's place
		}
	}
	move(0, to)
}

func isLetter(r rune) bool {
	c, _ := shape.Indic(r)
	return shape.IsConsonant(c) || shape.IsVowelIndependent(c) || shape.IsVowelSign(c) ||
		(r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')
}

// indicTexts gives the glyphs of an Indic run, written in order, texts
// that read back as the text: a syllable whose glyphs, in that order,
// spell its characters keeps a text per glyph; one whose glyphs were
// reordered (a vowel sign drawn before its consonant, a reph after it)
// gives all its text to its first glyph and none to the others.
//
// It also returns, for each such syllable, its glyphs' range in order and
// its text, for an ActualText span (ISO 32000-2 §14.9.4) that gives every
// reader the syllable's text whatever the glyphs say.
func indicTexts(s string, offs []int, buf []sfnt.Glyph, order []int) ([]string, []textSpan) {
	out := make([]string, len(buf))
	var spans []textSpan
	// The written positions of each syllable's glyphs. A mark may be
	// written after a glyph of the syllable before it (the one it is
	// placed on), so a syllable's glyphs are not always together.
	pos := map[int][]int{}
	var syls []int // in order of first appearance
	for k, i := range order {
		syl := unaux(buf[i].Aux).syl
		if _, ok := pos[syl]; !ok {
			syls = append(syls, syl)
		}
		pos[syl] = append(pos[syl], k)
		out[i] = textOf(s, offs, &buf[i])
	}
	// A ligature may join glyphs of two syllables: syllables whose
	// characters overlap are one cluster.
	span := map[int][2]int{}
	for _, syl := range syls {
		lo, hi := len(offs), -1
		for _, k := range pos[syl] {
			g := &buf[order[k]]
			lo, hi = min(lo, g.Char), max(hi, g.Char)
			for _, c := range g.More {
				lo, hi = min(lo, c), max(hi, c)
			}
		}
		span[syl] = [2]int{lo, hi}
	}
	merged := syls[:0:0]
	for _, syl := range syls {
		if n := len(merged); n > 0 {
			p := merged[n-1]
			if a, b := span[p], span[syl]; a[0] <= b[1] && b[0] <= a[1] {
				pos[p] = append(pos[p], pos[syl]...)
				sort.Ints(pos[p])
				span[p] = [2]int{min(a[0], b[0]), max(a[1], b[1])}
				continue
			}
		}
		merged = append(merged, syl)
	}
	syls = merged
	for _, syl := range syls {
		ks := pos[syl]
		lo, hi := len(offs), -1
		var joined string
		part := false
		for _, k := range ks {
			g := &buf[order[k]]
			joined += out[order[k]]
			lo, hi = min(lo, g.Char), max(hi, g.Char)
			for _, c := range g.More {
				lo, hi = min(lo, c), max(hi, c)
			}
			part = part || g.Part
		}
		want := s[offs[lo]:offs[hi+1]]
		together := ks[len(ks)-1]-ks[0] == len(ks)-1
		if joined == want && together && !part {
			continue
		}
		if joined != want || !together {
			out[order[ks[0]]] = want
			for _, k := range ks[1:] {
				out[order[k]] = ""
			}
		}
		if together {
			spans = append(spans, textSpan{from: ks[0], to: ks[len(ks)-1] + 1, text: want})
		}
	}
	return out, spans
}

func hasPart(buf []sfnt.Glyph, idx []int) bool {
	for _, i := range idx {
		if buf[i].Part {
			return true
		}
	}
	return false
}
