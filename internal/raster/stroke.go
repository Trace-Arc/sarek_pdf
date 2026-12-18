package raster

import (
	"math"
	"sync"
)

// Cap is the shape of the ends of open lines.
type Cap uint8

const (
	ButtCap Cap = iota
	RoundCap
	SquareCap
)

// Join is the shape of corners.
type Join uint8

const (
	MiterJoin Join = iota
	RoundJoin
	BevelJoin
)

// Stroke is the pen a path is stroked with, in user space.
type Stroke struct {
	Width      float64
	Cap        Cap
	Join       Join
	MiterLimit float64
	Dash       []float64
	DashPhase  float64
	// MinWidth is the narrowest a line is drawn, in device pixels: thinner
	// lines (a zero width asks for the thinnest) are widened to it.
	MinWidth float64
	// Visible, when not empty, is the device area that will be shown:
	// dashes wholly outside it are not made.
	Visible Rect
}

// StrokeOutline appends to out, in device space, the outline of path
// (user space) stroked with s and transformed by m: closed polygons, all
// turning the same way, to be filled with the nonzero rule.
func StrokeOutline(p *Path, s Stroke, m Matrix, out *Path) {
	scale := m.Scale()
	if scale == 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return
	}
	// The width a line shows on the device: with a non-uniform matrix it
	// depends on the direction; the geometric mean of the axes stands for
	// it when the line is too thin.
	devScale := math.Sqrt(math.Abs(m[0]*m[3] - m[1]*m[2]))
	if devScale == 0 {
		devScale = scale
	}
	w := math.Abs(s.Width)
	if w == 0 {
		// A width of 0 asks for the thinnest line the device shows: one
		// pixel (ISO 32000-2 §8.4.3.2).
		w = 1 / devScale
	}
	if w*devScale < s.MinWidth {
		w = s.MinWidth / devScale
	}
	// The stroker's buffers are reused from one path to the next: a page
	// strokes thousands of paths.
	st := strokers.Get().(*stroker)
	*st = stroker{m: m, half: w / 2, s: s, out: out, tol: Tolerance / scale, devHalf: w / 2 * scale,
		pts: st.pts[:0], dev: st.dev[:0], norms: st.norms[:0], poly: st.poly[:0], cur: st.cur[:0]}
	defer func() {
		st.out, st.s.Dash = nil, nil
		if cap(st.poly) <= 1<<16 && cap(st.pts) <= 1<<16 && cap(st.dev) <= 1<<16 && cap(st.cur) <= 1<<16 {
			strokers.Put(st)
		}
	}()
	// polyline's outlines turn clockwise in user space (y up); polygon
	// turns its polygons counter-clockwise in device space.
	st.flip = m[0]*m[3]-m[1]*m[2] > 0
	if st.s.MiterLimit < 1 {
		st.s.MiterLimit = 10
	}
	flattenPath(p, Tolerance/scale, func(a, b Point) {
		if len(st.poly) == 0 {
			st.poly = append(st.poly, a)
		}
		if b != st.poly[len(st.poly)-1] {
			st.poly = append(st.poly, b)
		}
	}, func(start, cur Point, closed bool) {
		poly := st.poly
		if len(poly) == 0 {
			poly = append(poly, start)
		}
		closed = closed && len(poly) > 2
		if closed && poly[len(poly)-1] == poly[0] {
			poly = poly[:len(poly)-1]
		}
		if len(s.Dash) > 0 {
			st.dashed(poly, closed)
		} else {
			st.polyline(poly, closed)
		}
		st.poly = poly[:0]
	})
}

var strokers = sync.Pool{New: func() any { return new(stroker) }}

type stroker struct {
	m       Matrix
	half    float64
	devHalf float64
	tol     float64
	s       Stroke
	out     *Path
	pts     []Point // scratch: an outline in user space
	dev     []Point // scratch: an outline in device space
	norms   []Point
	poly    []Point // scratch: the polyline being stroked
	cur     []Point // scratch: the dash being made
	flip    bool    // the matrix mirrors: outlines are reversed to keep their turn
}

// emit adds the closed outline pts (user space) to the path. Outlines
// built by polyline all turn the same way in user space; flip keeps them
// turning the way polygon turns its polygons once transformed, so that
// overlapping pieces add up under the nonzero rule.
func (st *stroker) emit(pts []Point, reverse bool) {
	if len(pts) < 3 {
		return
	}
	dev := st.dev[:0]
	for _, p := range pts {
		dev = append(dev, st.m.Apply(p))
	}
	st.dev = dev
	if reverse {
		for i, j := 0, len(dev)-1; i < j; i, j = i+1, j-1 {
			dev[i], dev[j] = dev[j], dev[i]
		}
	}
	st.out.MoveTo(dev[0].X, dev[0].Y)
	for _, p := range dev[1:] {
		st.out.LineTo(p.X, p.Y)
	}
	st.out.Close()
}

// polygon adds a closed polygon (user space) to the outline, transformed
// and turned the common way.
func (st *stroker) polygon(pts ...Point) {
	if len(pts) < 3 {
		return
	}
	var area float64
	dev := st.dev[:0]
	for _, p := range pts {
		dev = append(dev, st.m.Apply(p))
	}
	st.dev = dev
	for i := range dev {
		j := (i + 1) % len(dev)
		area += dev[i].X*dev[j].Y - dev[j].X*dev[i].Y
	}
	if area == 0 {
		return
	}
	if area < 0 {
		for i, j := 0, len(dev)-1; i < j; i, j = i+1, j-1 {
			dev[i], dev[j] = dev[j], dev[i]
		}
	}
	st.out.MoveTo(dev[0].X, dev[0].Y)
	for _, p := range dev[1:] {
		st.out.LineTo(p.X, p.Y)
	}
	st.out.Close()
}

// arcSteps returns the number of chords for an arc of angle a of the
// pen's circle.
func (st *stroker) arcSteps(a float64) int {
	n := 8.0
	if st.devHalf > Tolerance {
		n = math.Ceil(math.Pi / math.Acos(1-Tolerance/st.devHalf))
	}
	n = math.Max(8, math.Min(n, 128))
	return max(1, int(math.Ceil(n*math.Abs(a)/(2*math.Pi))))
}

// circle adds a disc of the pen's radius at c.
func (st *stroker) circle(c Point) {
	n := st.arcSteps(2 * math.Pi)
	pts := st.pts[:0]
	for i := 0; i < n; i++ {
		a := 2 * math.Pi * float64(i) / float64(n)
		pts = append(pts, Point{c.X + st.half*math.Cos(a), c.Y + st.half*math.Sin(a)})
	}
	st.pts = pts
	st.polygon(pts...)
}

func normal(a, b Point, h float64) (Point, bool) {
	dx, dy := b.X-a.X, b.Y-a.Y
	l := math.Hypot(dx, dy)
	if l == 0 {
		return Point{}, false
	}
	return Point{-dy / l * h, dx / l * h}, true
}

// roundCap appends a round cap's half circle at c, from c+n around the
// direction d (both of the pen's radius) to c-n, both ends left out.
func (st *stroker) roundCap(pts []Point, c, n, d Point) []Point {
	k := st.arcSteps(math.Pi)
	for i := 1; i < k; i++ {
		t := math.Pi * float64(i) / float64(k)
		cs, sn := math.Cos(t), math.Sin(t)
		pts = append(pts, Point{c.X + n.X*cs + d.X*sn, c.Y + n.Y*cs + d.Y*sn})
	}
	return pts
}

// polyline strokes an open or closed polyline as one outline: the left
// edges forward, the right edges back, each pair of segments joined
// through the vertex between them. The result winds once around every
// segment's rectangle, so the stroke has no seams where pieces overlap;
// the joins on the outer side of turns are added as wedges.
func (st *stroker) polyline(pts []Point, closed bool) {
	if len(pts) == 1 {
		// A dot: drawn by round and square caps only.
		switch st.s.Cap {
		case RoundCap:
			st.circle(pts[0])
		case SquareCap:
			h := st.half
			p := pts[0]
			st.polygon(Point{p.X - h, p.Y - h}, Point{p.X + h, p.Y - h}, Point{p.X + h, p.Y + h}, Point{p.X - h, p.Y + h})
		}
		return
	}
	n := len(pts)
	segs := n - 1
	if closed {
		segs = n
	}
	norms := st.norms[:0]
	for i := 0; i < segs; i++ {
		nv, _ := normal(pts[i], pts[(i+1)%n], st.half)
		norms = append(norms, nv)
	}
	st.norms = norms
	add := func(o []Point, p, v Point, sign float64) []Point {
		return append(o, Point{p.X + sign*v.X, p.Y + sign*v.Y})
	}
	out := st.pts[:0]
	if closed {
		for i := 0; i < segs; i++ {
			a, b := pts[i], pts[(i+1)%n]
			out = append(out, a)
			out = add(out, a, norms[i], 1)
			out = add(out, b, norms[i], 1)
		}
		st.emit(out, st.flip)
		out = out[:0]
		for i := segs - 1; i >= 0; i-- {
			a, b := pts[i], pts[(i+1)%n]
			out = append(out, b)
			out = add(out, b, norms[i], -1)
			out = add(out, a, norms[i], -1)
		}
		st.emit(out, st.flip)
	} else {
		first, last := pts[0], pts[n-1]
		n0, nl := norms[0], norms[segs-1]
		d0, dl := Point{n0.Y, -n0.X}, Point{nl.Y, -nl.X} // along the first and last segments
		if st.s.Cap == SquareCap {
			first = Point{first.X - d0.X, first.Y - d0.Y}
			last = Point{last.X + dl.X, last.Y + dl.Y}
		}
		at := func(i int) Point { // vertex i, square caps applied
			switch i {
			case 0:
				return first
			case n - 1:
				return last
			}
			return pts[i]
		}
		for i := 0; i < segs; i++ {
			if i > 0 {
				out = append(out, pts[i])
			}
			out = add(out, at(i), norms[i], 1)
			out = add(out, at(i+1), norms[i], 1)
		}
		if st.s.Cap == RoundCap {
			out = st.roundCap(out, last, nl, dl)
		}
		for i := segs - 1; i >= 0; i-- {
			out = add(out, at(i+1), norms[i], -1)
			out = add(out, at(i), norms[i], -1)
			if i > 0 {
				out = append(out, pts[i])
			}
		}
		if st.s.Cap == RoundCap {
			out = st.roundCap(out, first, Point{-n0.X, -n0.Y}, Point{-d0.X, -d0.Y})
		}
		st.emit(out, st.flip)
	}
	st.pts = out[:0]
	// Joins at inner vertices, and at every vertex of a closed path.
	for i := 0; i < n; i++ {
		if !closed && (i == 0 || i == n-1) {
			continue
		}
		prev, v, next := pts[(i-1+n)%n], pts[i], pts[(i+1)%n]
		st.join(prev, v, next)
	}
}

// join fills the corner at v between segments prev-v and v-next, on the
// outer side of the turn.
func (st *stroker) join(prev, v, next Point) {
	n1, ok1 := normal(prev, v, st.half)
	n2, ok2 := normal(v, next, st.half)
	if !ok1 || !ok2 {
		return
	}
	cross := (v.X-prev.X)*(next.Y-v.Y) - (v.Y-prev.Y)*(next.X-v.X)
	if math.Abs(cross) < 1e-12*(1+math.Abs(v.X)+math.Abs(v.Y)) {
		if n1.X*n2.X+n1.Y*n2.Y >= 0 {
			return // straight on
		}
		// A U-turn: only a round join adds anything.
		if st.s.Join == RoundJoin {
			pts := st.roundCap(append(st.pts[:0], v, Point{v.X + n1.X, v.Y + n1.Y}), v, n1, Point{n1.Y, -n1.X})
			pts = append(pts, Point{v.X - n1.X, v.Y - n1.Y})
			st.pts = pts
			st.polygon(pts...)
		}
		return
	}
	// The outer side of the turn.
	if cross > 0 {
		n1, n2 = Point{-n1.X, -n1.Y}, Point{-n2.X, -n2.Y}
	}
	o1, o2 := Point{v.X + n1.X, v.Y + n1.Y}, Point{v.X + n2.X, v.Y + n2.Y}
	switch st.s.Join {
	case RoundJoin:
		a1, a2 := math.Atan2(n1.Y, n1.X), math.Atan2(n2.Y, n2.X)
		da := a2 - a1
		for da > math.Pi {
			da -= 2 * math.Pi
		}
		for da < -math.Pi {
			da += 2 * math.Pi
		}
		k := st.arcSteps(da)
		pts := append(st.pts[:0], v, o1)
		for i := 1; i < k; i++ {
			t := a1 + da*float64(i)/float64(k)
			pts = append(pts, Point{v.X + st.half*math.Cos(t), v.Y + st.half*math.Sin(t)})
		}
		pts = append(pts, o2)
		st.pts = pts
		st.polygon(pts...)
	case BevelJoin:
		st.polygon(v, o1, o2)
	default:
		// The miter tip: where the two outer edges meet.
		cosT := (n1.X*n2.X + n1.Y*n2.Y) / (st.half * st.half)
		ratio := math.Sqrt(2 / math.Max(1e-12, 1+cosT)) // 1/sin(θ/2)
		if ratio > st.s.MiterLimit {
			st.polygon(v, o1, o2)
			return
		}
		mid := Point{(n1.X + n2.X) / 2, (n1.Y + n2.Y) / 2}
		ml := math.Hypot(mid.X, mid.Y)
		if ml == 0 {
			st.polygon(v, o1, o2)
			return
		}
		tipLen := st.half * ratio
		tip := Point{v.X + mid.X/ml*tipLen, v.Y + mid.Y/ml*tipLen}
		st.polygon(v, o1, tip, o2)
	}
}

// visible returns the part [t0, t1] of segment a-b (user space) that
// lies within the visible area, widened by the pen; t0 >= t1 when none.
func (st *stroker) visible(a, b Point) (float64, float64) {
	v := st.s.Visible
	if v.Empty() {
		return 0, 1
	}
	pad := st.devHalf*math.Max(1, st.s.MiterLimit) + 2
	x0, y0 := float64(v.X0)-pad, float64(v.Y0)-pad
	x1, y1 := float64(v.X1)+pad, float64(v.Y1)+pad
	p, q := st.m.Apply(a), st.m.Apply(b)
	t0, t1 := 0.0, 1.0
	dx, dy := q.X-p.X, q.Y-p.Y
	for _, c := range [4][2]float64{{-dx, p.X - x0}, {dx, x1 - p.X}, {-dy, p.Y - y0}, {dy, y1 - p.Y}} {
		if c[0] == 0 {
			if c[1] < 0 {
				return 1, 0
			}
			continue
		}
		r := c[1] / c[0]
		if c[0] < 0 {
			t0 = math.Max(t0, r)
		} else {
			t1 = math.Min(t1, r)
		}
	}
	return t0, t1
}

// dashed strokes the dashes of a polyline.
func (st *stroker) dashed(pts []Point, closed bool) {
	dash := st.s.Dash
	var total float64
	for _, d := range dash {
		total += math.Abs(d)
	}
	if total <= 0 {
		st.polyline(pts, closed)
		return
	}
	if closed {
		pts = append(pts, pts[0])
	}
	// Where in the pattern the path starts.
	phase := math.Mod(st.s.DashPhase, total)
	if phase < 0 {
		phase += total
	}
	i, on := 0, true
	for phase >= math.Abs(dash[i%len(dash)]) {
		phase -= math.Abs(dash[i%len(dash)])
		i++
		on = !on
	}
	left := math.Abs(dash[i%len(dash)]) - phase
	// Too many dashes for the device to show (a pattern far finer than a
	// pixel) would only cost time: draw the line solid.
	if total*st.m.Scale() < 0.5 {
		st.polyline(pts, false)
		return
	}
	// Without a visible area to skip to, a pattern repeated past what
	// any page shows is drawn solid too.
	if st.s.Visible.Empty() {
		var length float64
		for k := 0; k+1 < len(pts); k++ {
			length += math.Hypot(pts[k+1].X-pts[k].X, pts[k+1].Y-pts[k].Y)
		}
		if length/total > 1<<20 {
			st.polyline(pts, false)
			return
		}
	}
	// Advancing through the pattern by whole double cycles changes
	// nothing, whatever the number of dashes; it skips the parts of
	// segments outside the visible area without making their dashes.
	cycle := 2 * total
	cur := st.cur[:0]
	defer func() { st.cur = cur[:0] }()
	if on {
		cur = append(cur, pts[0])
	}
	flush := func() {
		if on && len(cur) > 1 {
			st.polyline(cur, false)
		}
		cur = cur[:0]
	}
	for k := 0; k+1 < len(pts); k++ {
		a, b := pts[k], pts[k+1]
		segLen := math.Hypot(b.X-a.X, b.Y-a.Y)
		t0, t1 := st.visible(a, b)
		pos := 0.0
		at := func(d float64) Point {
			t := d / segLen
			return Point{a.X + (b.X-a.X)*t, a.Y + (b.Y-a.Y)*t}
		}
		// step walks the pattern to distance end along the segment.
		step := func(end float64) {
			for end-pos > left {
				if pos+left == pos {
					// Far along a huge line a dash no longer moves the
					// position: what is left is too far out to be seen.
					pos, left = end, math.Abs(dash[i%len(dash)])
					return
				}
				pos += left
				p := at(pos)
				if on {
					cur = append(cur, p)
					st.polyline(cur, false)
					cur = cur[:0]
				} else {
					cur = append(cur[:0], p)
				}
				on = !on
				i++
				left = math.Abs(dash[i%len(dash)])
			}
			left -= end - pos
			pos = end
		}
		// skip jumps to distance end without drawing.
		skip := func(end float64) {
			// The dash in progress is drawn to here; what follows is not
			// seen.
			flush()
			if on {
				cur = append(cur, at(pos))
			}
			if end-pos > left+cycle {
				n := math.Floor((end - pos - left) / cycle)
				pos += n * cycle
				if on {
					cur = append(cur[:0], at(pos))
				}
			}
			step(end)
			if on {
				cur = append(cur[:0], at(end))
			}
		}
		if t0 >= t1 {
			skip(segLen)
			continue
		}
		if t0 > 0 {
			skip(t0 * segLen)
		}
		step(t1 * segLen)
		if t1 < 1 {
			skip(segLen)
			continue
		}
		if on {
			cur = append(cur, b)
		}
	}
	if on && len(cur) > 1 {
		st.polyline(cur, false)
	}
}
