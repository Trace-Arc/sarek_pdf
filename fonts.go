package sarekpdf

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/Trace-Arc/sarek_pdf/internal/bidi"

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
	{"Arabic", unicode.Arabic}, {"Syriac", unicode.Syriac},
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
	// Arabic presentation forms, and the supplementary blocks of
	// right-to-left scripts, many of which join or reorder.
	if (r >= 0xFB50 && r <= 0xFDFF) || (r >= 0xFE70 && r <= 0xFEFF) || (r >= 0x10800 && r <= 0x10FFF) || (r >= 0x1E800 && r <= 0x1EFFF) {
		return "right-to-left"
	}
	return ""
}

// glyphRun is text set in one font.
type glyphRun struct {
	font   *Font
	glyphs []uint16
	texts  []string // the text each glyph stands for
	width  float64  // in 1/1000 em
	// shift[i] moves the pen before glyph i, and tail after the last
	// glyph, in 1/1000 em to the right. They place combining marks; nil
	// when the run has none.
	shift []float64
	tail  float64

	base     int     // index of the last base glyph, -1 if none yet
	fromBase float64 // pen position relative to that base's origin
}

// placeMark positions glyph g, a combining mark, centred horizontally
// over the base glyph before it, and returns the pen to the end of the
// base, so marks add no width. Fonts design mark outlines for positioning
// tables that are not applied yet, and differently for different
// scripts; centring on the outline is right for all of them, and close to
// what those tables do for the common marks.
func (run *glyphRun) placeMark(g uint16) bool {
	if run.base < 0 {
		return false
	}
	f := run.font
	lo, hi, ok := f.f.GlyphBounds(g)
	if !ok {
		return false
	}
	baseW := f.width(run.glyphs[run.base])
	markLo, markW := float64(lo)*f.scale, float64(hi-lo)*f.scale
	origin := (baseW-markW)/2 - markLo // mark origin, relative to the base origin
	if run.shift == nil {
		run.shift = make([]float64, len(run.glyphs))
	}
	run.shift = append(run.shift, origin-run.fromBase)
	run.fromBase = origin + f.width(g)
	run.glyphs = append(run.glyphs, g)
	// Before the next glyph, back to the end of the base.
	run.tail = baseW - run.fromBase
	return true
}

// add appends a base (or unpositioned) glyph.
func (run *glyphRun) add(g uint16) {
	if run.shift != nil {
		run.shift = append(run.shift, run.tail)
	}
	run.tail = 0
	run.base = len(run.glyphs)
	run.glyphs = append(run.glyphs, g)
	run.fromBase = run.font.width(g)
	run.width += run.font.width(g)
}

// TextDirection is the base direction of a line of text.
type TextDirection uint8

const (
	// TextAuto takes the direction of the first letter with a strong
	// direction: right to left for Hebrew, left to right for Latin.
	TextAuto TextDirection = iota
	TextLTR
	TextRTL
)

// layoutText returns s as runs in visual order, left to right, each set
// in the first font of fonts that has its characters.
//
// The order comes from the Unicode Bidirectional Algorithm (UAX #9) for
// a single line with base direction dir. In right-to-left runs, combining
// marks are kept after their base character (L3), so they are drawn over
// it, and characters with a mirrored form are mirrored (L4). Formatting
// characters, which have no appearance, are not drawn. Combining marks
// stay with the font of their base character when that font has them.
func layoutText(s string, fonts []*Font, dir TextDirection) ([]glyphRun, error) {
	if len(fonts) == 0 {
		return nil, errors.New("no font set")
	}
	text := make([]rune, 0, len(s))
	offs := make([]int, 0, len(s)+1) // byte offset of each character in s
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
	var order []int
	if bidi.PlainLTR(text, bidi.Direction(dir)) {
		levels, order = make([]uint8, len(text)), make([]int, len(text))
		for i := range order {
			order[i] = i
		}
	} else {
		para := bidi.Resolve(text, bidi.Direction(dir))
		levels, order = para.LineLevels(), para.VisualOrder()
		keepMarksAfterBase(text, levels, order)
	}

	var runs []glyphRun
	var prev *Font
	for _, i := range order {
		r := text[i]
		if unicode.Is(unicode.Cf, r) {
			continue // formatting characters have no appearance
		}
		str := s[offs[i]:offs[i+1]] // a substring: no copy
		if levels[i]%2 == 1 {
			if m, ok := bidi.Mirror(r); ok {
				r, str = m, string(m)
			}
		}
		var font *Font
		var g uint16
		if prev != nil && unicode.Is(unicode.Mn, r) {
			if gg, ok := prev.f.GlyphIndex(r); ok {
				font, g = prev, gg
			}
		}
		for _, f := range fonts {
			if font != nil {
				break
			}
			if gg, ok := f.f.GlyphIndex(r); ok {
				font, g = f, gg
			}
		}
		if font == nil {
			return nil, fmt.Errorf("no font has a glyph for %q (%U)", r, r)
		}
		if len(runs) == 0 || runs[len(runs)-1].font != font {
			runs = append(runs, glyphRun{font: font, base: -1})
		}
		run := &runs[len(runs)-1]
		if !(unicode.Is(unicode.Mn, r) && run.placeMark(g)) {
			run.add(g)
		}
		run.texts = append(run.texts, str)
		prev = font
	}
	return runs, nil
}

// keepMarksAfterBase moves combining marks that the reordering placed
// before their base character in a right-to-left run back after it
// (UAX #9 L3), since a mark is drawn over the character before it.
func keepMarksAfterBase(text []rune, levels []uint8, order []int) {
	isMark := func(i int) bool { return bidi.ClassOf(text[i]) == bidi.NSM }
	for k := 0; k < len(order); k++ {
		if levels[order[k]]%2 == 0 || !isMark(order[k]) {
			continue
		}
		j := k
		for j < len(order) && levels[order[j]]%2 == 1 && isMark(order[j]) {
			j++
		}
		if j < len(order) && levels[order[j]]%2 == 1 {
			for a, b := k, j; a < b; a, b = a+1, b-1 {
				order[a], order[b] = order[b], order[a]
			}
		}
		k = j
	}
}

// ---- embedding ----

// fontUse collects, for one save, the glyphs each font must keep and the
// text each glyph stands for.
type fontUse struct {
	order []*Font // in order of first use, for reproducible output
	refs  map[*Font]pdf.Ref
	text  map[*Font]map[uint16]string
}

func (u *fontUse) add(f *Font, glyphs map[uint16]string, alloc func() pdf.Ref) {
	if u.refs == nil {
		u.refs, u.text = map[*Font]pdf.Ref{}, map[*Font]map[uint16]string{}
	}
	if _, ok := u.refs[f]; !ok {
		u.order = append(u.order, f)
		u.refs[f] = alloc()
		u.text[f] = map[uint16]string{}
	}
	for g, s := range glyphs {
		if _, ok := u.text[f][g]; !ok {
			u.text[f][g] = s
		}
	}
}

// writeFonts embeds every font used: a Type 0 font with Identity-H
// encoding over a CIDFontType2 whose CIDs are glyph indices (ISO 32000-2
// §9.7), the subset font program, and a ToUnicode CMap (§9.10.3).
func (u *fontUse) writeFonts(c *copier, cw *pdf.CompactWriter) error {
	for _, f := range u.order {
		used := u.text[f]
		glyphs := make([]uint16, 0, len(used))
		for g := range used {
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

		var w pdf.Array // [first [w1 w2 ...] ...] for runs of consecutive glyphs
		for i := 0; i < len(glyphs); {
			j := i
			var ws pdf.Array
			for j < len(glyphs) && (j == i || glyphs[j] == glyphs[j-1]+1) {
				ws = append(ws, pdf.Real(f.width(glyphs[j])))
				j++
			}
			w = append(w, pdf.Integer(glyphs[i]), ws)
			i = j
		}
		cid := c.alloc()
		cw.Write(cid, pdf.Dict{
			"Type": pdf.Name("Font"), "Subtype": pdf.Name("CIDFontType2"), "BaseFont": name,
			"CIDSystemInfo": pdf.Dict{"Registry": pdf.String("Adobe"), "Ordering": pdf.String("Identity"),
				"Supplement": pdf.Integer(0)},
			"FontDescriptor": desc, "W": w, "CIDToGIDMap": pdf.Name("Identity"),
		})

		toUni := c.alloc()
		cw.Write(toUni, compressed(pdf.Dict{}, toUnicodeCMap(glyphs, used)))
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

// toUnicodeCMap maps each glyph to the text it stands for.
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
