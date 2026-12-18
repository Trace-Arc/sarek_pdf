package render

import (
	"math"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/raster"
)

// Shadings (ISO 32000-2 §8.7.4.5) and patterns (§8.7.3).

// maxTiles bounds the tiles of one tiling pattern fill.
const maxTiles = 100_000

// shade paints a shading over the current clip (the sh operator).
func (rd *renderer) shade(o pdf.Object, res pdf.Dict) {
	clip := rd.gs.clip
	rd.paintShading(o, res, rd.gs.ctm, clip, rd.gs.fillAlpha, false)
}

// rectPath returns a device path covering rectangle rc.
func rectPath(rc raster.Rect) *raster.Path {
	var p raster.Path
	x0, y0, x1, y1 := float64(rc.X0), float64(rc.Y0), float64(rc.X1), float64(rc.Y1)
	p.MoveTo(x0, y0)
	p.LineTo(x1, y0)
	p.LineTo(x1, y1)
	p.LineTo(x0, y1)
	p.Close()
	return &p
}

// paintShading paints shading o, whose space maps to the device by m,
// within clip. background paints the shading's Background colour first
// (pattern fills only).
func (rd *renderer) paintShading(o pdf.Object, res pdf.Dict, m raster.Matrix, clip raster.Clip, alpha float64, background bool) {
	r := rd.r
	var d pdf.Dict
	var data []byte
	switch v := r.Resolve(o).(type) {
	case pdf.Dict:
		d = v
	case *pdf.Stream:
		d = v.Dict
		if dec, err := r.DecodeStream(v); err == nil || len(dec.Data) > 0 {
			data = dec.Data
		}
	default:
		return
	}
	cs := rd.colorSpaceOf(d["ColorSpace"], res, 0)
	if cs.pattern {
		return
	}
	area := clip.Rect.Intersect(rd.canvas.Bounds())
	if clip.Mask != nil {
		area = area.Intersect(clip.Mask.R)
	}
	if area.Empty() {
		return
	}
	if bb := r.Numbers(d["BBox"]); len(bb) == 4 {
		var p raster.Path
		p.MoveTo(bb[0], bb[1])
		p.LineTo(bb[2], bb[1])
		p.LineTo(bb[2], bb[3])
		p.LineTo(bb[0], bb[3])
		p.Close()
		p.Transform(m)
		clip = raster.ClipMask(&rd.rast, &p, raster.NonZero, clip)
	}
	if background {
		if bg := r.Numbers(d["Background"]); len(bg) >= cs.n {
			cr, cg, cb := cs.rgb(bg)
			rd.canvas.Fill(&rd.rast, rectPath(area), raster.NonZero, clip, raster.Paint{R: cr, G: cg, B: cb, Alpha: alpha})
		}
	}
	fn := rd.functionOf(d["Function"], 0)
	inv, ok := m.Invert()
	if !ok {
		return
	}
	color := func(c []float64) (uint8, uint8, uint8) {
		if fn != nil {
			c = fn.eval(c, cs.n)
		}
		return cs.rgb(c)
	}
	typ := r.Int(d["ShadingType"], 0)
	switch typ {
	case 1:
		dom := r.Numbers(d["Domain"])
		if len(dom) != 4 {
			dom = []float64{0, 1, 0, 1}
		}
		fm := raster.Identity
		if v := r.Numbers(d["Matrix"]); len(v) == 6 {
			fm = raster.Matrix{v[0], v[1], v[2], v[3], v[4], v[5]}
		}
		finv, ok := fm.Mul(m).Invert()
		if !ok {
			return
		}
		in := make([]float64, 2)
		shader := func(x, y int) (uint8, uint8, uint8, uint8) {
			q := finv.Apply(raster.Point{X: float64(x) + 0.5, Y: float64(y) + 0.5})
			if q.X < dom[0] || q.X > dom[1] || q.Y < dom[2] || q.Y > dom[3] {
				return 0, 0, 0, 0
			}
			in[0], in[1] = q.X, q.Y
			cr, cg, cb := color(in)
			return cr, cg, cb, 255
		}
		rd.canvas.Fill(&rd.rast, rectPath(area), raster.NonZero, clip, raster.Paint{Alpha: alpha, Shader: shader})
	case 2, 3:
		coords := r.Numbers(d["Coords"])
		if (typ == 2 && len(coords) != 4) || (typ == 3 && len(coords) != 6) {
			return
		}
		t0, t1 := 0.0, 1.0
		if v := r.Numbers(d["Domain"]); len(v) == 2 {
			t0, t1 = v[0], v[1]
		}
		var ext [2]bool
		if a := r.Array(d["Extend"]); len(a) == 2 {
			b0, _ := r.Resolve(a[0]).(pdf.Boolean)
			b1, _ := r.Resolve(a[1]).(pdf.Boolean)
			ext = [2]bool{bool(b0), bool(b1)}
		}
		// The colours of 1024 steps of s in [0, 1].
		const steps = 1024
		lut := make([][3]uint8, steps+1)
		in := make([]float64, 1)
		for i := range lut {
			in[0] = t0 + float64(i)/steps*(t1-t0)
			c0, c1, c2 := color(in)
			lut[i] = [3]uint8{c0, c1, c2}
		}
		param := axialParam(coords, ext)
		if typ == 3 {
			param = radialParam(coords, ext)
		}
		shader := func(x, y int) (uint8, uint8, uint8, uint8) {
			q := inv.Apply(raster.Point{X: float64(x) + 0.5, Y: float64(y) + 0.5})
			s, ok := param(q)
			if !ok {
				return 0, 0, 0, 0
			}
			c := lut[int(clamp01(s)*steps+0.5)]
			return c[0], c[1], c[2], 255
		}
		rd.canvas.Fill(&rd.rast, rectPath(area), raster.NonZero, clip, raster.Paint{Alpha: alpha, Shader: shader})
	case 4, 5, 6, 7:
		tris := meshTriangles(r, d, data, typ, cs.n, fn != nil)
		for _, t := range tris {
			rd.gouraud(t, m, clip, alpha, color)
		}
	}
}

// axialParam returns the parameter s of a point for an axial shading.
func axialParam(c []float64, ext [2]bool) func(raster.Point) (float64, bool) {
	dx, dy := c[2]-c[0], c[3]-c[1]
	den := dx*dx + dy*dy
	return func(q raster.Point) (float64, bool) {
		if den == 0 {
			return 0, false
		}
		s := ((q.X-c[0])*dx + (q.Y-c[1])*dy) / den
		switch {
		case s < 0 && !ext[0], s > 1 && !ext[1]:
			return 0, false
		}
		return s, true
	}
}

// radialParam returns the parameter s of a point for a radial shading:
// the largest s whose circle passes through the point.
func radialParam(c []float64, ext [2]bool) func(raster.Point) (float64, bool) {
	x0, y0, r0, x1, y1, r1 := c[0], c[1], c[2], c[3], c[4], c[5]
	cdx, cdy, dr := x1-x0, y1-y0, r1-r0
	a := cdx*cdx + cdy*cdy - dr*dr
	valid := func(s float64) bool {
		if r0+s*dr < 0 {
			return false
		}
		return (s >= 0 || ext[0]) && (s <= 1 || ext[1])
	}
	return func(q raster.Point) (float64, bool) {
		px, py := q.X-x0, q.Y-y0
		b := px*cdx + py*cdy + r0*dr
		cc := px*px + py*py - r0*r0
		if math.Abs(a) < 1e-9 {
			if b == 0 {
				return 0, false
			}
			s := cc / (2 * b)
			return s, valid(s)
		}
		disc := b*b - a*cc
		if disc < 0 {
			return 0, false
		}
		sq := math.Sqrt(disc)
		s1, s2 := (b+sq)/a, (b-sq)/a
		if s1 < s2 {
			s1, s2 = s2, s1
		}
		if valid(s1) {
			return s1, true
		}
		if valid(s2) {
			return s2, true
		}
		return 0, false
	}
}

// vertex is a mesh vertex: a point in shading space and its colour
// components (or, with a function, its parameter t).
type vertex struct {
	p raster.Point
	c []float64
}

// gouraud paints a triangle, interpolating its vertices' colours.
func (rd *renderer) gouraud(t [3]vertex, m raster.Matrix, clip raster.Clip, alpha float64, color func([]float64) (uint8, uint8, uint8)) {
	var p raster.Path
	d := [3]raster.Point{m.Apply(t[0].p), m.Apply(t[1].p), m.Apply(t[2].p)}
	p.MoveTo(d[0].X, d[0].Y)
	p.LineTo(d[1].X, d[1].Y)
	p.LineTo(d[2].X, d[2].Y)
	p.Close()
	det := (d[1].X-d[0].X)*(d[2].Y-d[0].Y) - (d[2].X-d[0].X)*(d[1].Y-d[0].Y)
	if math.Abs(det) < 1e-12 {
		return
	}
	n := len(t[0].c)
	if len(t[1].c) != n || len(t[2].c) != n {
		return
	}
	buf := make([]float64, n)
	shader := func(x, y int) (uint8, uint8, uint8, uint8) {
		px, py := float64(x)+0.5, float64(y)+0.5
		l1 := ((px-d[0].X)*(d[2].Y-d[0].Y) - (d[2].X-d[0].X)*(py-d[0].Y)) / det
		l2 := ((d[1].X-d[0].X)*(py-d[0].Y) - (px-d[0].X)*(d[1].Y-d[0].Y)) / det
		l1, l2 = clamp01(l1), clamp01(l2)
		if l1+l2 > 1 {
			s := l1 + l2
			l1, l2 = l1/s, l2/s
		}
		l0 := 1 - l1 - l2
		for k := 0; k < n; k++ {
			buf[k] = l0*t[0].c[k] + l1*t[1].c[k] + l2*t[2].c[k]
		}
		cr, cg, cb := color(buf)
		return cr, cg, cb, 255
	}
	rd.canvas.Fill(&rd.rast, &p, raster.NonZero, clip, raster.Paint{Alpha: alpha, Shader: shader})
}

// bitReader reads the packed fields of a mesh stream.
type bitReader struct {
	b   []byte
	pos int // in bits
}

func (br *bitReader) read(n int) (uint64, bool) {
	if n <= 0 || n > 64 || br.pos+n > 8*len(br.b) {
		return 0, false
	}
	var v uint64
	for i := 0; i < n; i++ {
		bit := br.b[(br.pos+i)/8] >> (7 - uint((br.pos+i)%8)) & 1
		v = v<<1 | uint64(bit)
	}
	br.pos += n
	return v, true
}

func (br *bitReader) align() { br.pos = (br.pos + 7) &^ 7 }

// maxMeshTriangles bounds the triangles of one mesh.
const maxMeshTriangles = 200_000

// meshTriangles decodes a free-form (4), lattice (5), Coons (6) or
// tensor-product (7) mesh into triangles.
func meshTriangles(r *pdf.Reader, d pdf.Dict, data []byte, typ, ncomp int, hasFn bool) [][3]vertex {
	bpc, bpcomp, bpf := r.Int(d["BitsPerCoordinate"], 0), r.Int(d["BitsPerComponent"], 0), r.Int(d["BitsPerFlag"], 0)
	dec := r.Numbers(d["Decode"])
	nc := ncomp
	if hasFn {
		nc = 1
	}
	if bpc <= 0 || bpcomp <= 0 || len(dec) < 4+2*nc {
		return nil
	}
	br := &bitReader{b: data}
	mapv := func(v uint64, bits int, lo, hi float64) float64 {
		return lo + float64(v)*(hi-lo)/(math.Pow(2, float64(bits))-1)
	}
	readPoint := func() (raster.Point, bool) {
		x, ok1 := br.read(bpc)
		y, ok2 := br.read(bpc)
		return raster.Point{X: mapv(x, bpc, dec[0], dec[1]), Y: mapv(y, bpc, dec[2], dec[3])}, ok1 && ok2
	}
	readColor := func() ([]float64, bool) {
		c := make([]float64, nc)
		for k := range c {
			v, ok := br.read(bpcomp)
			if !ok {
				return nil, false
			}
			c[k] = mapv(v, bpcomp, dec[4+2*k], dec[5+2*k])
		}
		return c, true
	}
	readVertex := func() (vertex, bool) {
		p, ok := readPoint()
		if !ok {
			return vertex{}, false
		}
		c, ok := readColor()
		return vertex{p: p, c: c}, ok
	}
	var tris [][3]vertex
	switch typ {
	case 4:
		var a, b, c vertex
		for len(tris) < maxMeshTriangles {
			fl, ok := br.read(bpf)
			if !ok && bpf > 0 {
				break
			}
			v, ok := readVertex()
			if !ok {
				break
			}
			br.align()
			switch fl {
			case 0:
				a = v
				va, ok1 := func() (vertex, bool) { br.read(bpf); w, ok := readVertex(); br.align(); return w, ok }()
				vb, ok2 := func() (vertex, bool) { br.read(bpf); w, ok := readVertex(); br.align(); return w, ok }()
				if !ok1 || !ok2 {
					return tris
				}
				b, c = va, vb
			case 1:
				a, b, c = b, c, v
			case 2:
				b, c = c, v
			}
			tris = append(tris, [3]vertex{a, b, c})
		}
	case 5:
		per := r.Int(d["VerticesPerRow"], 0)
		if per < 2 {
			return nil
		}
		var rows [][]vertex
		for {
			row := make([]vertex, 0, per)
			for len(row) < per {
				v, ok := readVertex()
				if !ok {
					break
				}
				br.align()
				row = append(row, v)
			}
			if len(row) < per {
				break
			}
			rows = append(rows, row)
			if len(rows)*per*2 > maxMeshTriangles {
				break
			}
		}
		for i := 1; i < len(rows); i++ {
			for j := 1; j < per; j++ {
				tris = append(tris, [3]vertex{rows[i-1][j-1], rows[i-1][j], rows[i][j-1]},
					[3]vertex{rows[i-1][j], rows[i][j], rows[i][j-1]})
			}
		}
	case 6, 7:
		npts := 12
		if typ == 7 {
			npts = 16
		}
		var prev [16]raster.Point
		var prevC [4][]float64
		have := false
		for len(tris) < maxMeshTriangles {
			fl, ok := br.read(bpf)
			if !ok {
				break
			}
			var pts [16]raster.Point
			var cols [4][]float64
			start, cstart := 0, 0
			if fl != 0 {
				if !have {
					break
				}
				// The shared edge of the previous patch (§8.7.4.5.7).
				var e [4]raster.Point
				var ec [2][]float64
				switch fl {
				case 1:
					e = [4]raster.Point{prev[3], prev[4], prev[5], prev[6]}
					ec = [2][]float64{prevC[1], prevC[2]}
				case 2:
					e = [4]raster.Point{prev[6], prev[7], prev[8], prev[9]}
					ec = [2][]float64{prevC[2], prevC[3]}
				default:
					e = [4]raster.Point{prev[9], prev[10], prev[11], prev[0]}
					ec = [2][]float64{prevC[3], prevC[0]}
				}
				copy(pts[:4], e[:])
				cols[0], cols[1] = ec[0], ec[1]
				start, cstart = 4, 2
			}
			okAll := true
			for i := start; i < npts; i++ {
				p, ok := readPoint()
				if !ok {
					okAll = false
					break
				}
				pts[i] = p
			}
			for i := cstart; i < 4 && okAll; i++ {
				c, ok := readColor()
				if !ok {
					okAll = false
					break
				}
				cols[i] = c
			}
			br.align()
			if !okAll {
				break
			}
			tris = append(tris, patchTriangles(pts[:12], cols)...)
			prev, prevC, have = pts, cols, true
		}
	}
	return tris
}

// patchTriangles approximates a Coons patch by a grid of triangles. The
// twelve boundary points run around the patch from its corner (0,0);
// the colours are at the corners in that order. A tensor patch's inner
// points are left to the boundary.
func patchTriangles(p []raster.Point, c [4][]float64) [][3]vertex {
	bez := func(a, b, cc, d raster.Point, t float64) raster.Point {
		u := 1 - t
		return raster.Point{
			X: u*u*u*a.X + 3*u*u*t*b.X + 3*u*t*t*cc.X + t*t*t*d.X,
			Y: u*u*u*a.Y + 3*u*u*t*b.Y + 3*u*t*t*cc.Y + t*t*t*d.Y,
		}
	}
	// Boundary curves: C1 (v=0) from p0 to p9 via p11, p10; C2 (v=1)
	// from p3 to p6 via p4, p5; D1 (u=0) from p0 to p3; D2 (u=1) from p9
	// to p6 via p8, p7.
	at := func(u, v float64) raster.Point {
		c1 := bez(p[0], p[11], p[10], p[9], u)
		c2 := bez(p[3], p[4], p[5], p[6], u)
		d1 := bez(p[0], p[1], p[2], p[3], v)
		d2 := bez(p[9], p[8], p[7], p[6], v)
		x := (1-v)*c1.X + v*c2.X + (1-u)*d1.X + u*d2.X -
			((1-u)*(1-v)*p[0].X + u*(1-v)*p[9].X + (1-u)*v*p[3].X + u*v*p[6].X)
		y := (1-v)*c1.Y + v*c2.Y + (1-u)*d1.Y + u*d2.Y -
			((1-u)*(1-v)*p[0].Y + u*(1-v)*p[9].Y + (1-u)*v*p[3].Y + u*v*p[6].Y)
		return raster.Point{X: x, Y: y}
	}
	n := len(c[0])
	for _, cc := range c {
		if len(cc) != n {
			return nil
		}
	}
	// Corner colours: c0 at (0,0), c1 at (0,1), c2 at (1,1), c3 at (1,0).
	col := func(u, v float64) []float64 {
		out := make([]float64, n)
		for k := range out {
			out[k] = (1-u)*(1-v)*c[0][k] + (1-u)*v*c[1][k] + u*v*c[2][k] + u*(1-v)*c[3][k]
		}
		return out
	}
	const g = 8
	var grid [g + 1][g + 1]vertex
	for i := 0; i <= g; i++ {
		for j := 0; j <= g; j++ {
			u, v := float64(i)/g, float64(j)/g
			grid[i][j] = vertex{p: at(u, v), c: col(u, v)}
		}
	}
	out := make([][3]vertex, 0, 2*g*g)
	for i := 0; i < g; i++ {
		for j := 0; j < g; j++ {
			out = append(out, [3]vertex{grid[i][j], grid[i+1][j], grid[i][j+1]},
				[3]vertex{grid[i+1][j], grid[i+1][j+1], grid[i][j+1]})
		}
	}
	return out
}

// ---- patterns ----

// fillPattern paints a pattern within path dev (device space).
func (rd *renderer) fillPattern(dev *raster.Path, rule raster.FillRule, pat pdf.Object, res pdf.Dict, comps []float64, cs *colorSpace, alpha float64) {
	r := rd.r
	var d pdf.Dict
	var s *pdf.Stream
	ref, _ := pat.(pdf.Ref)
	switch v := r.Resolve(pat).(type) {
	case pdf.Dict:
		d = v
	case *pdf.Stream:
		d, s = v.Dict, v
	default:
		return
	}
	pm := raster.Identity
	if v := r.Numbers(d["Matrix"]); len(v) == 6 {
		pm = raster.Matrix{v[0], v[1], v[2], v[3], v[4], v[5]}
	}
	m := pm.Mul(rd.patBase)
	clip := raster.ClipMask(&rd.rast, dev, rule, rd.gs.clip)
	if clip.Rect.Empty() {
		return
	}
	switch r.Int(d["PatternType"], 0) {
	case 2:
		if gsd := r.Dict(d["ExtGState"]); gsd != nil {
			if v, ok := pdf.Num(r.Resolve(gsd["ca"])); ok {
				alpha *= clamp01(v)
			}
		}
		rd.paintShading(d["Shading"], res, m, clip, alpha, true)
	case 1:
		if s == nil {
			return
		}
		rd.tile(s, ref, m, clip, comps, cs, alpha)
	}
}

// tile paints a tiling pattern's cell over every place it repeats
// within clip.
func (rd *renderer) tile(s *pdf.Stream, ref pdf.Ref, m raster.Matrix, clip raster.Clip, comps []float64, cs *colorSpace, alpha float64) {
	r := rd.r
	d := s.Dict
	bb := r.Numbers(d["BBox"])
	xs, ys := r.Num(d["XStep"], 0), r.Num(d["YStep"], 0)
	if len(bb) != 4 || xs == 0 || ys == 0 || rd.depth >= 32 || (ref != (pdf.Ref{}) && rd.active[ref]) {
		return
	}
	inv, ok := m.Invert()
	if !ok {
		return
	}
	dec, err := r.DecodeStream(s)
	if err != nil && len(dec.Data) == 0 {
		return
	}
	// The clip's corners in pattern space give the range of tiles.
	rc := clip.Rect
	if clip.Mask != nil {
		rc = rc.Intersect(clip.Mask.R)
	}
	lo := raster.Point{X: math.Inf(1), Y: math.Inf(1)}
	hi := raster.Point{X: math.Inf(-1), Y: math.Inf(-1)}
	for _, p := range []raster.Point{{X: float64(rc.X0), Y: float64(rc.Y0)}, {X: float64(rc.X1), Y: float64(rc.Y0)},
		{X: float64(rc.X1), Y: float64(rc.Y1)}, {X: float64(rc.X0), Y: float64(rc.Y1)}} {
		q := inv.Apply(p)
		lo.X, lo.Y = math.Min(lo.X, q.X), math.Min(lo.Y, q.Y)
		hi.X, hi.Y = math.Max(hi.X, q.X), math.Max(hi.Y, q.Y)
	}
	axs, ays := math.Abs(xs), math.Abs(ys)
	bx0, bx1 := math.Min(bb[0], bb[2]), math.Max(bb[0], bb[2])
	by0, by1 := math.Min(bb[1], bb[3]), math.Max(bb[1], bb[3])
	i0, i1 := int(math.Floor((lo.X-bx1)/axs)), int(math.Ceil((hi.X-bx0)/axs))
	j0, j1 := int(math.Floor((lo.Y-by1)/ays)), int(math.Ceil((hi.Y-by0)/ays))
	if float64(i1-i0+1)*float64(j1-j0+1) > maxTiles {
		// Too many tiles to draw one by one: an even tint of the
		// pattern's colour, for an uncoloured pattern, is the best
		// approximation; a coloured one is drawn in its average grey.
		rd.tileTint(d, clip, comps, cs, alpha)
		return
	}
	res := r.Dict(d["Resources"])
	uncoloured := r.Int(d["PaintType"], 1) == 2
	savedGS, savedStack := rd.gs, len(rd.stack)
	savedTm, savedTlm, savedPath, savedBase := rd.tm, rd.tlm, rd.path, rd.patBase
	if ref != (pdf.Ref{}) {
		rd.active[ref] = true
	}
	rd.depth++
	for j := j0; j <= j1; j++ {
		for i := i0; i <= i1; i++ {
			tm := raster.Matrix{1, 0, 0, 1, float64(i) * axs, float64(j) * ays}.Mul(m)
			rd.gs = newGState(tm, rd.canvas.Bounds())
			rd.gs.fillAlpha, rd.gs.strokeAlp = alpha, alpha
			var bp raster.Path
			bp.MoveTo(bx0, by0)
			bp.LineTo(bx1, by0)
			bp.LineTo(bx1, by1)
			bp.LineTo(bx0, by1)
			bp.Close()
			bp.Transform(tm)
			rd.gs.clip = raster.ClipMask(&rd.rast, &bp, raster.NonZero, clip)
			if rd.gs.clip.Rect.Empty() {
				continue
			}
			if uncoloured && cs.base != nil {
				rd.gs.fillCS, rd.gs.strokeCS = cs.base, cs.base
				rd.gs.fillC, rd.gs.strokeC = comps, comps
			}
			rd.patBase = tm
			rd.stack = rd.stack[:savedStack]
			rd.path.Reset()
			rd.run(dec.Data, res)
		}
	}
	rd.depth--
	if ref != (pdf.Ref{}) {
		delete(rd.active, ref)
	}
	rd.gs = savedGS
	rd.stack = rd.stack[:min(savedStack, len(rd.stack))]
	rd.tm, rd.tlm, rd.path, rd.patBase = savedTm, savedTlm, savedPath, savedBase
}

// tileTint fills clip with a light even tone standing for a pattern too
// fine to draw tile by tile.
func (rd *renderer) tileTint(d pdf.Dict, clip raster.Clip, comps []float64, cs *colorSpace, alpha float64) {
	cr, cg, cb := uint8(128), uint8(128), uint8(128)
	if rd.r.Int(d["PaintType"], 1) == 2 && cs.base != nil {
		cr, cg, cb = cs.base.rgb(comps)
	}
	rc := clip.Rect
	rd.canvas.Fill(&rd.rast, rectPath(rc), raster.NonZero, clip, raster.Paint{R: cr, G: cg, B: cb, Alpha: alpha * 0.5})
}
