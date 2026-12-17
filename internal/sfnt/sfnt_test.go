package sfnt

import (
	"bytes"
	"errors"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/testfont"
)

// sample: A (1), B (2), 世 (3), a supplementary-plane character (4),
// a composite of A and B (5), and Ω (6), unused below.
func sample(mod func(*testfont.Font)) []byte {
	f := testfont.Font{Name: "Sample Sans", Glyphs: []testfont.Glyph{
		{Runes: []rune{'A'}, Advance: 600},
		{Runes: []rune{'B'}, Advance: 650},
		{Runes: []rune{'世'}, Advance: 1000},
		{Runes: []rune{'\U0001D11E'}, Advance: 700},
		{Runes: []rune{'É'}, Advance: 600, Components: []int{1, 2}},
		{Runes: []rune{'Ω'}, Advance: 800},
	}}
	if mod != nil {
		mod(&f)
	}
	return testfont.Build(f)
}

func TestParse(t *testing.T) {
	for _, short := range []bool{false, true} {
		f, err := Parse(sample(func(f *testfont.Font) { f.ShortLoca = short }), 0)
		if err != nil {
			t.Fatal(err)
		}
		if f.PostScriptName != "Sample-Sans" || f.FamilyName != "Sample Sans" {
			t.Errorf("names %q %q", f.PostScriptName, f.FamilyName)
		}
		if f.UnitsPerEm() != 1000 || f.NumGlyphs() != 7 || f.Ascent != 800 || f.Descent != -200 || f.CapHeight != 700 {
			t.Errorf("metrics %+v", f)
		}
		for r, want := range map[rune]uint16{'A': 1, 'B': 2, '世': 3, '\U0001D11E': 4, 'É': 5} {
			if g, ok := f.GlyphIndex(r); !ok || g != want {
				t.Errorf("%q: glyph %d %v, want %d", r, g, ok, want)
			}
		}
		if _, ok := f.GlyphIndex('z'); ok {
			t.Error("unmapped character found")
		}
		if f.Advance(3) != 1000 || f.Advance(2) != 650 || f.Advance(999) != 0 {
			t.Error("advances")
		}
	}
	// Format 4 only: characters beyond the BMP are simply not mapped.
	f, err := Parse(sample(func(f *testfont.Font) { f.OmitFormat12 = true }), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.GlyphIndex('\U0001D11E'); ok {
		t.Error("supplementary character mapped through format 4")
	}
	if g, _ := f.GlyphIndex('世'); g != 3 {
		t.Errorf("format 4 BMP lookup gave %d", g)
	}
}

func TestParseCollectionAndErrors(t *testing.T) {
	a, b := sample(nil), sample(func(f *testfont.Font) { f.Name = "Second" })
	ttc := testfont.Collection(a, b)
	f, err := Parse(ttc, 1)
	if err != nil || f.FamilyName != "Second" {
		t.Fatalf("collection font 1: %v %v", f, err)
	}
	if _, err := Parse(ttc, 2); err == nil {
		t.Error("index beyond collection accepted")
	}
	if _, err := Parse(a, 1); err == nil {
		t.Error("index into a single font accepted")
	}
	cff := append([]byte("OTTO"), a[4:]...)
	if _, err := Parse(cff, 0); !errors.Is(err, ErrUnsupported) {
		t.Errorf("CFF font: %v", err)
	}
	if _, err := Parse(sample(func(f *testfont.Font) { f.FsType = 0x0002 }), 0); err == nil {
		t.Error("restricted-licence font accepted")
	}
	if _, err := Parse(sample(func(f *testfont.Font) { f.FsType = 0x0200 }), 0); err == nil {
		t.Error("bitmap-only font accepted")
	}
	for i := 0; i < len(a); i += 7 { // every truncation fails cleanly
		Parse(a[:i], 0)
	}
}

// glyphData returns each glyph's outline from a font program.
func glyphData(t *testing.T, font []byte) [][]byte {
	t.Helper()
	f := &Font{tables: map[string][]byte{}}
	n := int(be.Uint16(font[4:]))
	for i := 0; i < n; i++ {
		rec := font[12+16*i:]
		off, ln := be.Uint32(rec[8:]), be.Uint32(rec[12:])
		f.tables[string(rec[:4])] = font[off : off+ln]
	}
	f.numGlyphs = int(be.Uint16(f.tables["maxp"][4:]))
	f.longLoca = be.Uint16(f.tables["head"][50:]) == 1
	loca, err := f.locations()
	if err != nil {
		t.Fatal(err)
	}
	out := make([][]byte, f.numGlyphs)
	for g := range out {
		out[g] = f.tables["glyf"][loca[g]:loca[g+1]]
	}
	return out
}

func TestSubset(t *testing.T) {
	src := sample(nil)
	f, _ := Parse(src, 0)
	orig := glyphData(t, src)
	sub, err := f.Subset([]uint16{5}) // the composite only
	if err != nil {
		t.Fatal(err)
	}
	got := glyphData(t, sub)
	// Kept: .notdef, the composite and both of its components.
	for g, want := range []bool{true, true, true, false, false, true, false} {
		if kept := len(got[g]) > 0; kept != want {
			t.Errorf("glyph %d kept=%v, want %v", g, kept, want)
		} else if kept && !bytes.Equal(bytes.TrimRight(got[g], "\x00"), bytes.TrimRight(orig[g], "\x00")) {
			t.Errorf("glyph %d outline changed", g)
		}
	}
	if len(sub) >= len(src) {
		t.Errorf("subset is not smaller: %d >= %d", len(sub), len(src))
	}
	if s := checksum(sub); s != 0xB1B0AFBA {
		t.Errorf("file checksum %#x", s)
	}
	// Tables are the ones a PDF needs, in tag order.
	var tags []string
	for i := 0; i < int(be.Uint16(sub[4:])); i++ {
		tags = append(tags, string(sub[12+16*i:16+16*i]))
	}
	if want := "glyf head hhea hmtx loca maxp"; joined(tags) != want {
		t.Errorf("tables %q", tags)
	}

	// A licence that forbids subsetting keeps every glyph.
	whole, _ := Parse(sample(func(f *testfont.Font) { f.FsType = 0x0100 }), 0)
	sub, err = whole.Subset([]uint16{1})
	if err != nil {
		t.Fatal(err)
	}
	for g, d := range glyphData(t, sub) {
		if len(d) == 0 {
			t.Errorf("glyph %d dropped from a font that forbids subsetting", g)
		}
	}
}

func joined(s []string) string {
	var b bytes.Buffer
	for i, x := range s {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(x)
	}
	return b.String()
}

func FuzzParse(f *testing.F) {
	f.Add(sample(nil))
	f.Add(sample(func(f *testfont.Font) { f.ShortLoca = true }))
	f.Add(testfont.Collection(sample(nil)))
	f.Fuzz(func(t *testing.T, data []byte) {
		font, err := Parse(data, 0)
		if err != nil {
			return
		}
		for _, r := range []rune{'A', 'É', '世', 0x1D11E, 0} {
			if g, ok := font.GlyphIndex(r); ok {
				font.Advance(g)
			}
		}
		font.Subset([]uint16{0, 1, 2, 3, 4, 5, 6, 65535})
	})
}
