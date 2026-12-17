package sarekpdf

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	tf "github.com/Trace-Arc/sarek_pdf/internal/testfont"
)

func loadTestFont(t testing.TB, data []byte) *Font {
	t.Helper()
	f, err := LoadFont(data)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// drawn returns the glyphs and texts of s in drawing order.
func drawn(t *testing.T, s string, fonts ...*Font) ([]uint16, []string, []glyphRun) {
	t.Helper()
	runs, err := layoutText(s, fonts, TextAuto)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	var gs []uint16
	var texts []string
	for _, r := range runs {
		gs = append(gs, r.glyphs...)
		texts = append(texts, r.texts...)
	}
	return gs, texts, runs
}

func TestArabicShaping(t *testing.T) {
	f := loadTestFont(t, tf.ShapingFont())
	for _, tc := range []struct {
		text   string
		glyphs []uint16 // in drawing order, left to right
		texts  []string
	}{
		// Two behs join: initial then final, drawn right to left.
		{"بب", []uint16{tf.GBehFina, tf.GBehInit}, []string{"ب", "ب"}},
		{"ببب", []uint16{tf.GBehFina, tf.GBehMedi, tf.GBehInit}, []string{"ب", "ب", "ب"}},
		// Lam-alef becomes one glyph standing for both letters. Right to
		// left, a glyph's characters are listed in drawing order, so that
		// reversing the line (as text extraction does) gives reading
		// order.
		{"لا", []uint16{tf.GLamAlef}, []string{"ال"}},
		{"بلا", []uint16{tf.GLamAlefFina, tf.GBehInit}, []string{"ال", "ب"}},
		{"ب", []uint16{tf.GBeh}, []string{"ب"}},
	} {
		gs, texts, _ := drawn(t, tc.text, f)
		if !reflect.DeepEqual(gs, tc.glyphs) || !reflect.DeepEqual(texts, tc.texts) {
			t.Errorf("%q: drew %v %q, want %v %q", tc.text, gs, texts, tc.glyphs, tc.texts)
		}
	}
}

func TestMarkAttachedByAnchor(t *testing.T) {
	f := loadTestFont(t, tf.ShapingFont())
	gs, texts, runs := drawn(t, "بَ", f)
	// Right to left, the mark is written before its letter.
	if !reflect.DeepEqual(gs, []uint16{tf.GFatha, tf.GBeh}) || texts[0] != "\u064E" {
		t.Fatalf("drew %v %q", gs, texts)
	}
	r := runs[0]
	// Beh's anchor (250, 700) meets the fatha's (-250, 750).
	if r.xs[0]-r.xs[1] != 500 || r.ys[0]-r.ys[1] != -50 || r.width != 500 {
		t.Errorf("mark at (%v, %v) from its base, run width %v", r.xs[0]-r.xs[1], r.ys[0]-r.ys[1], r.width)
	}
	// The vertical offset is drawn with the text rise, then reset.
	c := NewCanvas()
	c.SetFont(10, f)
	c.FillText(0, 20, "بَ")
	o, err := c.Overlay()
	if err != nil {
		t.Fatal(err)
	}
	if ops := string(o.Ops); !strings.Contains(ops, "-0.5 Ts") || !strings.Contains(ops, "0 Ts\n") {
		t.Errorf("no text rise for the mark:\n%s", ops)
	}
}

func TestLatinKerningLigaturesAlternates(t *testing.T) {
	f := loadTestFont(t, tf.ShapingFont())
	gs, _, runs := drawn(t, "AV", f)
	if !reflect.DeepEqual(gs, []uint16{tf.GA, tf.GV}) || runs[0].xs[1] != 420 || runs[0].width != 920 {
		t.Errorf("AV: %v at %v, width %v", gs, runs[0].xs, runs[0].width)
	}
	c := NewCanvas()
	c.SetFont(10, f)
	if w := c.MeasureText("AV"); w != 9.2 {
		t.Errorf("measured %v, want 9.2 (kerned)", w)
	}
	if gs, texts, _ := drawn(t, "fi", f); !reflect.DeepEqual(gs, []uint16{tf.GFi}) || texts[0] != "fi" {
		t.Errorf("fi: %v %q", gs, texts)
	}
	if gs, _, _ := drawn(t, "xy xx", f); !reflect.DeepEqual(gs, []uint16{tf.GXAlt, tf.GY, tf.GSpace, tf.GX, tf.GX}) {
		t.Errorf("contextual alternate: %v", gs)
	}
}

func TestMixedDirectionRuns(t *testing.T) {
	f := loadTestFont(t, tf.ShapingFont())
	// A left-to-right line: AV, a space, then the Arabic word drawn right
	// to left.
	gs, _, runs := drawn(t, "AV بب", f)
	if !reflect.DeepEqual(gs, []uint16{tf.GA, tf.GV, tf.GSpace, tf.GBehFina, tf.GBehInit}) {
		t.Errorf("drew %v", gs)
	}
	total := 0.0
	for _, r := range runs {
		total += r.width
	}
	if total != 920+250+1000 {
		t.Errorf("width %v", total)
	}
}

func TestPresentationFormFallback(t *testing.T) {
	f := loadTestFont(t, tf.PresentationFont())
	glyph := func(r rune) uint16 { g, _ := f.f.GlyphIndex(r); return g }
	for _, tc := range []struct {
		text   string
		glyphs []uint16
	}{
		{"بب", []uint16{glyph(0xFE90), glyph(0xFE91)}},
		{"ببب", []uint16{glyph(0xFE90), glyph(0xFE92), glyph(0xFE91)}},
		{"لا", []uint16{glyph(0xFEFB)}},
		{"بلا", []uint16{glyph(0xFEFC), glyph(0xFE91)}},
	} {
		if gs, _, _ := drawn(t, tc.text, f); !reflect.DeepEqual(gs, tc.glyphs) {
			t.Errorf("%q: %v, want %v", tc.text, gs, tc.glyphs)
		}
	}
	// The text of a presentation-form glyph is the letter typed.
	if _, texts, _ := drawn(t, "بلا", f); !reflect.DeepEqual(texts, []string{"ال", "ب"}) {
		t.Errorf("texts %q", texts)
	}
}

// TestOneGlyphSeveralTexts draws one glyph standing for two different
// characters (as Arabic and Persian yeh share medial forms): each keeps
// its own text, through its own character ID.
func TestOneGlyphSeveralTexts(t *testing.T) {
	shared := []tf.Glyph{{Runes: []rune{' '}, Advance: 250}, {Runes: []rune{'A', 'Α'}, Advance: 500}, {Runes: []rune{'B'}, Advance: 500}}
	f := loadTestFont(t, tf.Build(tf.Font{Name: "Shared Glyph", Glyphs: shared}))
	out := drawDoc(t, func(c *Canvas) {
		c.SetFont(12, f)
		c.FillText(20, 30, "AB ΑB") // Latin A, then Greek capital alpha
	})
	text, _ := out.Text(context.Background())
	if strings.TrimSpace(text) != "AB ΑB" {
		t.Fatalf("extracted %q", text)
	}
	for _, font := range embeddedFonts(out) {
		cid := out.r.Dict(out.r.Array(font["DescendantFonts"])[0])
		if out.r.Stream(cid["CIDToGIDMap"]) == nil {
			t.Error("no CIDToGIDMap for a glyph with two texts")
		}
	}
}

func BenchmarkShapeArabic(b *testing.B) {
	data := mustRead(b, "/System/Library/Fonts/Supplemental/Arial.ttf")
	f := loadTestFont(b, data)
	line := "صمام V-101 يحتاج إلى استبدال (عاجل) قبل 31.12.2026 لا إله إلا الله"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := layoutText(line, []*Font{f}, TextAuto); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(len([]rune(line))), "ns/char")
}

func mustRead(b *testing.B, path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		b.Skip(err)
	}
	return data
}

func BenchmarkShapeLatin(b *testing.B) {
	f := loadTestFont(b, mustRead(b, "/System/Library/Fonts/Supplemental/Arial.ttf"))
	line := "The quick brown fox jumps over the lazy dog: AVAWAY To Wo. 0123456789 fi fl"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := layoutText(line, []*Font{f}, TextAuto); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(len([]rune(line))), "ns/char")
}

// TestSplitGlyphExtractsOnce: a font that draws a letter as two glyphs (a
// dotless body and its dots, by a multiple substitution) gives the
// letter's text to the first only, and the letter extracts once.
func TestSplitGlyphExtractsOnce(t *testing.T) {
	const (
		gSpace = 1 + iota
		gQ
		gBody
		gDots
	)
	glyphs := []tf.Glyph{{Runes: []rune{' '}, Advance: 250}, {Runes: []rune{'q'}, Advance: 500},
		{Advance: 500}, {Box: &[4]int{100, 600, 300, 700}}}
	gsub := tf.Layout([]string{"latn", "DFLT"}, []tf.Feature{{Tag: "ccmp", Lookups: []int{0}}},
		[]tf.Lookup{{Type: 2, Subtables: [][]byte{tf.MultipleSubst(map[uint16][]uint16{gQ: {gBody, gDots}})}}})
	f := loadTestFont(t, tf.Build(tf.Font{Name: "Split Test", Glyphs: glyphs,
		Tables: map[string][]byte{"GSUB": gsub, "GDEF": tf.GDEF(map[uint16]int{gDots: 3})}}))
	ids, texts, _ := drawn(t, "qq", f)
	if len(ids) != 4 || ids[0] != gBody || texts[0] != "q" || texts[1] != "" {
		t.Fatalf("glyphs %v texts %q", ids, texts)
	}
	out := drawDoc(t, func(c *Canvas) {
		c.SetFont(14, f)
		c.FillText(40, 50, "qq")
	})
	if text, _ := out.Text(context.Background()); strings.TrimSpace(text) != "qq" {
		t.Fatalf("extracted %q", text)
	}
}

// TestSplitGlyphKeepsWordSpaces: in right-to-left text whose letters are
// drawn with their dots apart (zero-width glyphs standing for no text),
// the space between words survives extraction.
func TestSplitGlyphKeepsWordSpaces(t *testing.T) {
	const (
		gSpace = 1 + iota
		gBet
		gBody
		gDots
	)
	// A wide body, and dots drawn left of their origin, as fonts draw a
	// mark that sits over the end of a wide letter: placed, they start
	// well to the right of the letter's origin.
	glyphs := []tf.Glyph{{Runes: []rune{' '}, Advance: 250}, {Runes: []rune{0x05D1}, Advance: 1300},
		{Advance: 1300, Box: &[4]int{0, 0, 1300, 700}}, {Box: &[4]int{-750, 600, -550, 700}}}
	gsub := tf.Layout([]string{"hebr", "DFLT"}, []tf.Feature{{Tag: "ccmp", Lookups: []int{0}}},
		[]tf.Lookup{{Type: 2, Subtables: [][]byte{tf.MultipleSubst(map[uint16][]uint16{gBet: {gBody, gDots}})}}})
	// The font places the dots over the end of the letter by anchors.
	gpos := tf.Layout([]string{"hebr", "DFLT"}, []tf.Feature{{Tag: "mark", Lookups: []int{0}}},
		[]tf.Lookup{{Type: 4, Subtables: [][]byte{tf.MarkAttach(
			map[uint16][2]int{gDots: {-650, 600}}, map[uint16][2]int{gBody: {1200, 700}})}}})
	f := loadTestFont(t, tf.Build(tf.Font{Name: "Split RTL Test", Glyphs: glyphs,
		Tables: map[string][]byte{"GSUB": gsub, "GPOS": gpos, "GDEF": tf.GDEF(map[uint16]int{gDots: 3})}}))
	text := "בבב בב בבב"
	out := drawDoc(t, func(c *Canvas) {
		c.SetFont(14, f)
		c.FillText(40, 50, text)
	})
	if got, _ := out.Text(context.Background()); strings.TrimSpace(got) != text {
		t.Fatalf("extracted %q, want %q", got, text)
	}
}
