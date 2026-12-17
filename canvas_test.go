package sarekpdf

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/model"
)

var (
	red  = model.Color{R: 255}
	blue = model.Color{B: 255}
)

func ops(t *testing.T, c *Canvas) string {
	t.Helper()
	o, err := c.Overlay()
	if err != nil {
		t.Fatal(err)
	}
	return string(o.Ops)
}

func TestCanvasOperators(t *testing.T) {
	c := NewCanvas()
	c.SetStrokeColor(red)
	c.SetLineWidth(2.5)
	c.SetLineCap(RoundCap)
	c.SetLineJoin(BevelJoin)
	c.SetDash([]float64{3, 1.5}, 0)
	c.MoveTo(10, 20)
	c.LineTo(30, 40)
	c.Stroke()
	c.SetFillColor(model.Color{R: 51, G: 102, B: 153})
	c.Rect(1, 2, 3, 4)
	c.Fill(EvenOdd)
	want := "1 0 0 RG\n2.5 w\n1 J\n2 j\n[3 1.5] 0 d\n10 20 m\n30 40 l\nS\n" +
		"0.2 0.4 0.6 rg\n1 2 3 4 re\nf*\n"
	if got := ops(t, c); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// Style may change while a path is built: it applies when the path is
// painted, so the path is emitted after the style operators.
func TestCanvasStyleAppliesAtPaintTime(t *testing.T) {
	c := NewCanvas()
	c.MoveTo(0, 0)
	c.LineTo(10, 0)
	c.SetStrokeColor(red)
	c.Stroke()
	if got := ops(t, c); got != "1 0 0 RG\n0 0 m\n10 0 l\nS\n" {
		t.Fatalf("got %q", got)
	}
}

func TestCanvasUnpaintedPathAndOpenSaves(t *testing.T) {
	c := NewCanvas()
	c.Save()
	c.Save()
	c.SetLineWidth(1)
	c.Rect(0, 0, 1, 1) // never painted
	if got := ops(t, c); got != "q\nq\n1 w\nQ\nQ\n" {
		t.Fatalf("got %q", got)
	}
	if _, err := NewCanvas().Overlay(); err == nil {
		t.Error("empty canvas accepted")
	}
}

func TestCanvasOpacityResourcesAreShared(t *testing.T) {
	c := NewCanvas()
	c.SetOpacity(0.5, 0.25)
	c.SetOpacity(1, 1)
	c.SetOpacity(0.5, 0.25)
	o, err := c.Overlay()
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Opacity) != 2 || o.Opacity["GS1"] != (Opacity{0.5, 0.25}) ||
		string(o.Ops) != "/GS1 gs\n/GS2 gs\n/GS1 gs\n" {
		t.Fatalf("%q %v", o.Ops, o.Opacity)
	}
}

func TestCanvasErrors(t *testing.T) {
	for name, draw := range map[string]func(c *Canvas){
		"NaN":                func(c *Canvas) { c.LineTo(math.NaN(), 0) },
		"infinite":           func(c *Canvas) { c.Rect(0, 0, math.Inf(1), 1) },
		"restore underflow":  func(c *Canvas) { c.Restore() },
		"transform in path":  func(c *Canvas) { c.MoveTo(0, 0); c.Translate(1, 1) },
		"save in path":       func(c *Canvas) { c.Rect(0, 0, 1, 1); c.Save() },
		"negative width":     func(c *Canvas) { c.SetLineWidth(-1) },
		"negative dash":      func(c *Canvas) { c.SetDash([]float64{1, -1}, 0) },
		"zero dash":          func(c *Canvas) { c.SetDash([]float64{0, 0}, 0) },
		"opacity range":      func(c *Canvas) { c.SetOpacity(1.5, 1) },
		"miter limit":        func(c *Canvas) { c.SetMiterLimit(0.5) },
		"line cap":           func(c *Canvas) { c.SetLineCap(7) },
		"line join":          func(c *Canvas) { c.SetLineJoin(7) },
		"huge":               func(c *Canvas) { c.Circle(0, 0, 1e12) },
		"sticky after error": func(c *Canvas) { c.SetLineWidth(-1); c.SetLineWidth(1) },
	} {
		c := NewCanvas()
		draw(c)
		c.Rect(0, 0, 1, 1)
		c.Stroke()
		if c.Err() == nil {
			t.Errorf("%s: no error", name)
		}
		if _, err := c.Overlay(); err == nil {
			t.Errorf("%s: Overlay ignored the error", name)
		}
	}
}

// curves parses the path operators of a canvas and returns its cubic
// segments as (p0, p1, p2, p3).
func curves(t *testing.T, s string) [][4]model.Point {
	t.Helper()
	var out [][4]model.Point
	var nums []float64
	var cur model.Point
	for _, tok := range strings.Fields(s) {
		if v, err := strconv.ParseFloat(tok, 64); err == nil {
			nums = append(nums, v)
			continue
		}
		switch tok {
		case "m", "l":
			cur = model.Point{X: nums[0], Y: nums[1]}
		case "c":
			p := [4]model.Point{cur, {X: nums[0], Y: nums[1]}, {X: nums[2], Y: nums[3]}, {X: nums[4], Y: nums[5]}}
			out = append(out, p)
			cur = p[3]
		}
		nums = nums[:0]
	}
	return out
}

func bezier(p [4]model.Point, u float64) model.Point {
	a, b, c, d := (1-u)*(1-u)*(1-u), 3*u*(1-u)*(1-u), 3*u*u*(1-u), u*u*u
	return model.Point{X: a*p[0].X + b*p[1].X + c*p[2].X + d*p[3].X, Y: a*p[0].Y + b*p[1].Y + c*p[2].Y + d*p[3].Y}
}

// maxRadialError samples every curve and returns the largest relative
// deviation of its distance from (cx, cy) from r.
func maxRadialError(segs [][4]model.Point, cx, cy, r float64) float64 {
	worst := 0.0
	for _, s := range segs {
		for i := 0; i <= 64; i++ {
			p := bezier(s, float64(i)/64)
			worst = math.Max(worst, math.Abs(math.Hypot(p.X-cx, p.Y-cy)-r)/r)
		}
	}
	return worst
}

func TestCanvasCircleAndArcFollowTheCircle(t *testing.T) {
	c := NewCanvas()
	c.Circle(100, 50, 40)
	c.Stroke()
	segs := curves(t, ops(t, c))
	if len(segs) != 4 {
		t.Fatalf("%d curves", len(segs))
	}
	if e := maxRadialError(segs, 100, 50, 40); e > 3e-4 {
		t.Fatalf("circle deviates by %.5f%%", e*100)
	}

	for _, tc := range []struct{ start, sweep float64 }{
		{0, math.Pi / 3}, {1, 3 * math.Pi / 2}, {0.5, -2.5}, {0, 2 * math.Pi}, {2, 9}, // 9 rad is capped to a full turn
	} {
		c := NewCanvas()
		c.Arc(0, 0, 10, tc.start, tc.sweep)
		c.Stroke()
		segs := curves(t, ops(t, c))
		if e := maxRadialError(segs, 0, 0, 10); e > 3e-4 {
			t.Errorf("arc %v: deviates by %.5f%%", tc, e*100)
		}
		sweep := math.Max(-2*math.Pi, math.Min(2*math.Pi, tc.sweep))
		end := segs[len(segs)-1][3]
		if math.Hypot(end.X-10*math.Cos(tc.start+sweep), end.Y-10*math.Sin(tc.start+sweep)) > 1e-5 {
			t.Errorf("arc %v ends at %v", tc, end)
		}
	}

	// Positive angles turn clockwise as displayed: a quarter turn from
	// the right-hand point ends at the bottom (larger y).
	c = NewCanvas()
	c.Arc(0, 0, 10, 0, math.Pi/2)
	c.Stroke()
	if end := curves(t, ops(t, c))[0][3]; math.Abs(end.X) > 1e-5 || math.Abs(end.Y-10) > 1e-5 {
		t.Fatalf("quarter turn ends at %v", end)
	}
}

func TestCanvasRoundedRect(t *testing.T) {
	c := NewCanvas()
	c.RoundedRect(10, 20, 100, 40, 8)
	c.Fill(NonZero)
	segs := curves(t, ops(t, c))
	centres := []model.Point{{X: 102, Y: 28}, {X: 102, Y: 52}, {X: 18, Y: 52}, {X: 18, Y: 28}}
	if len(segs) != 4 {
		t.Fatalf("%d corners", len(segs))
	}
	for i, s := range segs {
		if e := maxRadialError([][4]model.Point{s}, centres[i].X, centres[i].Y, 8); e > 3e-4 {
			t.Errorf("corner %d deviates by %.5f%%", i, e*100)
		}
	}
	// A radius larger than half the height is reduced to fit.
	c = NewCanvas()
	c.RoundedRect(0, 0, 100, 10, 50)
	c.Fill(NonZero)
	if e := maxRadialError(curves(t, ops(t, c))[:1], 95, 5, 5); e > 3e-4 {
		t.Errorf("clamped corner deviates by %.5f%%", e*100)
	}
	// Zero radius is a plain rectangle; negative sizes are normalised.
	c = NewCanvas()
	c.RoundedRect(10, 10, -5, -5, 0)
	c.Fill(NonZero)
	if got := ops(t, c); got != "5 5 5 5 re\nf\n" {
		t.Fatalf("got %q", got)
	}
}

func TestCanvasQuadTo(t *testing.T) {
	c := NewCanvas()
	c.MoveTo(0, 0)
	c.QuadTo(30, 60, 90, 0)
	c.Stroke()
	seg := curves(t, ops(t, c))[0]
	// A quadratic Bézier with control (30, 60) passes (37.5, 30) at u = 1/2.
	if p := bezier(seg, 0.5); math.Abs(p.X-37.5) > 1e-6 || math.Abs(p.Y-30) > 1e-6 {
		t.Fatalf("midpoint %v", p)
	}
}

// TestCanvasRoundTrip draws on rotated pages, saves, and reads the paths
// back with the extractor: positions are in display space whatever the
// rotation, and colours and widths survive.
func TestCanvasRoundTrip(t *testing.T) {
	for _, rot := range []int{0, 90, 180, 270} {
		src := onePage("/Rotate "+strconv.Itoa(rot), "")
		e := mustOpen(t, src).Edit()
		p, _ := e.Page(1)
		c := NewCanvas()
		c.SetFillColor(red)
		c.Rect(100, 120, 50, 30)
		c.Fill(NonZero)
		c.SetStrokeColor(blue)
		c.SetLineWidth(2)
		c.Circle(300, 200, 40)
		c.Stroke()
		if err := p.DrawCanvas(c); err != nil {
			t.Fatal(err)
		}
		out, err := OpenBytes(save(t, e), WithTables(false))
		if err != nil {
			t.Fatal(err)
		}
		pg, err := out.Page(context.Background(), 1)
		if err != nil {
			t.Fatal(err)
		}
		var fills, strokes []model.Path
		for _, b := range pg.Blocks {
			if d, ok := b.(*model.Drawing); ok {
				for _, path := range d.Paths {
					if path.Fill {
						fills = append(fills, path)
					}
					if path.Stroke {
						strokes = append(strokes, path)
					}
				}
			}
		}
		near := func(r, want model.Rect) bool {
			return math.Abs(r.X0-want.X0) < 0.5 && math.Abs(r.Y0-want.Y0) < 0.5 &&
				math.Abs(r.X1-want.X1) < 0.5 && math.Abs(r.Y1-want.Y1) < 0.5
		}
		if len(fills) != 1 || fills[0].FillColor != red || !near(fills[0].BBox, model.Rect{X0: 100, Y0: 120, X1: 150, Y1: 150}) {
			t.Errorf("rotate %d: fills %+v", rot, fills)
		}
		if len(strokes) != 1 || strokes[0].StrokeColor != blue || strokes[0].LineWidth != 2 ||
			!near(strokes[0].BBox, model.Rect{X0: 260, Y0: 160, X1: 340, Y1: 240}) {
			t.Errorf("rotate %d: strokes %+v", rot, strokes)
		}
	}
}

// BenchmarkCanvasInk records a freehand stroke of 10,000 points, the
// largest kind of shape a drawing tool produces.
func BenchmarkCanvasInk(b *testing.B) {
	pts := make([]model.Point, 10000)
	for i := range pts {
		pts[i] = model.Point{X: float64(i) * 0.05, Y: 100 + 20*math.Sin(float64(i)/50)}
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := NewCanvas()
		c.SetStrokeColor(red)
		c.SetLineWidth(1.5)
		c.SetLineCap(RoundCap)
		c.Polyline(pts...)
		c.Stroke()
		if _, err := c.Overlay(); err != nil {
			b.Fatal(err)
		}
	}
}

// TestAppendNum checks the integer-based number writer against general
// float formatting of the same rounded value.
func TestAppendNum(t *testing.T) {
	ref := func(v float64) string {
		v = math.Round(v*1e6) / 1e6
		if v == 0 {
			v = 0
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	vals := []float64{0, math.Copysign(0, -1), 1, -1, 0.1, kappa, 1e-7, -1e-7, 5e-7, -5e-7,
		123456.123456789, 1e9, -1e9, 841.92, 595.32, 1.0 / 255, 2.0 / 3, 1e10, -1e300}
	x := uint64(88172645463325252) // xorshift: reproducible values across magnitudes
	for i := 0; i < 200000; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		v := (float64(x>>11)/(1<<53) - 0.5) * math.Pow(10, float64(int(x%12)-3))
		vals = append(vals, v)
	}
	for _, v := range vals {
		if got, want := string(appendNum(nil, v)), ref(v); got != want {
			t.Fatalf("%v: got %s, want %s", v, got, want)
		}
	}
}
