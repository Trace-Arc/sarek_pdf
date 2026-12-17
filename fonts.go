package sarekpdf

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"

	"github.com/Trace-Arc/sarek_pdf/internal/bidi"
	"github.com/Trace-Arc/sarek_pdf/internal/shape"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/sfnt"
)

// Font is a TrueType font for drawing text (.ttf, or one font of a .ttc
// collection). Load a font once and use it in any number of canvases,
// documents and goroutines: it is immutable.
//
// When a document is saved, each font it uses is embedded once, reduced
// to the glyphs the document needs, with a mapping back to Unicode so the
// text can be searched, copied and extracted exactly.
//
// Fonts with CFF outlines (.otf files starting "OTTO") are not supported
// yet; LoadFont reports them. Fonts whose licence forbids embedding are
// refused, and fonts whose licence forbids subsetting are embedded whole.
type Font struct {
	f     *sfnt.Font
	scale float64 // glyph units to 1/1000 em
}

// LoadFont loads a TrueType font file, or the first font of a collection.
func LoadFont(data []byte) (*Font, error) { return LoadFontAt(data, 0) }

// LoadFontAt loads font index of a TrueType collection (.ttc).
func LoadFontAt(data []byte, index int) (*Font, error) {
	f, err := sfnt.Parse(data, index)
	if err != nil {
		return nil, fmt.Errorf("sarekpdf: %w", err)
	}
	return &Font{f: f, scale: 1000 / float64(f.UnitsPerEm())}, nil
}

// Name returns the font's PostScript name, or its family name.
func (f *Font) Name() string {
	if f.f.PostScriptName != "" {
		return f.f.PostScriptName
	}
	return f.f.FamilyName
}

// Has reports whether the font has a glyph for r.
func (f *Font) Has(r rune) bool {
	_, ok := f.f.GlyphIndex(r)
	return ok
}

// width returns the advance of glyph g in 1/1000 em.
func (f *Font) width(g uint16) float64 { return float64(f.f.Advance(g)) * f.scale }

// shapingScripts are scripts whose text needs right-to-left ordering or
// contextual shaping (joining forms, reordering, mark placement) to be
// correct. Drawing them glyph by glyph would produce wrong text, so
// FillText refuses them until shaping is implemented.
var shapingScripts = []struct {
	name  string
	table *unicode.RangeTable
}{
	{"Syriac", unicode.Syriac},
	{"Thaana", unicode.Thaana}, {"N'Ko", unicode.Nko}, {"Samaritan", unicode.Samaritan},
	{"Mandaic", unicode.Mandaic}, {"Adlam", unicode.Adlam}, {"Hanifi Rohingya", unicode.Hanifi_Rohingya},
	{"Devanagari", unicode.Devanagari}, {"Bengali", unicode.Bengali}, {"Gurmukhi", unicode.Gurmukhi},
	{"Gujarati", unicode.Gujarati}, {"Oriya", unicode.Oriya}, {"Tamil", unicode.Tamil},
	{"Telugu", unicode.Telugu}, {"Kannada", unicode.Kannada}, {"Malayalam", unicode.Malayalam},
	{"Sinhala", unicode.Sinhala}, {"Thai", unicode.Thai}, {"Lao", unicode.Lao}, {"Tibetan", unicode.Tibetan},
	{"Myanmar", unicode.Myanmar}, {"Khmer", unicode.Khmer}, {"Mongolian", unicode.Mongolian},
	{"Balinese", unicode.Balinese}, {"Javanese", unicode.Javanese}, {"Sundanese", unicode.Sundanese},
	{"Tai Tham", unicode.Tai_Tham}, {"Chakma", unicode.Chakma}, {"Kharoshthi", unicode.Kharoshthi},
	{"Brahmi", unicode.Brahmi}, {"Grantha", unicode.Grantha}, {"Newa", unicode.Newa},
}

func needsShaping(r rune) string {
	// Fast path: Latin, Greek, Cyrillic, Armenian, Hebrew, the symbol, CJK
	// and Hangul blocks, and Hebrew presentation forms, have none of these
	// scripts.
	if r < 0x0600 || (r >= 0x2000 && r < 0xA800) || (r >= 0xAC00 && r < 0xFB50) {
		return ""
	}
	for _, s := range shapingScripts {
		if unicode.Is(s.table, r) {
			return s.name
		}
	}
	// The supplementary blocks of right-to-left scripts, many of which
	// join or reorder.
	if (r >= 0x10800 && r <= 0x10FFF) || (r >= 0x1E800 && r <= 0x1EFFF) {
		return "right-to-left"
	}
	return ""
}

// TextDirection is the base direction of a line of text.
type TextDirection uint8

const (
	// TextAuto takes the direction of the first letter with a strong
	// direction: right to left for Arabic or Hebrew, left to right for
	// Latin.
	TextAuto TextDirection = iota
	TextLTR
	TextRTL
)

// glyphRun is text shaped in one font, in drawing order.
type glyphRun struct {
	font   *Font
	glyphs []uint16
	texts  []string  // the text each glyph stands for
	xs, ys []float64 // position of each glyph from the run's start, in 1/1000 em, y up
	width  float64   // advance of the whole run, in 1/1000 em
}

// Feature masks: global features apply to every glyph; the Arabic form
// features to the glyphs that take that form.
const (
	maskGlobal = 1 << iota
	maskIsol
	maskFina
	maskInit
	maskMedi
)

var (
	tagArab = sfnt.MakeTag("arab")
	tagDflt = sfnt.MakeTag("DFLT")
	// GSUB features in the order they apply: composition and localized
	// forms; Arabic joining forms; required ligatures; contextual
	// alternates and standard ligatures.
	gsubStages = [][]sfnt.Feature{
		{{Tag: sfnt.MakeTag("ccmp"), Mask: maskGlobal}, {Tag: sfnt.MakeTag("locl"), Mask: maskGlobal}},
		{{Tag: sfnt.MakeTag("isol"), Mask: maskIsol}, {Tag: sfnt.MakeTag("fina"), Mask: maskFina},
			{Tag: sfnt.MakeTag("medi"), Mask: maskMedi}, {Tag: sfnt.MakeTag("init"), Mask: maskInit}},
		{{Tag: sfnt.MakeTag("rlig"), Mask: maskGlobal}},
		{{Tag: sfnt.MakeTag("calt"), Mask: maskGlobal}, {Tag: sfnt.MakeTag("liga"), Mask: maskGlobal},
			{Tag: sfnt.MakeTag("clig"), Mask: maskGlobal}, {Tag: sfnt.MakeTag("rclt"), Mask: maskGlobal}},
	}
	// GPOS features: kerning, distances, mark attachment.
	gposFeatures = []sfnt.Feature{{Tag: sfnt.MakeTag("kern"), Mask: maskGlobal},
		{Tag: sfnt.MakeTag("dist"), Mask: maskGlobal}, {Tag: sfnt.MakeTag("mark"), Mask: maskGlobal},
		{Tag: sfnt.MakeTag("mkmk"), Mask: maskGlobal}}
	formMask = [...]uint32{shape.Isol: maskIsol, shape.Fina: maskFina, shape.Init: maskInit, shape.Medi: maskMedi}

	scriptTags = []struct {
		table *unicode.RangeTable
		tag   sfnt.Tag
	}{
		{unicode.Latin, sfnt.MakeTag("latn")}, {unicode.Arabic, tagArab}, {unicode.Hebrew, sfnt.MakeTag("hebr")},
		{unicode.Cyrillic, sfnt.MakeTag("cyrl")}, {unicode.Greek, sfnt.MakeTag("grek")},
		{unicode.Han, sfnt.MakeTag("hani")}, {unicode.Hiragana, sfnt.MakeTag("kana")},
		{unicode.Katakana, sfnt.MakeTag("kana")}, {unicode.Hangul, sfnt.MakeTag("hang")},
		{unicode.Armenian, sfnt.MakeTag("armn")}, {unicode.Georgian, sfnt.MakeTag("geor")},
	}
)

// scriptOf returns the OpenType script tag of r, or 0 for characters
// shared by scripts (spaces, digits, punctuation, marks).
func scriptOf(r rune) sfnt.Tag {
	if r < 0x80 {
		if (r|0x20) >= 'a' && (r|0x20) <= 'z' {
			return scriptTags[0].tag
		}
		return 0
	}
	if unicode.Is(unicode.Common, r) || unicode.Is(unicode.Inherited, r) {
		return 0
	}
	for _, s := range scriptTags {
		if unicode.Is(s.table, r) {
			return s.tag
		}
	}
	return tagDflt
}

// layoutText shapes s as one line and returns its runs in visual order,
// left to right.
//
// Characters are ordered by the Unicode Bidirectional Algorithm (UAX #9)
// with base direction dir; characters with a mirrored form are mirrored in
// right-to-left text. Arabic letters take their contextual forms
// (The Unicode Standard §9.2). Each character is set in the first font of
// fonts that has it (combining marks stay with their base character's
// font when it has them), and each run of one font, direction and script
// is shaped with the font's OpenType tables: glyph substitutions (forms,
// ligatures) and positioning (kerning, mark attachment). Fonts without
// Arabic substitution rules use the Arabic presentation forms. Marks the
// font does not position are centred over their base. Formatting
// characters, which have no appearance, are not drawn.
func layoutText(s string, fonts []*Font, dir TextDirection) ([]glyphRun, error) {
	return layoutTextIn(nil, s, fonts, dir)
}

// textItem is a run of text in one font, level and script, in logical
// order: it spans text[start:end].
type textItem struct {
	start, end int
	font       int
	level      uint8
	script     sfnt.Tag
}

// runArena holds the storage of glyph runs for reuse: runs laid out in
// an arena are valid until it is reset.
type runArena struct {
	runs   []glyphRun
	glyphs []uint16
	texts  []string
	xs, ys []float64
}

func (a *runArena) reset() {
	clear(a.texts) // drop references to the text
	a.runs, a.glyphs, a.texts, a.xs, a.ys = a.runs[:0], a.glyphs[:0], a.texts[:0], a.xs[:0], a.ys[:0]
}

// layoutTextIn is layoutText storing the runs in a, if a is not nil.
func layoutTextIn(a *runArena, s string, fonts []*Font, dir TextDirection) ([]glyphRun, error) {
	if len(fonts) == 0 {
		return nil, errors.New("no font set")
	}
	sc := scratchPool.Get().(*scratch)
	defer scratchPool.Put(sc)
	text := sc.text[:0]
	offs := sc.offs[:0] // byte offset of each character in s
	defer func() { sc.text, sc.offs = text[:0], offs[:0] }()
	for i, r := range s {
		text = append(text, r)
		offs = append(offs, i)
	}
	offs = append(offs, len(s))
	for _, r := range text {
		if unicode.IsControl(r) {
			return nil, fmt.Errorf("control character %U in text; FillText draws one line", r)
		}
		if script := needsShaping(r); script != "" {
			return nil, fmt.Errorf("%s text (%U) needs shaping, which is not supported yet", script, r)
		}
	}

	var levels []uint8
	var visual []int // visual position of each character
	if !bidi.PlainLTR(text, bidi.Direction(dir)) {
		para := bidi.Resolve(text, bidi.Direction(dir))
		levels = para.LineLevels()
		visual = make([]int, len(text))
		for k, i := range para.VisualOrder() {
			visual[i] = k
		}
	}
	forms := shape.AppendForms(sc.forms[:0], text)
	defer func() { sc.forms = forms[:0] }()

	// Choose a font for every drawn character.
	font := grow(sc.font, len(text))
	defer func() { sc.font = font[:0] }()
	prev := -1
	for i, r := range text {
		font[i] = -1
		if unicode.Is(unicode.Cf, r) {
			continue // formatting characters have no appearance
		}
		if prev >= 0 && unicode.Is(unicode.Mn, r) && fonts[prev].Has(r) {
			font[i] = prev
			continue
		}
		for k, f := range fonts {
			if f.Has(r) {
				font[i] = k
				break
			}
		}
		if font[i] < 0 {
			return nil, fmt.Errorf("no font has a glyph for %q (%U)", r, r)
		}
		prev = font[i]
	}

	// Items: runs of one font, level and script, in logical order. An
	// item spans text[start:end]; characters without a font inside it
	// (formatting characters) are left out when it is shaped.
	items := sc.items[:0]
	defer func() { sc.items = items[:0] }()
	for i, r := range text {
		if font[i] < 0 {
			if n := len(items); n > 0 {
				items[n-1].end = i + 1
			}
			continue
		}
		var lv uint8
		if levels != nil {
			lv = levels[i]
		}
		scr := scriptOf(r)
		if n := len(items); n > 0 {
			it := &items[n-1]
			if it.font == font[i] && it.level == lv && (scr == 0 || it.script == 0 || scr == it.script) {
				if it.script == 0 {
					it.script = scr
				}
				it.end = i + 1
				continue
			}
		}
		items = append(items, textItem{start: i, end: i + 1, font: font[i], level: lv, script: scr})
	}

	// Items are contiguous in visual order too; put them in that order.
	idx := grow(sc.idx, len(items))
	defer func() { sc.idx = idx[:0] }()
	for k := range idx {
		idx[k] = k
	}
	if visual != nil {
		sort.SliceStable(idx, func(a, b int) bool {
			return visual[items[idx[a]].start] < visual[items[idx[b]].start]
		})
	}
	if a == nil {
		a = &runArena{}
	}
	runs := a.runs[:0]
	for _, k := range idx {
		it := items[k]
		scr := it.script
		if scr == 0 {
			scr = tagDflt
		}
		runs = append(runs, shapeRun(sc, a, s, offs, text, forms, font, it.start, it.end, fonts[it.font], it.level%2 == 1, scr))
	}
	a.runs = runs
	return runs, nil
}

// shapeRun shapes text[start:end] (one font, direction and script;
// characters whose font index is -1 are not drawn) and lays the glyphs
// out in drawing order.
func shapeRun(sc *scratch, a *runArena, s string, offs []int, text []rune, forms []shape.Form, fontOf []int, start, end int, font *Font,
	rtl bool, script sfnt.Tag) glyphRun {
	f := font.f
	buf := sc.buf[:0]
	defer func() { sc.buf = buf[:0] }()
	var mirrored map[int]string // characters drawn with their mirrored form
	for i := start; i < end; i++ {
		if fontOf[i] < 0 {
			continue
		}
		r := text[i]
		if rtl {
			if m, ok := bidi.Mirror(r); ok && font.Has(m) {
				if mirrored == nil {
					mirrored = map[int]string{}
				}
				r, mirrored[i] = m, string(m)
			}
		}
		g, _ := f.GlyphIndex(r)
		mask := uint32(maskGlobal)
		if forms[i] != shape.None {
			mask |= formMask[forms[i]]
		}
		buf = append(buf, sfnt.Glyph{ID: g, Char: i, Mask: mask, Mark: unicode.Is(unicode.Mn, r)})
	}
	if script == tagArab && !f.HasFeatures(false, tagArab, sfnt.MakeTag("init"), sfnt.MakeTag("medi"), sfnt.MakeTag("fina")) {
		buf = presentationForms(font, text, forms, buf)
	}
	buf = f.Substitute(script, 0, gsubStages, buf)
	pos := f.PositionGlyphsInto(script, 0, gposFeatures, buf, sc.pos)
	sc.pos = pos[:0]
	if !f.HasFeatures(true, script, gposFeatures[0].Tag) {
		f.KernTable(buf, pos) // kerning kept in the older 'kern' table
	}

	// Marks the font did not position: centred over their base.
	for i := range buf {
		if !buf[i].Mark || pos[i].Attach >= 0 {
			continue
		}
		j := i - 1
		for j >= 0 && buf[j].Mark {
			j--
		}
		lo, hi, ok := f.GlyphBounds(buf[i].ID)
		if j < 0 || !ok {
			continue
		}
		// Centre the mark's ink on the base's ink, or on its advance when
		// the base has no outline.
		centre := pos[j].XAdvance / 2
		if bl, bh, ok := f.GlyphBounds(buf[j].ID); ok {
			centre = (bl + bh) / 2
		}
		pos[i].Attach = j
		pos[i].XOffset = centre - (lo+hi)/2
		pos[i].YOffset = 0
	}

	// Lay out: bases advance the pen in drawing order (reversed for right
	// to left); attached glyphs sit relative to the glyph they attach to.
	n := len(buf)
	at := func(k int) int { // the k-th glyph in drawing order
		if rtl {
			return n - 1 - k
		}
		return k
	}
	x, y, root := grow(sc.x, n), grow(sc.y, n), grow(sc.root, n)
	sc.x, sc.y, sc.root = x[:0], y[:0], root[:0]
	pen := 0
	for k := 0; k < n; k++ {
		i := at(k)
		if pos[i].Attach >= 0 {
			continue
		}
		x[i], y[i], root[i] = float64(pen+pos[i].XOffset), float64(pos[i].YOffset), i
		pen += pos[i].XAdvance
	}
	for i := 0; i < n; i++ { // a mark attaches to an earlier glyph
		if a := pos[i].Attach; a >= 0 && a < i {
			x[i], y[i], root[i] = x[a]+float64(pos[i].XOffset), y[a]+float64(pos[i].YOffset), root[a]
		} else if a >= 0 {
			pos[i].Attach = -1 // cannot happen in a valid font; draw it in place
			root[i] = i
		}
	}

	run := glyphRun{font: font, width: float64(pen) * font.scale}
	g0 := len(a.glyphs)
	emit := func(i int) {
		a.glyphs = append(a.glyphs, buf[i].ID)
		t := s[offs[buf[i].Char]:offs[buf[i].Char+1]] // a substring: no copy
		if buf[i].Part {
			t = "" // the first glyph of its sequence carries the text
		}
		if m, ok := mirrored[buf[i].Char]; ok && len(buf[i].More) == 0 {
			t = m // the glyph shows the mirrored character
		}
		for _, c := range buf[i].More {
			t += s[offs[c]:offs[c+1]]
		}
		if rtl && len(buf[i].More) > 0 {
			// Text extraction puts right-to-left text in reading order by
			// reversing it, which also reverses the characters of each
			// glyph: a ligature lists them in drawing order, so the
			// reversal restores them.
			t = reverseRunes(t)
		}
		a.texts = append(a.texts, t)
		a.xs = append(a.xs, x[i]*font.scale)
		a.ys = append(a.ys, y[i]*font.scale)
	}
	attached := 0
	for i := 0; i < n; i++ {
		if pos[i].Attach >= 0 {
			attached++
		}
	}
	for k := 0; k < n; k++ {
		i := at(k)
		if attached == 0 { // no marks: drawing order is all there is
			emit(i)
			continue
		}
		if pos[i].Attach >= 0 {
			continue
		}
		// Every glyph has its own position, so the order in the content
		// stream only matters to text extraction: marks follow their base
		// in reading order, which is before it in a right-to-left run.
		// (A right-to-left run is written so that reversing it gives
		// reading order: its marks are written in reverse too.)
		if !rtl {
			emit(i)
			for j := 0; j < n; j++ {
				if pos[j].Attach >= 0 && root[j] == i {
					emit(j)
				}
			}
			continue
		}
		for j := n - 1; j >= 0; j-- {
			if pos[j].Attach >= 0 && root[j] == i {
				emit(j)
			}
		}
		emit(i)
	}
	// Full slice expressions: a later run appending to the arena must not
	// write into this run's glyphs.
	g1 := len(a.glyphs)
	run.glyphs, run.texts = a.glyphs[g0:g1:g1], a.texts[g0:g1:g1]
	run.xs, run.ys = a.xs[g0:g1:g1], a.ys[g0:g1:g1]
	return run
}

func reverseRunes(s string) string {
	r := []rune(s)
	for a, b := 0, len(r)-1; a < b; a, b = a+1, b-1 {
		r[a], r[b] = r[b], r[a]
	}
	return string(r)
}

// scratch is working memory for shaping, reused from line to line.
type scratch struct {
	text       []rune
	offs, font []int
	buf        []sfnt.Glyph
	pos        []sfnt.Position
	x, y       []float64
	root       []int
	forms      []shape.Form
	items      []textItem
	idx        []int
}

var scratchPool = sync.Pool{New: func() any { return new(scratch) }}

// grow returns s with length n, reusing its storage when large enough.
func grow[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	return s[:n]
}

// presentationForms gives Arabic letters their contextual forms through
// the Arabic presentation-form characters, for fonts that encode those
// but have no substitution rules for joining. Lam followed by alef
// becomes the lam-alef ligature.
func presentationForms(font *Font, text []rune, forms []shape.Form, buf []sfnt.Glyph) []sfnt.Glyph {
	out := buf[:0]
	for k := 0; k < len(buf); k++ {
		g := buf[k]
		r := text[g.Char]
		if r == 0x0644 && k+1 < len(buf) {
			next := buf[k+1]
			if lig, ok := shape.LamAlef(text[next.Char], forms[g.Char]); ok {
				if id, ok := font.f.GlyphIndex(lig); ok {
					g.ID, g.More = id, append(g.More, next.Char)
					out = append(out, g)
					k++
					continue
				}
			}
		}
		if pf, ok := shape.Presentation(r, forms[g.Char]); ok {
			if id, ok := font.f.GlyphIndex(pf); ok {
				g.ID = id
			}
		}
		out = append(out, g)
	}
	return out
}

// ---- embedding ----

// fontUse collects, for one save, the glyphs each font must keep and the
// text each glyph stands for.
type fontUse struct {
	order []*Font // in order of first use, for reproducible output
	refs  map[*Font]pdf.Ref
	pairs map[*Font]map[glyphText]uint16 // character ID of each glyph and text
	// For online: the glyphs given a character ID, and the next ID
	// past the font's glyphs.
	seen map[*Font]map[uint16]bool
	next map[*Font]int
}

// glyphText is a glyph shown as a given text. The same glyph can stand
// for different texts (Arabic and Persian yeh share a medial form; a
// bracket is drawn mirrored in right-to-left text), and a ToUnicode CMap
// maps codes, not glyphs: each pair gets its own character ID.
type glyphText struct {
	gid  uint16
	text string
}

func (u *fontUse) add(f *Font, gid uint16, text string, alloc func() pdf.Ref) {
	if u.refs == nil {
		u.refs, u.pairs = map[*Font]pdf.Ref{}, map[*Font]map[glyphText]uint16{}
	}
	if _, ok := u.refs[f]; !ok {
		u.order = append(u.order, f)
		u.refs[f] = alloc()
		u.pairs[f] = map[glyphText]uint16{}
	}
	u.pairs[f][glyphText{gid, text}] = 0
}

// assign gives each glyph-and-text pair a character ID (CID): the glyph
// index for the first text of a glyph, in a reproducible order, and
// numbers past the last glyph for further texts of the same glyph, which
// the font's CIDToGIDMap sends to that glyph.
func (u *fontUse) assign() {
	for _, f := range u.order {
		pairs := make([]glyphText, 0, len(u.pairs[f]))
		for p := range u.pairs[f] {
			pairs = append(pairs, p)
		}
		sort.Slice(pairs, func(i, j int) bool {
			if pairs[i].gid != pairs[j].gid {
				return pairs[i].gid < pairs[j].gid
			}
			return pairs[i].text < pairs[j].text
		})
		next := f.f.NumGlyphs()
		for i, p := range pairs {
			cid := int(p.gid)
			if i > 0 && pairs[i-1].gid == p.gid {
				if next <= 0xFFFF {
					cid = next
					next++
				} else {
					cid = int(u.pairs[f][pairs[i-1]]) // out of codes: share the mapping
				}
			}
			u.pairs[f][p] = uint16(cid)
		}
	}
}

// online gives a glyph-and-text pair its character ID as soon as it is
// first used, for documents written page by page: the glyph index for a
// glyph's first text, numbers past the last glyph for its further texts.
func (u *fontUse) online(f *Font, gid uint16, text string, alloc func() pdf.Ref) uint16 {
	p := glyphText{gid, text}
	if cid, ok := u.pairs[f][p]; ok {
		return cid
	}
	u.add(f, gid, text, alloc)
	if u.seen == nil {
		u.seen, u.next = map[*Font]map[uint16]bool{}, map[*Font]int{}
	}
	seen := u.seen[f]
	if seen == nil {
		seen = map[uint16]bool{}
		u.seen[f] = seen
		u.next[f] = f.f.NumGlyphs()
	}
	cid := int(gid)
	if seen[gid] {
		if n := u.next[f]; n <= 0xFFFF {
			cid = n
			u.next[f]++
		} // else: out of codes; share the glyph's first mapping
	}
	seen[gid] = true
	u.pairs[f][p] = uint16(cid)
	return uint16(cid)
}

func (u *fontUse) cid(f *Font, gid uint16, text string) uint16 {
	return u.pairs[f][glyphText{gid, text}]
}

// writeFonts embeds every font used: a Type 0 font with Identity-H
// encoding over a CIDFontType2 (ISO 32000-2 §9.7), the subset font
// program, a CIDToGIDMap when character IDs and glyph indices differ, and
// a ToUnicode CMap (§9.10.3).
func (u *fontUse) writeFonts(c *copier, cw *pdf.CompactWriter) error {
	for _, f := range u.order {
		type entry struct {
			cid, gid uint16
			text     string
		}
		all := make([]entry, 0, len(u.pairs[f]))
		for p, cid := range u.pairs[f] {
			all = append(all, entry{cid, p.gid, p.text})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].cid != all[j].cid {
				return all[i].cid < all[j].cid
			}
			return all[i].text < all[j].text
		})
		// One entry per character ID (IDs are shared only if a font ran
		// out of them).
		entries := all[:0]
		gidSet := map[uint16]bool{}
		identity := true
		for _, e := range all {
			gidSet[e.gid] = true
			identity = identity && e.cid == e.gid
			if n := len(entries); n == 0 || entries[n-1].cid != e.cid {
				entries = append(entries, e)
			}
		}
		glyphs := make([]uint16, 0, len(gidSet))
		for g := range gidSet {
			glyphs = append(glyphs, g)
		}
		sort.Slice(glyphs, func(i, j int) bool { return glyphs[i] < glyphs[j] })
		prog, err := f.f.Subset(glyphs)
		if err != nil {
			return fmt.Errorf("sarekpdf: font %s: %w", f.Name(), err)
		}
		name := pdf.Name(subsetTag(f, glyphs) + "+" + baseName(f))

		file := c.alloc()
		cw.Write(file, &pdf.Stream{Dict: pdf.Dict{"Length1": pdf.Integer(len(prog)),
			"Filter": pdf.Name("FlateDecode")}, Raw: pdf.Deflate(prog)})

		sf := f.f
		flags := 4 // symbolic: the font's own glyphs, addressed by index
		if sf.FixedPitch {
			flags |= 1
		}
		if sf.ItalicAngle != 0 {
			flags |= 64
		}
		em := func(v int) pdf.Object { return pdf.Real(float64(v) * f.scale) }
		desc := c.alloc()
		cw.Write(desc, pdf.Dict{
			"Type": pdf.Name("FontDescriptor"), "FontName": name, "Flags": pdf.Integer(flags),
			"FontBBox":    pdf.Array{em(sf.XMin), em(sf.YMin), em(sf.XMax), em(sf.YMax)},
			"ItalicAngle": pdf.Real(sf.ItalicAngle), "Ascent": em(sf.Ascent), "Descent": em(sf.Descent),
			"CapHeight": em(sf.CapHeight),
			// StemV is required but only guides font substitution, which
			// an embedded font never needs; estimated from the weight.
			"StemV":     pdf.Integer(10 + 220*(max(sf.Weight, 100)-50)/900),
			"FontFile2": file,
		})

		var w pdf.Array // [first [w1 w2 ...] ...] for runs of consecutive CIDs
		text := make(map[uint16]string, len(entries))
		cids := make([]uint16, len(entries))
		for i := 0; i < len(entries); {
			j := i
			var ws pdf.Array
			for j < len(entries) && (j == i || entries[j].cid == entries[j-1].cid+1) {
				ws = append(ws, pdf.Real(f.width(entries[j].gid)))
				j++
			}
			w = append(w, pdf.Integer(entries[i].cid), ws)
			i = j
		}
		for i, e := range entries {
			cids[i], text[e.cid] = e.cid, e.text
		}
		var toGID pdf.Object = pdf.Name("Identity")
		if !identity {
			m := make([]byte, 2*(int(entries[len(entries)-1].cid)+1))
			for _, e := range entries {
				m[2*int(e.cid)], m[2*int(e.cid)+1] = byte(e.gid>>8), byte(e.gid)
			}
			ref := c.alloc()
			cw.Write(ref, compressed(pdf.Dict{}, m))
			toGID = ref
		}
		cid := c.alloc()
		cw.Write(cid, pdf.Dict{
			"Type": pdf.Name("Font"), "Subtype": pdf.Name("CIDFontType2"), "BaseFont": name,
			"CIDSystemInfo": pdf.Dict{"Registry": pdf.String("Adobe"), "Ordering": pdf.String("Identity"),
				"Supplement": pdf.Integer(0)},
			"FontDescriptor": desc, "W": w, "CIDToGIDMap": toGID,
		})

		toUni := c.alloc()
		cw.Write(toUni, compressed(pdf.Dict{}, toUnicodeCMap(cids, text)))
		cw.Write(u.refs[f], pdf.Dict{
			"Type": pdf.Name("Font"), "Subtype": pdf.Name("Type0"), "BaseFont": name,
			"Encoding": pdf.Name("Identity-H"), "DescendantFonts": pdf.Array{cid}, "ToUnicode": toUni,
		})
	}
	return nil
}

// subsetTag returns the six capital letters that mark a subset font's
// name (§9.6.4), derived from the font and its glyphs so the same subset
// always has the same tag.
func subsetTag(f *Font, glyphs []uint16) string {
	h := sha256.New()
	h.Write([]byte(f.Name()))
	for _, g := range glyphs {
		h.Write([]byte{byte(g >> 8), byte(g)})
	}
	sum := h.Sum(nil)
	tag := make([]byte, 6)
	for i := range tag {
		tag[i] = 'A' + sum[i]%26
	}
	return string(tag)
}

func baseName(f *Font) string {
	if f.f.PostScriptName != "" {
		return f.f.PostScriptName
	}
	return "Font" + strings.ToUpper(strconv.FormatUint(uint64(sha256.Sum256([]byte(f.f.FamilyName))[0]), 16))
}

// toUnicodeCMap maps each character ID to the text it stands for.
func toUnicodeCMap(glyphs []uint16, text map[uint16]string) []byte {
	var b strings.Builder
	b.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n" +
		"/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n" +
		"/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n" +
		"1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	for i := 0; i < len(glyphs); i += 100 {
		chunk := glyphs[i:min(i+100, len(glyphs))]
		fmt.Fprintf(&b, "%d beginbfchar\n", len(chunk))
		for _, g := range chunk {
			fmt.Fprintf(&b, "<%04X> <", g)
			for _, u := range utf16.Encode([]rune(text[g])) {
				fmt.Fprintf(&b, "%04X", u)
			}
			b.WriteString(">\n")
		}
		b.WriteString("endbfchar\n")
	}
	b.WriteString("endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n")
	return []byte(b.String())
}
