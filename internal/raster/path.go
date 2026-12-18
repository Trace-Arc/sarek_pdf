// Package raster paints vector paths and images into an RGB page image:
// anti-aliased filling with the nonzero and even-odd rules, stroking with
// joins, caps and dashes, clipping and constant opacity. It knows nothing
// of PDF; internal/render drives it.
//
// Coordinates are device pixels, y down, with pixel (x, y) covering the
// unit square from (x, y) to (x+1, y+1).
package raster

import "math"

// Point is a position in device (or user) space.
type Point struct{ X, Y float64 }

// Matrix is an affine transformation [a b c d e f]: x' = a·x + c·y + e,
// y' = b·x + d·y + f.
type Matrix [6]float64

// Identity is the identity transformation.
var Identity = Matrix{1, 0, 0, 1, 0, 0}

// Apply transforms p.
func (m Matrix) Apply(p Point) Point {
	return Point{m[0]*p.X + m[2]*p.Y + m[4], m[1]*p.X + m[3]*p.Y + m[5]}
}

// Mul returns the transformation m followed by n.
func (m Matrix) Mul(n Matrix) Matrix {
	return Matrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

// Invert returns the inverse of m and whether it has one.
func (m Matrix) Invert() (Matrix, bool) {
	det := m[0]*m[3] - m[1]*m[2]
	if det == 0 || math.IsNaN(det) || math.IsInf(det, 0) {
		return Matrix{}, false
	}
	return Matrix{
		m[3] / det, -m[1] / det, -m[2] / det, m[0] / det,
		(m[2]*m[5] - m[3]*m[4]) / det, (m[1]*m[4] - m[0]*m[5]) / det,
	}, true
}

// Scale returns how much m enlarges lengths at most (its largest singular
// value), for choosing flattening tolerances and minimum line widths.
func (m Matrix) Scale() float64 {
	a, b, c, d := m[0], m[1], m[2], m[3]
	s1 := a*a + b*b + c*c + d*d
	s2 := math.Sqrt(math.Max(0, (a*a+b*b-c*c-d*d)*(a*a+b*b-c*c-d*d)+4*(a*c+b*d)*(a*c+b*d)))
	return math.Sqrt((s1 + s2) / 2)
}

// Op is a path construction operation.
type Op uint8

const (
	MoveTo Op = iota
	LineTo
	CubeTo // two control points, then the end point
	Close
)

// Path is a sequence of subpaths. Points holds the coordinates of each
// operation in order: one for MoveTo and LineTo, three for CubeTo, none
// for Close.
type Path struct {
	Ops    []Op
	Points []Point
}

// Reset empties p, keeping its storage.
func (p *Path) Reset() { p.Ops, p.Points = p.Ops[:0], p.Points[:0] }

// MoveTo starts a subpath.
func (p *Path) MoveTo(x, y float64) {
	p.Ops = append(p.Ops, MoveTo)
	p.Points = append(p.Points, Point{x, y})
}

// LineTo adds a straight segment.
func (p *Path) LineTo(x, y float64) {
	p.Ops = append(p.Ops, LineTo)
	p.Points = append(p.Points, Point{x, y})
}

// CubeTo adds a cubic Bézier curve.
func (p *Path) CubeTo(x1, y1, x2, y2, x, y float64) {
	p.Ops = append(p.Ops, CubeTo)
	p.Points = append(p.Points, Point{x1, y1}, Point{x2, y2}, Point{x, y})
}

// QuadTo adds a quadratic Bézier curve, as the equivalent cubic.
func (p *Path) QuadTo(cx, cy, x, y float64) {
	n := len(p.Points)
	if n == 0 {
		p.MoveTo(cx, cy)
		n = 1
	}
	s := p.Points[n-1]
	p.CubeTo(s.X+2.0/3*(cx-s.X), s.Y+2.0/3*(cy-s.Y), x+2.0/3*(cx-x), y+2.0/3*(cy-y), x, y)
}

// Close closes the current subpath.
func (p *Path) Close() { p.Ops = append(p.Ops, Close) }

// Empty reports whether p has no segments.
func (p *Path) Empty() bool { return len(p.Ops) == 0 }

// Transform applies m to every point of p.
func (p *Path) Transform(m Matrix) {
	for i, q := range p.Points {
		p.Points[i] = m.Apply(q)
	}
}

// AppendTransformed appends q transformed by m to p.
func (p *Path) AppendTransformed(q *Path, m Matrix) {
	p.Ops = append(p.Ops, q.Ops...)
	for _, pt := range q.Points {
		p.Points = append(p.Points, m.Apply(pt))
	}
}

// Bounds returns the bounding box of p's points (control points
// included, so it may be a little larger than the path).
func (p *Path) Bounds() (min, max Point) {
	min = Point{math.Inf(1), math.Inf(1)}
	max = Point{math.Inf(-1), math.Inf(-1)}
	for _, q := range p.Points {
		min.X, min.Y = math.Min(min.X, q.X), math.Min(min.Y, q.Y)
		max.X, max.Y = math.Max(max.X, q.X), math.Max(max.Y, q.Y)
	}
	return min, max
}

// flatten walks p as polylines, calling line for every straight segment
// of each subpath and end at the end of each subpath (closed says
// whether it was closed). Curves are subdivided until they deviate less
// than tol from their chords.
type flattener struct {
	tol2  float64
	line  func(a, b Point)
	start Point
	cur   Point
	open  bool
}

func flattenPath(p *Path, tol float64, line func(a, b Point), end func(start, cur Point, closed bool)) {
	f := flattener{tol2: tol * tol, line: line}
	k := 0
	finish := func(closed bool) {
		if f.open {
			if closed && f.cur != f.start {
				line(f.cur, f.start)
				f.cur = f.start
			}
			end(f.start, f.cur, closed)
		}
		f.open = false
	}
	for _, op := range p.Ops {
		switch op {
		case MoveTo:
			finish(false)
			f.start, f.cur, f.open = p.Points[k], p.Points[k], true
			k++
		case LineTo:
			if !f.open {
				f.start, f.open = f.cur, true
			}
			line(f.cur, p.Points[k])
			f.cur = p.Points[k]
			k++
		case CubeTo:
			if !f.open {
				f.start, f.open = f.cur, true
			}
			f.cubic(f.cur, p.Points[k], p.Points[k+1], p.Points[k+2], 0)
			f.cur = p.Points[k+2]
			k += 3
		case Close:
			finish(true)
			f.cur = f.start
		}
	}
	finish(false)
}

// cubic flattens a Bézier curve by recursive subdivision, until its
// control points lie within the tolerance of the chord.
func (f *flattener) cubic(p0, p1, p2, p3 Point, depth int) {
	if depth > 16 || (distSeg2(p1, p0, p3) <= f.tol2 && distSeg2(p2, p0, p3) <= f.tol2) {
		f.line(p0, p3)
		return
	}
	m := func(a, b Point) Point { return Point{(a.X + b.X) / 2, (a.Y + b.Y) / 2} }
	p01, p12, p23 := m(p0, p1), m(p1, p2), m(p2, p3)
	p012, p123 := m(p01, p12), m(p12, p23)
	mid := m(p012, p123)
	f.cubic(p0, p01, p012, mid, depth+1)
	f.cubic(mid, p123, p23, p3, depth+1)
}

// distSeg2 is the squared distance of p from the segment a-b.
func distSeg2(p, a, b Point) float64 {
	dx, dy := b.X-a.X, b.Y-a.Y
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, ((p.X-a.X)*dx+(p.Y-a.Y)*dy)/l2))
	}
	ex, ey := a.X+t*dx-p.X, a.Y+t*dy-p.Y
	return ex*ex + ey*ey
}
