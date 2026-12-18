package cff_test

import (
	"math"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/cff"
	"github.com/Trace-Arc/sarek_pdf/internal/testfont"
)

// bounds records an outline's bounding box and its contours.
type bounds struct {
	x0, y0, x1, y1 float64
	contours       int
	open           bool
}

func newBounds() *bounds {
	return &bounds{x0: math.Inf(1), y0: math.Inf(1), x1: math.Inf(-1), y1: math.Inf(-1)}
}

func (b *bounds) pt(x, y float64) {
	b.x0, b.y0 = math.Min(b.x0, x), math.Min(b.y0, y)
	b.x1, b.y1 = math.Max(b.x1, x), math.Max(b.y1, y)
}
func (b *bounds) MoveTo(x, y float64) { b.pt(x, y); b.contours++; b.open = true }
func (b *bounds) LineTo(x, y float64) { b.pt(x, y) }
func (b *bounds) CubeTo(x1, y1, x2, y2, x, y float64) {
	b.pt(x1, y1)
	b.pt(x2, y2)
	b.pt(x, y)
}
func (b *bounds) Close() { b.open = false }

func outline(t *testing.T, f *cff.Font, g uint16) *bounds {
	t.Helper()
	b := newBounds()
	if err := f.Outline(g, b); err != nil {
		t.Fatalf("glyph %d: %v", g, err)
	}
	if b.open {
		t.Errorf("glyph %d: contour left open", g)
	}
	return b
}

func want(t *testing.T, name string, b *bounds, x0, y0, x1, y1 float64) {
	t.Helper()
	if b.x0 != x0 || b.y0 != y0 || b.x1 != x1 || b.y1 != y1 {
		t.Errorf("%s: bounds (%g, %g)-(%g, %g), want (%g, %g)-(%g, %g)", name, b.x0, b.y0, b.x1, b.y1, x0, y0, x1, y1)
	}
}

func TestNameKeyed(t *testing.T) {
	f, err := cff.Parse(testfont.CFF())
	if err != nil {
		t.Fatal(err)
	}
	if f.CIDKeyed() || f.NumGlyphs() != 6 {
		t.Fatalf("CID-keyed %v, %d glyphs", f.CIDKeyed(), f.NumGlyphs())
	}
	if m := f.Matrix(1); m != [6]float64{0.001, 0, 0, 0.001, 0, 0} {
		t.Errorf("matrix %v", m)
	}
	gid := func(name string) uint16 {
		g, ok := f.GlyphByName(name)
		if !ok {
			t.Fatalf("no glyph %s", name)
		}
		if f.GlyphName(g) != name {
			t.Errorf("glyph %d is called %q, want %q", g, f.GlyphName(g), name)
		}
		return g
	}
	// Stem hints and a hint mask before the outline, a local subroutine.
	want(t, "A", outline(t, f, gid("A")), 100, 0, 600, 700)
	// A curve, and a global subroutine closing it.
	b := outline(t, f, gid("B"))
	if b.contours != 1 || b.x0 != 100 || b.x1 != 900 || b.y1 != 600 {
		t.Errorf("B: %+v", b)
	}
	// seac: the base and the accent.
	b = outline(t, f, gid("Agrave"))
	want(t, "Agrave", b, 100, 0, 600, 900)
	if b.contours != 2 {
		t.Errorf("Agrave: %d contours, want 2", b.contours)
	}
	want(t, "box.alt", outline(t, f, gid("box.alt")), 0, 0, 1000, 1000)
	// The standard encoding is built in.
	if g, ok := f.Encoding('A'); !ok || g != gid("A") {
		t.Errorf("code 65: glyph %d, %v", g, ok)
	}
	if g, ok := f.Encoding(193); !ok || g != gid("grave") {
		t.Errorf("code 193: glyph %d, %v", g, ok)
	}
	if cff.StandardName(192) != "" || cff.StandardName(193) != "grave" || cff.StandardName(251) != "germandbls" {
		t.Error("standard encoding names")
	}
}

func TestCIDKeyed(t *testing.T) {
	f, err := cff.Parse(testfont.CIDCFF())
	if err != nil {
		t.Fatal(err)
	}
	if !f.CIDKeyed() {
		t.Fatal("not CID-keyed")
	}
	g10, ok1 := f.GlyphByCID(10)
	g20, ok2 := f.GlyphByCID(20)
	if !ok1 || !ok2 || g10 != 1 || g20 != 2 {
		t.Fatalf("CID 10 -> %d %v, CID 20 -> %d %v", g10, ok1, g20, ok2)
	}
	if _, ok := f.GlyphByCID(11); ok {
		t.Error("CID 11 has a glyph")
	}
	if m := f.Matrix(g10); m[0] != 0.001 {
		t.Errorf("first font dictionary's matrix %v", m)
	}
	if m := f.Matrix(g20); m[0] != 0.002 || m[3] != 0.002 {
		t.Errorf("second font dictionary's matrix %v", m)
	}
	want(t, "CID 20", outline(t, f, g20), 0, 0, 500, 500)
}

func TestRejects(t *testing.T) {
	for _, b := range [][]byte{nil, {1}, {2, 0, 4, 4}, []byte("not a font at all")} {
		if _, err := cff.Parse(b); err == nil {
			t.Errorf("%q parsed", b)
		}
	}
}

func FuzzCFF(f *testing.F) {
	f.Add(testfont.CFF())
	f.Add(testfont.CIDCFF())
	f.Fuzz(func(t *testing.T, data []byte) {
		font, err := cff.Parse(data)
		if err != nil {
			return
		}
		for g := 0; g < font.NumGlyphs() && g < 64; g++ {
			font.Outline(uint16(g), newBounds())
		}
	})
}
