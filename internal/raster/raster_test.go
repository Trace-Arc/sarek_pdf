package raster

import (
	"bytes"
	"image/color"
	"image/png"
	"math"
	"testing"
)

var white = color.RGBA{255, 255, 255, 255}

// ink is how much of the canvas is painted black, in pixels.
func ink(c *Canvas) float64 {
	var s float64
	for i := 0; i < len(c.Pix); i += 3 {
		s += float64(255-c.Pix[i]) / 255
	}
	return s
}

func disc(cx, cy, r float64) *Path {
	var p Path
	const k = 0.5522847498
	p.MoveTo(cx+r, cy)
	p.CubeTo(cx+r, cy+k*r, cx+k*r, cy+r, cx, cy+r)
	p.CubeTo(cx-k*r, cy+r, cx-r, cy+k*r, cx-r, cy)
	p.CubeTo(cx-r, cy-k*r, cx-k*r, cy-r, cx, cy-r)
	p.CubeTo(cx+k*r, cy-r, cx+r, cy-k*r, cx+r, cy)
	p.Close()
	return &p
}

func TestFillAreaIsExact(t *testing.T) {
	var r Rasterizer
	c := NewCanvas(100, 100, white)
	c.Fill(&r, disc(50.3, 49.7, 30), NonZero, Clip{Rect: c.Bounds()}, Paint{Alpha: 1})
	if got, want := ink(c), math.Pi*900; math.Abs(got-want)/want > 0.003 {
		t.Fatalf("disc covers %.1f px, want %.1f", got, want)
	}
	// A square on half pixels: exact partial coverage at its edges.
	c = NewCanvas(20, 20, white)
	var sq Path
	sq.MoveTo(2.5, 2.5)
	sq.LineTo(12.5, 2.5)
	sq.LineTo(12.5, 12.5)
	sq.LineTo(2.5, 12.5)
	sq.Close()
	c.Fill(&r, &sq, NonZero, Clip{Rect: c.Bounds()}, Paint{Alpha: 1})
	if got := ink(c); math.Abs(got-100) > 0.1 {
		t.Fatalf("square covers %.2f px, want 100", got)
	}
	if v := c.Pix[3*(2*20+2)]; v < 190 || v > 193 { // a corner pixel, a quarter covered
		t.Fatalf("corner pixel %d, want about 191", v)
	}
}

func TestEvenOddAndNonZero(t *testing.T) {
	var r Rasterizer
	both := func(rule FillRule) float64 {
		c := NewCanvas(100, 100, white)
		p := disc(50, 50, 40)
		q := disc(50, 50, 20) // same direction: a hole only for even-odd
		p.Ops = append(p.Ops, q.Ops...)
		p.Points = append(p.Points, q.Points...)
		c.Fill(&r, p, rule, Clip{Rect: c.Bounds()}, Paint{Alpha: 1})
		return ink(c)
	}
	if nz, eo := both(NonZero), both(EvenOdd); math.Abs(nz-math.Pi*1600) > 10 || math.Abs(eo-math.Pi*1200) > 10 {
		t.Fatalf("nonzero %.0f, even-odd %.0f", nz, eo)
	}
}

func TestStrokeWidthsCapsAndDashes(t *testing.T) {
	var r Rasterizer
	stroke := func(s Stroke, m Matrix, pts ...Point) float64 {
		c := NewCanvas(200, 100, white)
		var p Path
		p.MoveTo(pts[0].X, pts[0].Y)
		for _, q := range pts[1:] {
			p.LineTo(q.X, q.Y)
		}
		var out Path
		StrokeOutline(&p, s, m, &out)
		c.Fill(&r, &out, NonZero, Clip{Rect: c.Bounds()}, Paint{Alpha: 1})
		return ink(c)
	}
	line := []Point{{20, 50}, {180, 50}}
	if got := stroke(Stroke{Width: 4}, Identity, line...); math.Abs(got-640) > 1 {
		t.Fatalf("butt line %.1f, want 640", got)
	}
	if got := stroke(Stroke{Width: 4, Cap: SquareCap}, Identity, line...); math.Abs(got-656) > 1 {
		t.Fatalf("square-capped line %.1f, want 656", got)
	}
	if got := stroke(Stroke{Width: 4, Cap: RoundCap}, Identity, line...); math.Abs(got-(640+4*math.Pi)) > 1.5 {
		t.Fatalf("round-capped line %.1f", got)
	}
	// Scaled by 2: twice as wide and long.
	half := []Point{{10, 25}, {90, 25}}
	if got := stroke(Stroke{Width: 4}, Matrix{2, 0, 0, 2, 0, 0}, half...); math.Abs(got-1280) > 2 {
		t.Fatalf("scaled line %.1f, want 1280", got)
	}
	// Hairlines take the minimum width.
	if got := stroke(Stroke{Width: 0, MinWidth: 1.5}, Identity, line...); math.Abs(got-240) > 1 {
		t.Fatalf("hairline %.1f, want 240", got)
	}
	// Half on, half off.
	if got := stroke(Stroke{Width: 4, Dash: []float64{10, 10}}, Identity, line...); math.Abs(got-320) > 2 {
		t.Fatalf("dashed line %.1f, want 320", got)
	}
	// A right-angle corner with miter join: the two segments overlap in a
	// 2x2 square, and the join fills the outer 2x2 corner.
	corner := []Point{{20, 80}, {100, 80}, {100, 20}}
	if got := stroke(Stroke{Width: 4}, Identity, corner...); math.Abs(got-(80*4+60*4-4+4)) > 1 {
		t.Fatalf("mitred corner %.1f", got)
	}
}

func TestClipAndOpacity(t *testing.T) {
	var r Rasterizer
	c := NewCanvas(100, 100, white)
	clip := ClipMask(&r, disc(50, 50, 20), NonZero, Clip{Rect: c.Bounds()})
	var all Path
	all.MoveTo(0, 0)
	all.LineTo(100, 0)
	all.LineTo(100, 100)
	all.LineTo(0, 100)
	all.Close()
	c.Fill(&r, &all, NonZero, clip, Paint{Alpha: 0.5})
	if got, want := ink(c), math.Pi*400*0.5; math.Abs(got-want)/want > 0.01 {
		t.Fatalf("clipped half-opaque fill %.1f, want %.1f", got, want)
	}
	// A rectangle on whole pixels clips without a mask.
	var rect Path
	rect.MoveTo(10, 10)
	rect.LineTo(30, 10)
	rect.LineTo(30, 40)
	rect.LineTo(10, 40)
	rect.Close()
	if cl := ClipMask(&r, &rect, NonZero, Clip{Rect: c.Bounds()}); cl.Mask != nil || cl.Rect != (Rect{10, 10, 30, 40}) {
		t.Fatalf("rectangle clip %+v", cl)
	}
}

func TestWritePNG(t *testing.T) {
	var r Rasterizer
	c := NewCanvas(64, 32, white)
	c.Fill(&r, disc(32, 16, 10), NonZero, Clip{Rect: c.Bounds()}, Paint{R: 200, Alpha: 1})
	var b bytes.Buffer
	if err := c.WritePNG(&b); err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(&b)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]int{{32, 16}, {0, 0}, {40, 10}} {
		r1, g1, b1, _ := img.At(p[0], p[1]).RGBA()
		want := c.At(p[0], p[1]).(color.RGBA)
		if uint8(r1>>8) != want.R || uint8(g1>>8) != want.G || uint8(b1>>8) != want.B {
			t.Fatalf("pixel %v differs after PNG", p)
		}
	}
}

// TestStrokeMatchesDistance strokes random polylines, open and closed,
// with round caps and joins, and checks every pixel against the distance
// from its centre to the polyline: well inside the pen must be fully
// covered and well outside empty, whatever the turns.
func TestStrokeMatchesDistance(t *testing.T) {
	rnd := uint64(12345)
	next := func() float64 {
		rnd ^= rnd << 13
		rnd ^= rnd >> 7
		rnd ^= rnd << 17
		return float64(rnd%10000) / 10000
	}
	for iter := 0; iter < 400; iter++ {
		closed := iter%2 == 1
		var p Path
		var pts []Point
		k := 2 + int(next()*6)
		for i := 0; i < k; i++ {
			pt := Point{10 + next()*80, 10 + next()*80}
			pts = append(pts, pt)
			if i == 0 {
				p.MoveTo(pt.X, pt.Y)
			} else {
				p.LineTo(pt.X, pt.Y)
			}
		}
		if closed {
			p.Close()
		}
		w := 2 + next()*14
		m := Identity
		if iter%3 == 0 {
			m = Matrix{1, 0, 0, -1, 0, 100} // a mirroring matrix, as pages have
		}
		var out Path
		StrokeOutline(&p, Stroke{Width: w, Cap: RoundCap, Join: RoundJoin}, m, &out)
		c := NewCanvas(100, 100, white)
		var r Rasterizer
		c.Fill(&r, &out, NonZero, Clip{Rect: c.Bounds()}, Paint{Alpha: 1})
		segs := pts
		if closed {
			segs = append(append([]Point(nil), pts...), pts[0])
		}
		bad := 0
		for y := 0; y < 100; y++ {
			for x := 0; x < 100; x++ {
				q := m.Apply(Point{float64(x) + 0.5, float64(y) + 0.5}) // m is its own inverse
				d := math.Inf(1)
				for i := 0; i+1 < len(segs); i++ {
					d = math.Min(d, math.Sqrt(distSeg2(q, segs[i], segs[i+1])))
				}
				g := c.Pix[3*(y*100+x)]
				switch {
				case d < w/2-1 && g != 0, d > w/2+1 && g != 255:
					if bad < 5 {
						t.Logf("pixel %d,%d distance %.2f grey %d; points %v", x, y, d, g, pts)
					}
					bad++
				}
			}
		}
		if bad > 0 {
			t.Fatalf("polyline %d (closed %v, width %.1f): %d pixels wrong", iter, closed, w, bad)
		}
	}
}

// TestDashesOutsideVisibleArea checks that dashes are the same whether
// or not the parts of a line outside the visible area are skipped, and
// that a dashed line far longer than the page costs nothing.
func TestDashesOutsideVisibleArea(t *testing.T) {
	var p Path
	p.MoveTo(-500.3, 20)
	p.LineTo(300, 20)
	p.LineTo(300, -400)
	p.LineTo(50, 80)
	draw := func(vis Rect) []byte {
		var out Path
		StrokeOutline(&p, Stroke{Width: 3, Cap: RoundCap, Dash: []float64{7, 3, 1, 3}, DashPhase: 2, Visible: vis}, Identity, &out)
		c := NewCanvas(100, 100, white)
		var r Rasterizer
		c.Fill(&r, &out, NonZero, Clip{Rect: c.Bounds()}, Paint{Alpha: 1})
		return c.Pix
	}
	all, some := draw(Rect{}), draw(Rect{0, 0, 100, 100})
	if !bytes.Equal(all, some) {
		t.Error("skipping invisible dashes changed the visible ones")
	}
	var huge Path
	huge.MoveTo(0, 50)
	huge.LineTo(7e8, 50)
	var out Path
	StrokeOutline(&huge, Stroke{Width: 1, Dash: []float64{3}, Visible: Rect{0, 0, 100, 100}}, Identity, &out)
	if n := len(out.Ops); n > 1000 {
		t.Errorf("a line 7e8 long made %d path operations", n)
	}
}

// TestDashesWithoutVisibleArea: a dashed line far longer than any page,
// with no visible area to skip to, still finishes.
func TestDashesWithoutVisibleArea(t *testing.T) {
	var p Path
	p.MoveTo(0, 0)
	p.LineTo(1e17, 0)
	var out Path
	StrokeOutline(&p, Stroke{Width: 1, Dash: []float64{1}}, Matrix{1, 0, 0, 1, 0, 0}, &out)
	if len(out.Points) == 0 {
		t.Fatal("nothing stroked")
	}
}

// TestFillHugeCoordinates: edges whose ends overflow do not stall the
// scan.
func TestFillHugeCoordinates(t *testing.T) {
	var p Path
	p.MoveTo(1, 0)
	p.LineTo(math.Inf(1), 2e125)
	p.LineTo(2e186, math.Inf(1))
	p.Close()
	var r Rasterizer
	r.Fill(&p, NonZero, Rect{0, 0, 100, 100}, func(y, x0, x1 int, cov uint8) {})
}
