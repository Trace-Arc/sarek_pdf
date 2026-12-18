package type1_test

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/testfont"
	"github.com/Trace-Arc/sarek_pdf/internal/type1"
)

type bounds struct {
	x0, y0, x1, y1 float64
	contours       int
}

func (b *bounds) pt(x, y float64) {
	b.x0, b.y0 = math.Min(b.x0, x), math.Min(b.y0, y)
	b.x1, b.y1 = math.Max(b.x1, x), math.Max(b.y1, y)
}
func (b *bounds) MoveTo(x, y float64) { b.pt(x, y); b.contours++ }
func (b *bounds) LineTo(x, y float64) { b.pt(x, y) }
func (b *bounds) CubeTo(x1, y1, x2, y2, x, y float64) {
	b.pt(x1, y1)
	b.pt(x2, y2)
	b.pt(x, y)
}
func (b *bounds) Close() {}

func outline(t *testing.T, f *type1.Font, name string) *bounds {
	t.Helper()
	b := &bounds{x0: math.Inf(1), y0: math.Inf(1), x1: math.Inf(-1), y1: math.Inf(-1)}
	if err := f.Outline(name, b); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return b
}

func want(t *testing.T, name string, b *bounds, x0, y0, x1, y1 float64) {
	t.Helper()
	if b.x0 != x0 || b.y0 != y0 || b.x1 != x1 || b.y1 != y1 {
		t.Errorf("%s: bounds (%g, %g)-(%g, %g), want (%g, %g)-(%g, %g)", name, b.x0, b.y0, b.x1, b.y1, x0, y0, x1, y1)
	}
}

// pfb wraps a program in PFB segments: the clear text, the encrypted
// part, the trailer.
func pfb(p []byte) []byte {
	i := indexOf(p, "eexec") + 6
	j := indexOf(p, "\n0000")
	var out []byte
	for k, seg := range [][]byte{p[:i], p[i:j], p[j:]} {
		h := []byte{0x80, byte(1 + k%2), 0, 0, 0, 0}
		binary.LittleEndian.PutUint32(h[2:], uint32(len(seg)))
		out = append(append(out, h...), seg...)
	}
	return append(out, 0x80, 3)
}

func indexOf(b []byte, s string) int {
	for i := 0; i+len(s) <= len(b); i++ {
		if string(b[i:i+len(s)]) == s {
			return i
		}
	}
	return -1
}

func TestFont(t *testing.T) {
	for name, data := range map[string][]byte{
		"binary": testfont.Type1(false),
		"hex":    testfont.Type1(true),
		"PFB":    pfb(testfont.Type1(false)),
	} {
		t.Run(name, func(t *testing.T) {
			f, err := type1.Parse(data)
			if err != nil {
				t.Fatal(err)
			}
			if f.Matrix() != [6]float64{0.001, 0, 0, 0.001, 0, 0} {
				t.Errorf("matrix %v", f.Matrix())
			}
			if f.EncodingName('A') != "A" || f.EncodingName(192) != "Agrave" || f.EncodingName('C') != "" {
				t.Errorf("encoding: %q %q %q", f.EncodingName('A'), f.EncodingName(192), f.EncodingName('C'))
			}
			want(t, "A", outline(t, f, "A"), 100, 0, 600, 700)
			// Flex through the other subroutines, then a line back.
			b := outline(t, f, "B")
			want(t, "B", b, 100, 0, 500, 100)
			if b.contours != 1 {
				t.Errorf("B: %d contours", b.contours)
			}
			b = outline(t, f, "Agrave")
			want(t, "Agrave", b, 100, 0, 600, 900)
			if b.contours != 2 {
				t.Errorf("Agrave: %d contours", b.contours)
			}
			if !f.HasGlyph("grave") || f.HasGlyph("C") {
				t.Error("HasGlyph")
			}
			if err := f.Outline("C", &bounds{}); err == nil {
				t.Error("C drawn")
			}
		})
	}
}

// The accent of Agrave: its own box at x 200-300 moved by
// adx + sbx - asb = 50 + 100 - 200.
func TestSeacPlacesAccent(t *testing.T) {
	f, err := type1.Parse(testfont.Type1(false))
	if err != nil {
		t.Fatal(err)
	}
	var pts [][2]float64
	rec := recorder{pts: &pts}
	if err := f.Outline("Agrave", rec); err != nil {
		t.Fatal(err)
	}
	minX := math.Inf(1)
	for _, p := range pts {
		if p[1] >= 800 {
			minX = math.Min(minX, p[0])
		}
	}
	if minX != 150 {
		t.Errorf("accent starts at x %g, want 150", minX)
	}
}

type recorder struct{ pts *[][2]float64 }

func (r recorder) MoveTo(x, y float64)             { *r.pts = append(*r.pts, [2]float64{x, y}) }
func (r recorder) LineTo(x, y float64)             { *r.pts = append(*r.pts, [2]float64{x, y}) }
func (r recorder) CubeTo(_, _, _, _, x, y float64) { *r.pts = append(*r.pts, [2]float64{x, y}) }
func (r recorder) Close()                          {}

func TestRejects(t *testing.T) {
	for _, b := range [][]byte{nil, []byte("%!PS-AdobeFont-1.0"), []byte("currentfile eexec 00000000")} {
		if _, err := type1.Parse(b); err == nil {
			t.Errorf("%q parsed", b)
		}
	}
}

func FuzzType1(f *testing.F) {
	f.Add(testfont.Type1(false))
	f.Add(testfont.Type1(true))
	f.Fuzz(func(t *testing.T, data []byte) {
		font, err := type1.Parse(data)
		if err != nil {
			return
		}
		for _, n := range []string{".notdef", "A", "B", "Agrave", "grave"} {
			font.Outline(n, &bounds{})
		}
	})
}
