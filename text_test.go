package sarekpdf

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/testfont"
	"github.com/Trace-Arc/sarek_pdf/model"
)

func runes(s string, adv int) []testfont.Glyph {
	var gs []testfont.Glyph
	for _, r := range s {
		gs = append(gs, testfont.Glyph{Runes: []rune{r}, Advance: adv})
	}
	return gs
}

// latinFont covers Latin, Greek, digits and a few symbols; glyph 1 is a
// space. cjkFont covers a few ideographs and a musical symbol beyond the
// BMP.
func latinFont(t testing.TB, mod ...func(*testfont.Font)) *Font {
	t.Helper()
	tf := testfont.Font{Name: "Test Latin", Glyphs: append(runes(" ", 250),
		runes("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789.,:-€éöüΩμέγα\u0301", 500)...)}
	for _, m := range mod {
		m(&tf)
	}
	f, err := LoadFont(testfont.Build(tf))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func cjkFont(t testing.TB) *Font {
	t.Helper()
	f, err := LoadFont(testfont.Build(testfont.Font{Name: "Test CJK",
		Glyphs: runes("价格世界漢字かなカナ한글\U0001D11E", 1000)}))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// typeset draws each line of text on a fresh copy of a one-page document
// with the canvas setup given, and returns the saved document.
func typeset(t *testing.T, draw func(c *Canvas)) *Document {
	t.Helper()
	e := mustOpen(t, onePage("", "")).Edit()
	p, _ := e.Page(1)
	c := NewCanvas()
	draw(c)
	if err := p.DrawCanvas(c); err != nil {
		t.Fatal(err)
	}
	return mustOpen(t, save(t, e))
}

func TestFillTextRoundTrip(t *testing.T) {
	latin := latinFont(t)
	var width float64
	out := typeset(t, func(c *Canvas) {
		c.SetFont(20, latin)
		width = c.MeasureText("Hello Wörld")
		c.FillText(100, 120, "Hello Wörld")
	})
	text, _ := out.Text(context.Background())
	if strings.TrimSpace(text) != "Hello Wörld" {
		t.Fatalf("extracted %q", text)
	}
	// "Hello Wörld": 10 glyphs of 500 and a space of 250, at 20pt.
	if width != (10*500+250)*20.0/1000 {
		t.Fatalf("measured %v", width)
	}
	r := find(t, out, "Hello").Rects[0]
	if math.Abs(r.X0-100) > 0.5 || math.Abs(r.X1-150) > 0.5 || r.Y1 < 115 || r.Y0 > 120 {
		t.Fatalf("Hello at %+v, want x 100..150 above baseline 120", r)
	}
}

func TestFillTextFallbackAndScripts(t *testing.T) {
	latin, cjk := latinFont(t), cjkFont(t)
	line := "Price 价格 € Ωμέγα 漢字かなカナ한글 \U0001D11E é"
	out := typeset(t, func(c *Canvas) {
		c.SetFont(12, latin, cjk)
		c.FillText(50, 60, line)
	})
	text, _ := out.Text(context.Background())
	if got := strings.Join(strings.Fields(text), " "); got != line {
		t.Fatalf("extracted %q\nwant      %q", got, line)
	}
	fonts := embeddedFonts(out)
	if len(fonts) != 2 {
		t.Fatalf("%d fonts embedded, want 2", len(fonts))
	}
	// Each subset lists widths for exactly the glyphs used.
	for _, f := range fonts {
		cid := out.r.Dict(out.r.Array(f["DescendantFonts"])[0])
		n := 0
		w := out.r.Array(cid["W"])
		for i := 1; i < len(w); i += 2 {
			n += len(out.r.Array(w[i]))
		}
		base := string(out.r.Name(f["BaseFont"]))
		switch {
		case strings.HasSuffix(base, "+Test-Latin"):
			if n != len([]rune("Pricea€Ωμέγ é")) { // distinct characters from the Latin font
				t.Errorf("Latin subset has %d widths", n)
			}
		case strings.HasSuffix(base, "+Test-CJK"):
			if n != len([]rune("价格漢字かなカナ한글\U0001D11E")) {
				t.Errorf("CJK subset has %d widths", n)
			}
		default:
			t.Errorf("unexpected font %q", base)
		}
		if len(base) < 8 || base[6] != '+' {
			t.Errorf("font name %q has no subset tag", base)
		}
	}
}

// embeddedFonts returns the Type 0 fonts used by the page's overlays.
func embeddedFonts(d *Document) map[pdf.Ref]pdf.Dict {
	out := map[pdf.Ref]pdf.Dict{}
	for _, pg := range d.pages {
		for _, xo := range d.r.Dict(d.r.Dict(pg.Dict["Resources"])["XObject"]) {
			form := d.r.Stream(xo)
			if form == nil {
				continue
			}
			for _, f := range d.r.Dict(d.r.Dict(form.Dict["Resources"])["Font"]) {
				if ref, ok := f.(pdf.Ref); ok && d.r.Name(d.r.Dict(ref)["Subtype"]) == "Type0" {
					out[ref] = d.r.Dict(ref)
				}
			}
		}
	}
	return out
}

func TestFontEmbeddedOncePerDocument(t *testing.T) {
	latin := latinFont(t)
	d := mustOpen(t, samplePDF(true))
	e := d.Edit()
	for n := 1; n <= 2; n++ {
		p, _ := e.Page(n)
		for _, word := range []string{"Alpha", "Beta"} { // two canvases per page
			c := NewCanvas()
			c.SetFont(10, latin)
			c.FillText(40, float64(30*n), word)
			if err := p.DrawCanvas(c); err != nil {
				t.Fatal(err)
			}
		}
	}
	out := mustOpen(t, save(t, e))
	fonts := embeddedFonts(out)
	if len(fonts) != 1 {
		t.Fatalf("%d embeddings of one font", len(fonts))
	}
	for _, f := range fonts {
		cid := out.r.Dict(out.r.Array(f["DescendantFonts"])[0])
		w := out.r.Array(cid["W"])
		n := 0
		for i := 1; i < len(w); i += 2 {
			n += len(out.r.Array(w[i]))
		}
		if n != len("AlphaBet") { // A l p h a B e t: the union over all pages
			t.Errorf("%d glyphs, want the union of 8", n)
		}
	}
	for _, word := range []string{"Alpha", "Beta"} {
		ms, _ := out.Search(context.Background(), word, SearchOptions{CaseSensitive: true})
		if len(ms) != 2 {
			t.Errorf("%q found %d times, want once per page", word, len(ms))
		}
	}
}

func TestFillTextErrors(t *testing.T) {
	latin := latinFont(t)
	for name, tc := range map[string]struct {
		text string
		set  bool
	}{
		"Arabic":      {"مرحبا", true},
		"Hebrew":      {"שלום", true},
		"Devanagari":  {"नमस्ते", true},
		"Thai":        {"สวัสดี", true},
		"missing":     {"Hello ☃", true},
		"control":     {"two\nlines", true},
		"no font set": {"Hello", false},
	} {
		c := NewCanvas()
		if tc.set {
			c.SetFont(12, latin)
		}
		c.FillText(0, 10, tc.text)
		if c.Err() == nil {
			t.Errorf("%s: no error", name)
		}
	}
	for name, set := range map[string]func(c *Canvas){
		"size zero": func(c *Canvas) { c.SetFont(0, latin) },
		"no fonts":  func(c *Canvas) { c.SetFont(12) },
		"nil font":  func(c *Canvas) { c.SetFont(12, nil) },
	} {
		c := NewCanvas()
		set(c)
		if c.Err() == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFontStateFollowsSaveRestore(t *testing.T) {
	latin, cjk := latinFont(t), cjkFont(t)
	c := NewCanvas()
	c.SetFont(10, latin)
	c.Save()
	c.SetFont(30, cjk)
	c.Restore()
	if w := c.MeasureText("AB"); w != 10 { // 2 × 500/1000 × 10pt
		t.Fatalf("after Restore: width %v, want 10", w)
	}
}

func TestLoadFontErrors(t *testing.T) {
	good := testfont.Build(testfont.Font{Name: "X", Glyphs: runes("A", 500)})
	for name, data := range map[string][]byte{
		"empty":      nil,
		"truncated":  good[:40],
		"CFF":        append([]byte("OTTO"), good[4:]...),
		"restricted": testfont.Build(testfont.Font{Name: "X", Glyphs: runes("A", 500), FsType: 2}),
	} {
		if _, err := LoadFont(data); err == nil {
			t.Errorf("%s font loaded", name)
		}
	}
	ttc := testfont.Collection(good, testfont.Build(testfont.Font{Name: "Second", Glyphs: runes("B", 500)}))
	f, err := LoadFontAt(ttc, 1)
	if err != nil || f.Name() != "Second" || !f.Has('B') || f.Has('A') {
		t.Fatalf("collection: %v %v", f, err)
	}
}

func TestTextWithEncryptionAndDeterminism(t *testing.T) {
	latin, cjk := latinFont(t), cjkFont(t)
	build := func(opts ...SaveOption) []byte {
		e := mustOpen(t, onePage("/Rotate 90", "")).Edit()
		p, _ := e.Page(1)
		c := NewCanvas()
		c.SetFillColor(model.Color{B: 200})
		c.SetFont(14, latin, cjk)
		c.FillText(30, 40, "Ωμέγα 世界 Zoé")
		if err := p.DrawCanvas(c); err != nil {
			t.Fatal(err)
		}
		return saveWith(t, e, opts...)
	}
	a, b := build(), build()
	if string(a) != string(b) {
		t.Error("same text, different bytes")
	}
	out := mustOpen(t, build(WithEncryption(Encryption{Permissions: PermPrint})))
	text, _ := out.Text(context.Background())
	if strings.TrimSpace(text) != "Ωμέγα 世界 Zoé" {
		t.Fatalf("encrypted text extracted as %q", text)
	}
}

func BenchmarkFillText(b *testing.B) {
	latin, cjk := latinFont(b), cjkFont(b)
	line := "The quick brown fox jumps over the lazy dog 0123456789 价格世界"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := NewCanvas()
		c.SetFont(10, latin, cjk)
		for y := 0; y < 50; y++ {
			c.FillText(10, float64(10+12*y), line)
		}
		if _, err := c.Overlay(); err != nil {
			b.Fatal(err)
		}
	}
}
