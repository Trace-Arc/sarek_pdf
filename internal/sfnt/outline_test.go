package sfnt

import (
	"fmt"
	"strings"
	"testing"
)

// recorder writes an outline as text.
type recorder struct{ strings.Builder }

func (r *recorder) MoveTo(x, y float64)         { fmt.Fprintf(r, "M%g,%g ", x, y) }
func (r *recorder) LineTo(x, y float64)         { fmt.Fprintf(r, "L%g,%g ", x, y) }
func (r *recorder) QuadTo(cx, cy, x, y float64) { fmt.Fprintf(r, "Q%g,%g,%g,%g ", cx, cy, x, y) }
func (r *recorder) Close()                      { r.WriteString("Z ") }

func TestOutlines(t *testing.T) {
	f, err := ParseOutlines(sample(nil), 0)
	if err != nil {
		t.Fatal(err)
	}
	outline := func(g uint16) string {
		var r recorder
		if err := f.Outline(g, &r); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(r.String())
	}
	// Simple glyphs are the rectangles the test fonts draw: the advance
	// less 50 units a side, from the baseline to 700.
	if got, want := outline(1), "M50,0 L550,0 L550,700 L50,700 Z"; got != want {
		t.Errorf("glyph A = %q, want %q", got, want)
	}
	// A composite places its components, the second 100 units higher.
	if got, want := outline(5), "M50,0 L550,0 L550,700 L50,700 Z M50,100 L600,100 L600,800 L50,800 Z"; got != want {
		t.Errorf("composite = %q, want %q", got, want)
	}
	if got := outline(999); got != "" {
		t.Errorf("glyph out of range drew %q", got)
	}
	for _, tc := range []struct {
		pid, eid uint16
		code     uint32
		want     uint16
	}{
		{3, 1, 'B', 2},
		{3, 1, '世', 3},
		{3, 10, 0x1D11E, 4},
		{3, 1, 'z', 0},
	} {
		g, _ := f.CmapLookup(tc.pid, tc.eid, tc.code)
		if g != tc.want {
			t.Errorf("cmap (%d,%d) %#x = %d, want %d", tc.pid, tc.eid, tc.code, g, tc.want)
		}
	}
	if f.HasCmap(1, 0) {
		t.Error("a Macintosh cmap where there is none")
	}
}

// Fonts embedded in PDF files are often subsets without the tables text
// needs: their outlines still draw.
func TestOutlinesOfASubsetWithoutCmapOrMetrics(t *testing.T) {
	full, err := Parse(sample(nil), 0)
	if err != nil {
		t.Fatal(err)
	}
	stripped := map[string][]byte{}
	for tag, data := range full.tables {
		if tag != "cmap" && tag != "hmtx" && tag != "hhea" && tag != "name" && tag != "OS/2" && tag != "post" {
			stripped[tag] = data
		}
	}
	f, err := ParseOutlines(assembleTables(stripped), 0)
	if err != nil {
		t.Fatal(err)
	}
	var r recorder
	if err := f.Outline(2, &r); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(r.String()), "M50,0 L600,0 L600,700 L50,700 Z"; got != want {
		t.Errorf("glyph B = %q, want %q", got, want)
	}
	if _, ok := f.CmapLookup(3, 1, 'B'); ok {
		t.Error("a lookup without a cmap succeeded")
	}
}

// assembleTables writes a font file of the given tables.
func assembleTables(tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	for i := range tags {
		for j := i + 1; j < len(tags); j++ {
			if tags[j] < tags[i] {
				tags[i], tags[j] = tags[j], tags[i]
			}
		}
	}
	n := len(tags)
	out := make([]byte, 12+16*n)
	be.PutUint32(out, 0x00010000)
	be.PutUint16(out[4:], uint16(n))
	for i, t := range tags {
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
		rec := 12 + 16*i
		copy(out[rec:], t)
		be.PutUint32(out[rec+8:], uint32(len(out)))
		be.PutUint32(out[rec+12:], uint32(len(tables[t])))
		out = append(out, tables[t]...)
	}
	return out
}

func FuzzOutlines(f *testing.F) {
	f.Add(sample(nil))
	f.Fuzz(func(t *testing.T, data []byte) {
		font, err := ParseOutlines(data, 0)
		if err != nil {
			return
		}
		var r recorder
		for g := 0; g < min(font.NumGlyphs(), 64); g++ {
			r.Reset()
			_ = font.Outline(uint16(g), &r)
		}
		for _, c := range []uint32{0, 'A', 0xF041, 0x1D11E} {
			font.CmapLookup(3, 1, c)
			font.CmapLookup(3, 0, c)
			font.CmapLookup(1, 0, c)
		}
	})
}

// A contour of off-curve points only starts midway between the first two
// and is all quadratic curves through the implied midpoints.
func TestOutlineOfOffCurvePointsOnly(t *testing.T) {
	var d []byte
	for _, v := range []int16{1, -100, -100, 100, 100} { // one contour, bounding box
		d = be.AppendUint16(d, uint16(v))
	}
	d = be.AppendUint16(d, 3)                         // last point
	d = be.AppendUint16(d, 0)                         // no instructions
	d = append(d, 0, 0, 0, 0)                         // four off-curve points, 2-byte coordinates
	for _, v := range []int16{100, -100, -100, 100} { // x: 100, 0, -100, 0
		d = be.AppendUint16(d, uint16(v))
	}
	for _, v := range []int16{0, 100, -100, -100} { // y: 0, 100, 0, -100
		d = be.AppendUint16(d, uint16(v))
	}
	var r recorder
	if err := simpleOutline(d, 1, &r, [6]float64{1, 0, 0, 1, 0, 0}); err != nil {
		t.Fatal(err)
	}
	want := "M50,50 Q0,100,-50,50 Q-100,0,-50,-50 Q0,-100,50,-50 Q100,0,50,50 Z"
	if got := strings.TrimSpace(r.String()); got != want {
		t.Errorf("outline = %q, want %q", got, want)
	}
}
