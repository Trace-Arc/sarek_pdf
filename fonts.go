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
	"unicode/utf8"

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
	{"Arabic", unicode.Arabic}, {"Hebrew", unicode.Hebrew}, {"Syriac", unicode.Syriac},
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
	// Fast path: Latin, Greek, Cyrillic and other alphabets below Hebrew,
	// and the symbol, CJK and Hangul blocks, have none of these scripts.
	if r < 0x0590 || (r >= 0x2000 && r < 0xA800) || (r >= 0xAC00 && r < 0xFB1D) {
		return ""
	}
	for _, s := range shapingScripts {
		if unicode.Is(s.table, r) {
			return s.name
		}
	}
	// Right-to-left letters in the presentation-form and supplementary blocks.
	if (r >= 0xFB1D && r <= 0xFDFF) || (r >= 0xFE70 && r <= 0xFEFF) || (r >= 0x10800 && r <= 0x10FFF) || (r >= 0x1E800 && r <= 0x1EFFF) {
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
}

// layoutText splits s into runs, each in the first font of fonts that
// has its characters. Combining marks stay with the font of the
// character they combine with when that font has them.
func layoutText(s string, fonts []*Font) ([]glyphRun, error) {
	if len(fonts) == 0 {
		return nil, errors.New("no font set")
	}
	var runs []glyphRun
	var prev *Font
	for i, r := range s {
		if unicode.IsControl(r) {
			return nil, fmt.Errorf("control character %U in text; FillText draws one line", r)
		}
		if script := needsShaping(r); script != "" {
			return nil, fmt.Errorf("%s text (%U) needs shaping or right-to-left layout, which is not supported yet", script, r)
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
			runs = append(runs, glyphRun{font: font})
		}
		run := &runs[len(runs)-1]
		run.glyphs = append(run.glyphs, g)
		run.texts = append(run.texts, s[i:i+utf8.RuneLen(r)]) // a substring: no copy
		run.width += font.width(g)
		prev = font
	}
	return runs, nil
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
