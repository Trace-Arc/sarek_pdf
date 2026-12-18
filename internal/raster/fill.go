package raster

import (
	"math"
	"sort"
)

// FillRule decides which areas a path encloses.
type FillRule uint8

const (
	NonZero FillRule = iota
	EvenOdd
)

// cell is the contribution of a path's edges to one pixel of a row:
// cover is the signed height of the edges crossing the pixel (it carries
// on to every pixel to the right), area the part of that which covers the
// pixel itself.
type cell struct {
	x           int32
	cover, area float32
}

// Rasterizer turns paths into anti-aliased coverage, row by row. The
// coverage of a pixel is exact for straight edges: the signed area of the
// pixel the path covers. Rows keep only the cells edges cross, so a page-
// sized shape costs as little as its outline. A Rasterizer is reused from
// path to path; it is not safe for concurrent use.
type Rasterizer struct {
	rows     [][]cell
	clip     Rect
	cx0, cx1 float64
	minRow   int // the rows edges crossed: [minRow, maxRow]
	maxRow   int
}

// Rect is a pixel rectangle [X0, X1) x [Y0, Y1).
type Rect struct{ X0, Y0, X1, Y1 int }

// Empty reports whether r contains no pixel.
func (r Rect) Empty() bool { return r.X0 >= r.X1 || r.Y0 >= r.Y1 }

// Intersect returns the pixels in both r and s.
func (r Rect) Intersect(s Rect) Rect {
	return Rect{max(r.X0, s.X0), max(r.Y0, s.Y0), min(r.X1, s.X1), min(r.Y1, s.Y1)}
}

// Tolerance is how far, in pixels, flattened curves may stray from the
// true curve.
const Tolerance = 0.1

// begin prepares for a path within clip.
func (r *Rasterizer) begin(clip Rect) {
	r.clip = clip
	r.cx0, r.cx1 = float64(clip.X0)-0.5, float64(clip.X1)+0.5
	if n := clip.Y1 - clip.Y0; len(r.rows) < n {
		r.rows = append(r.rows, make([][]cell, n-len(r.rows))...)
	}
	r.minRow, r.maxRow = math.MaxInt, -1
}

// line adds a straight edge from a to b.
func (r *Rasterizer) line(a, b Point) {
	if a.Y == b.Y || math.IsNaN(a.X+a.Y+b.X+b.Y) {
		return
	}
	dir := float32(1)
	if a.Y > b.Y {
		a, b, dir = b, a, -1
	}
	top, bot := float64(r.clip.Y0), float64(r.clip.Y1)
	if b.Y <= top || a.Y >= bot {
		return
	}
	// Clip vertically; clamp horizontally (edges beyond the left side
	// still cover every pixel to their right).
	if a.Y < top {
		a.X += (b.X - a.X) * (top - a.Y) / (b.Y - a.Y)
		a.Y = top
	}
	if b.Y > bot {
		b.X = a.X + (b.X-a.X)*(bot-a.Y)/(b.Y-a.Y)
		b.Y = bot
	}
	if math.IsNaN(a.X+b.X) || math.IsInf(a.Y, 0) || math.IsInf(b.Y, 0) {
		return // clipping an edge with an infinite end
	}
	a.X = math.Max(r.cx0, math.Min(r.cx1, a.X))
	b.X = math.Max(r.cx0, math.Min(r.cx1, b.X))
	dxdy := (b.X - a.X) / (b.Y - a.Y)
	y := a.Y
	x := a.X
	for row := int(math.Floor(a.Y)); float64(row) < b.Y; row++ {
		yEnd := math.Min(b.Y, float64(row+1))
		xEnd := a.X + (yEnd-a.Y)*dxdy
		r.rowPiece(row, x, xEnd, float32(yEnd-y)*dir)
		x, y = xEnd, yEnd
	}
}

// rowPiece adds the part of an edge within one row, from x0 to x1,
// covering dy of the row's height (signed by direction).
func (r *Rasterizer) rowPiece(row int, x0, x1 float64, dy float32) {
	if dy == 0 || math.IsNaN(x0+x1) {
		return
	}
	idx := row - r.clip.Y0
	if idx < 0 || idx >= len(r.rows) {
		return
	}
	r.minRow, r.maxRow = min(r.minRow, idx), max(r.maxRow, idx)
	c0, c1 := math.Floor(x0), math.Floor(x1)
	if c0 == c1 || x0 == x1 {
		mid := (x0+x1)/2 - c0
		r.add(idx, int32(c0), dy, dy*float32(1-mid))
		return
	}
	// The edge crosses columns: share dy among them by horizontal extent.
	step := 1.0
	if x1 < x0 {
		step = -1
	}
	total := math.Abs(x1 - x0)
	xs := x0
	for c := c0; ; c += step {
		var xe float64
		if step > 0 {
			xe = math.Min(x1, c+1)
		} else {
			xe = math.Max(x1, c)
		}
		part := dy * float32(math.Abs(xe-xs)/total)
		mid := (xs+xe)/2 - c
		r.add(idx, int32(c), part, part*float32(1-mid))
		xs = xe
		if c == c1 {
			break
		}
	}
}

func (r *Rasterizer) add(idx int, x int32, cover, area float32) {
	cs := r.rows[idx]
	if n := len(cs); n > 0 && cs[n-1].x == x {
		cs[n-1].cover += cover
		cs[n-1].area += area
		return
	}
	r.rows[idx] = append(cs, cell{x, cover, area})
}

// Span is a run of pixels of one row with one coverage (0..255).
type Span struct {
	Y, X0, X1 int
	Cov       uint8
}

// sweep turns the accumulated cells into coverage spans within the clip
// rectangle and resets the rows. emit receives runs of constant coverage
// in increasing x; uncovered runs are skipped.
func (r *Rasterizer) sweep(rule FillRule, emit func(y, x0, x1 int, cov uint8)) {
	if r.maxRow < 0 {
		return
	}
	cov := func(v float32) uint8 {
		if v < 0 {
			v = -v
		}
		if rule == EvenOdd {
			v = float32(math.Mod(float64(v), 2))
			if v > 1 {
				v = 2 - v
			}
		} else if v > 1 {
			v = 1
		}
		return uint8(v*255 + 0.5)
	}
	x0, x1 := int32(r.clip.X0), int32(r.clip.X1)
	for idx := r.minRow; idx <= r.maxRow; idx++ {
		cs := r.rows[idx]
		if len(cs) == 0 {
			continue
		}
		if len(cs) > 1 {
			if len(cs) < 24 {
				for i := 1; i < len(cs); i++ {
					for j := i; j > 0 && cs[j].x < cs[j-1].x; j-- {
						cs[j], cs[j-1] = cs[j-1], cs[j]
					}
				}
			} else {
				sort.Slice(cs, func(i, j int) bool { return cs[i].x < cs[j].x })
			}
		}
		y := idx + r.clip.Y0
		var acc float32
		for i := 0; i < len(cs); {
			x := cs[i].x
			var c, a float32
			for i < len(cs) && cs[i].x == x {
				c += cs[i].cover
				a += cs[i].area
				i++
			}
			if x >= x0 && x < x1 {
				if v := cov(acc + a); v > 0 {
					emit(y, int(x), int(x)+1, v)
				}
			}
			acc += c
			next := x1
			if i < len(cs) {
				next = min(cs[i].x, x1)
			}
			if s := max(x+1, x0); s < next {
				if v := cov(acc); v > 0 {
					emit(y, int(s), int(next), v)
				}
			}
		}
		r.rows[idx] = cs[:0]
	}
	r.minRow, r.maxRow = math.MaxInt, -1
}

// Fill rasterizes path (device space) with rule within clip, calling emit
// with its coverage.
func (r *Rasterizer) Fill(p *Path, rule FillRule, clip Rect, emit func(y, x0, x1 int, cov uint8)) {
	if clip.Empty() || p.Empty() {
		return
	}
	lo, hi := p.Bounds()
	if hi.X < float64(clip.X0) || lo.X > float64(clip.X1) || hi.Y < float64(clip.Y0) || lo.Y > float64(clip.Y1) {
		return
	}
	// Only the rows the path reaches.
	c := clip
	c.Y0 = max(c.Y0, int(math.Floor(lo.Y)))
	c.Y1 = min(c.Y1, int(math.Ceil(hi.Y))+1)
	if c.Empty() {
		return
	}
	r.begin(c)
	flattenPath(p, Tolerance, r.line, func(start, cur Point, closed bool) {
		if !closed {
			r.line(cur, start) // fills close open subpaths
		}
	})
	r.sweep(rule, emit)
}
