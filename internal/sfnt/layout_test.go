package sfnt

import (
	"reflect"
	"testing"

	tf "github.com/Trace-Arc/sarek_pdf/internal/testfont"
)

const (
	mGlobal = 1 << iota
	mFina
	mMedi
	mInit
)

var (
	arab   = MakeTag("arab")
	stages = [][]Feature{
		{{MakeTag("fina"), mFina}, {MakeTag("medi"), mMedi}, {MakeTag("init"), mInit}},
		{{MakeTag("rlig"), mGlobal}},
		{{MakeTag("liga"), mGlobal}, {MakeTag("calt"), mGlobal}},
	}
	positioning = []Feature{{MakeTag("kern"), mGlobal}, {MakeTag("mark"), mGlobal}}
)

func shapingFont(t *testing.T) *Font {
	t.Helper()
	f, err := Parse(tf.ShapingFont(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func ids(buf []Glyph) []uint16 {
	out := make([]uint16, len(buf))
	for i, g := range buf {
		out[i] = g.ID
	}
	return out
}

func TestSubstituteForms(t *testing.T) {
	f := shapingFont(t)
	buf := []Glyph{{ID: tf.GBeh, Mask: mInit}, {ID: tf.GBeh, Mask: mMedi}, {ID: tf.GBeh, Mask: mFina}, {ID: tf.GBeh, Mask: mGlobal}}
	got := ids(f.Substitute(arab, 0, stages, buf))
	if want := []uint16{tf.GBehInit, tf.GBehMedi, tf.GBehFina, tf.GBeh}; !reflect.DeepEqual(got, want) {
		t.Fatalf("forms %v, want %v", got, want)
	}
}

func TestLigatureSkipsMarks(t *testing.T) {
	f := shapingFont(t)
	// lam, fatha, alef: the required ligature skips the mark, which stays
	// after the ligature and belongs to its first component.
	buf := []Glyph{
		{ID: tf.GLam, Char: 0, Mask: mGlobal | mInit},
		{ID: tf.GFatha, Char: 1, Mask: mGlobal, Mark: true},
		{ID: tf.GAlef, Char: 2, Mask: mGlobal | mFina},
	}
	out := f.Substitute(arab, 0, stages, buf)
	if got := ids(out); !reflect.DeepEqual(got, []uint16{tf.GLamAlef, tf.GFatha}) {
		t.Fatalf("glyphs %v", got)
	}
	if out[0].Char != 0 || !reflect.DeepEqual(out[0].More, []int{2}) {
		t.Errorf("ligature stands for %d %v, want 0 [2]", out[0].Char, out[0].More)
	}
	if out[1].ligID != out[0].ligID || out[1].ligComp != 1 {
		t.Errorf("mark belongs to ligature %d component %d", out[1].ligID, out[1].ligComp)
	}
	// A glyph the font's class table does not list has no class, even for
	// a character Unicode calls a mark: the lookup does not skip it, so it
	// keeps lam and alef apart.
	buf = []Glyph{
		{ID: tf.GLam, Char: 0, Mask: mGlobal | mInit},
		{ID: tf.GA, Char: 1, Mask: mGlobal, Mark: true},
		{ID: tf.GAlef, Char: 2, Mask: mGlobal | mFina},
	}
	if got := ids(f.Substitute(arab, 0, stages, buf)); reflect.DeepEqual(got, []uint16{tf.GLamAlef, tf.GA}) {
		t.Errorf("an unclassified glyph was skipped as a mark: %v", got)
	}
	// Medial lam takes the final ligature.
	buf = []Glyph{{ID: tf.GBeh, Mask: mGlobal | mInit}, {ID: tf.GLam, Mask: mGlobal | mMedi}, {ID: tf.GAlef, Mask: mGlobal | mFina}}
	if got := ids(f.Substitute(arab, 0, stages, buf)); !reflect.DeepEqual(got, []uint16{tf.GBehInit, tf.GLamAlefFina}) {
		t.Errorf("glyphs %v", got)
	}
}

func TestLigaAndChainedContext(t *testing.T) {
	f := shapingFont(t)
	latn := MakeTag("latn")
	for _, tc := range []struct{ in, want []uint16 }{
		{[]uint16{tf.GF, tf.GI}, []uint16{tf.GFi}},
		{[]uint16{tf.GX, tf.GY}, []uint16{tf.GXAlt, tf.GY}}, // x before y
		{[]uint16{tf.GX, tf.GX}, []uint16{tf.GX, tf.GX}},
		{[]uint16{tf.GY, tf.GX}, []uint16{tf.GY, tf.GX}},
	} {
		buf := make([]Glyph, len(tc.in))
		for i, g := range tc.in {
			buf[i] = Glyph{ID: g, Char: i, Mask: mGlobal}
		}
		if got := ids(f.Substitute(latn, 0, stages, buf)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%v -> %v, want %v", tc.in, got, tc.want)
		}
	}
	// A feature not asked for is not applied.
	buf := []Glyph{{ID: tf.GF, Mask: mGlobal}, {ID: tf.GI, Mask: mGlobal}}
	if got := ids(f.Substitute(latn, 0, [][]Feature{{{MakeTag("calt"), mGlobal}}}, buf)); len(got) != 2 {
		t.Errorf("liga applied without being enabled: %v", got)
	}
}

func TestPositionKernAndMarks(t *testing.T) {
	f := shapingFont(t)
	pos := f.PositionGlyphs(MakeTag("latn"), 0, positioning, []Glyph{{ID: tf.GA, Mask: mGlobal}, {ID: tf.GV, Mask: mGlobal}})
	if pos[0].XAdvance != 500-80 || pos[1].XAdvance != 500 {
		t.Errorf("kerning: %+v", pos)
	}
	buf := []Glyph{{ID: tf.GBehInit, Mask: mGlobal}, {ID: tf.GFatha, Mask: mGlobal, Mark: true}}
	pos = f.PositionGlyphs(arab, 0, positioning, buf)
	// The mark's anchor (-250, 750) lands on the base's (300, 700).
	if p := pos[1]; p.Attach != 0 || p.XOffset != 550 || p.YOffset != -50 {
		t.Errorf("mark: %+v", p)
	}
	if pos[0].Attach != -1 {
		t.Errorf("base attached: %+v", pos[0])
	}
}

func TestHasFeatures(t *testing.T) {
	f := shapingFont(t)
	if !f.HasFeatures(false, arab, MakeTag("init")) || f.HasFeatures(false, arab, MakeTag("smcp")) {
		t.Error("GSUB features")
	}
	if !f.HasFeatures(true, MakeTag("cyrl"), MakeTag("kern")) { // falls back to DFLT
		t.Error("DFLT fallback")
	}
	plain, _ := Parse(tf.PresentationFont(), 0)
	if plain.HasFeatures(false, arab, MakeTag("init")) {
		t.Error("a font without GSUB has features")
	}
	// Without layout tables, nothing changes.
	buf := []Glyph{{ID: 1, Mask: mInit}}
	if got := plain.Substitute(arab, 0, stages, buf); got[0].ID != 1 {
		t.Error("substitution without GSUB")
	}
}

// FuzzLayout feeds random bytes in place of the layout tables: shaping
// must neither panic nor loop.
func FuzzLayout(f *testing.F) {
	font, _ := Parse(tf.ShapingFont(), 0)
	f.Add(font.tables["GSUB"], font.tables["GPOS"], font.tables["GDEF"], []byte{2, 6, 14, 10, 15, 16, 20, 22})
	f.Fuzz(func(t *testing.T, gsub, gpos, gdef, glyphs []byte) {
		ft, _ := Parse(tf.ShapingFont(), 0)
		ft.tables["GSUB"], ft.tables["GPOS"], ft.tables["GDEF"] = gsub, gpos, gdef
		buf := make([]Glyph, 0, len(glyphs))
		for i, g := range glyphs {
			if len(buf) < 64 {
				buf = append(buf, Glyph{ID: uint16(g) % 24, Char: i, Mask: 0xFF, Mark: g%5 == 0})
			}
		}
		buf = ft.Substitute(arab, 0, stages, buf)
		ft.PositionGlyphs(arab, 0, positioning, buf)
	})
}
