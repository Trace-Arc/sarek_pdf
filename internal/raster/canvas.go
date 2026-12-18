package raster

import (
	"bufio"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"io"
)

// Canvas is an RGB image, 3 bytes a pixel: the page, opaque, or a layer
// a transparency group is drawn on apart (see NewLayer).
type Canvas struct {
	W, H int
	Pix  []byte
	// Shape, when set, paints everything white whatever its colour: on a
	// black canvas, what is painted then records only where and how
	// opaquely (an alpha soft mask).
	Shape bool
	// X0, Y0 place a layer on the page: its pixel (0, 0) is the page's
	// (X0, Y0).
	X0, Y0 int

	layer *layer
}

// NewCanvas returns a w x h canvas filled with the colour bg.
func NewCanvas(w, h int, bg color.RGBA) *Canvas {
	c := &Canvas{W: w, H: h, Pix: make([]byte, 3*w*h)}
	if bg.R == 255 && bg.G == 255 && bg.B == 255 {
		for i := range c.Pix {
			c.Pix[i] = 255
		}
	} else {
		for i := 0; i < len(c.Pix); i += 3 {
			c.Pix[i], c.Pix[i+1], c.Pix[i+2] = bg.R, bg.G, bg.B
		}
	}
	return c
}

// Bounds is the canvas as a rectangle.
func (c *Canvas) Bounds() Rect { return Rect{c.X0, c.Y0, c.X0 + c.W, c.Y0 + c.H} }

// Mask is a clipping mask: the coverage (0..255) of every pixel of R.
// Pixels outside R are not covered.
type Mask struct {
	R Rect
	A []byte
}

// Clip is the area painting is limited to: a rectangle, and within it a
// mask when the clip is not a rectangle.
type Clip struct {
	Rect Rect
	Mask *Mask
}

// Paint is what fills a shape: a colour, or a shader that gives each
// pixel's colour, at an opacity.
type Paint struct {
	R, G, B uint8
	Alpha   float64 // 0..1
	// Shader, if set, colours each pixel (x, y) instead, with its own
	// opacity a (0..255), which Alpha scales.
	Shader func(x, y int) (r, g, b, a uint8)
	// Blend is how the colour combines with what is beneath it.
	Blend BlendMode
	// Over, if set, gives the colour painted over each backdrop pixel b
	// (RGB) in place of R, G, B: for overprinting, which leaves some of
	// the backdrop's colourants as they were.
	Over func(b []byte) (r, g, bl uint32)
}

// Fill paints path with paint, within clip, using r for coverage.
func (c *Canvas) Fill(r *Rasterizer, p *Path, rule FillRule, clip Clip, paint Paint) {
	rect := clip.Rect.Intersect(c.Bounds())
	if clip.Mask != nil {
		rect = rect.Intersect(clip.Mask.R)
	}
	alpha := uint32(paint.Alpha*256 + 0.5)
	if alpha == 0 {
		return
	}
	alpha = min(alpha, 256)
	r.Fill(p, rule, rect, func(y, x0, x1 int, cov uint8) {
		if c.layer != nil {
			c.layerSpan(y, x0, x1, uint32(cov), alpha, clip.Mask, &paint)
			return
		}
		c.span(y, x0, x1, uint32(cov), alpha, clip.Mask, &paint)
	})
}

// span blends paint into pixels x0..x1-1 of row y at coverage cov
// (0..255) and opacity alpha (0..256), through the mask.
func (c *Canvas) span(y, x0, x1 int, cov, alpha uint32, m *Mask, paint *Paint) {
	// Only opaque canvases, placed at the page origin, come here.
	row := c.Pix[3*y*c.W:]
	var mrow []byte // the mask's row, from its first column
	if m != nil {
		mw := m.R.X1 - m.R.X0
		mrow = m.A[(y-m.R.Y0)*mw : (y-m.R.Y0+1)*mw]
	}
	base := cov * alpha // 0..65280
	if paint.Shader == nil && paint.Over == nil && mrow == nil && (paint.Blend == Normal || c.Shape) {
		r, g, b := uint32(paint.R), uint32(paint.G), uint32(paint.B)
		if c.Shape {
			r, g, b = 255, 255, 255
		}
		if base >= 65280 {
			for x := x0; x < x1; x++ {
				row[3*x], row[3*x+1], row[3*x+2] = byte(r), byte(g), byte(b)
			}
			return
		}
		for x := x0; x < x1; x++ {
			p := row[3*x : 3*x+3 : 3*x+3]
			p[0] = blend(p[0], r, base)
			p[1] = blend(p[1], g, base)
			p[2] = blend(p[2], b, base)
		}
		return
	}
	for x := x0; x < x1; x++ {
		a := base
		if mrow != nil {
			a = a * uint32(mrow[x-m.R.X0]) / 255
		}
		r, g, b := uint32(paint.R), uint32(paint.G), uint32(paint.B)
		if paint.Shader != nil {
			sr, sg, sb, sa := paint.Shader(x, y)
			r, g, b = uint32(sr), uint32(sg), uint32(sb)
			a = a * uint32(sa) / 255
		}
		if a == 0 {
			continue
		}
		p := row[3*x : 3*x+3 : 3*x+3]
		if paint.Over != nil {
			r, g, b = paint.Over(p)
		}
		switch {
		case c.Shape:
			r, g, b = 255, 255, 255
		case paint.Blend != Normal:
			r, g, b = blendRGB(paint.Blend, p, r, g, b)
		}
		p[0] = blend(p[0], r, a)
		p[1] = blend(p[1], g, a)
		p[2] = blend(p[2], b, a)
	}
}

// blend mixes src over dst at weight a (0..65280).
func blend(dst byte, src, a uint32) byte {
	d := uint32(dst)
	if src > d {
		return byte(d + ((src-d)*a+32640)/65280)
	}
	return byte(d - ((d-src)*a+32640)/65280)
}

// ClipMask returns clip narrowed to the inside of path (device space)
// by rule: a mask, or a rectangle when path is an axis-aligned rectangle
// on whole pixels.
func ClipMask(r *Rasterizer, p *Path, rule FillRule, clip Clip) Clip {
	if rect, ok := pixelRect(p); ok {
		out := clip
		out.Rect = clip.Rect.Intersect(rect)
		return out
	}
	rect := clip.Rect
	if clip.Mask != nil {
		rect = rect.Intersect(clip.Mask.R)
	}
	lo, hi := p.Bounds()
	rect = rect.Intersect(Rect{floorInt(lo.X), floorInt(lo.Y), floorInt(hi.X) + 1, floorInt(hi.Y) + 1})
	if rect.Empty() {
		return Clip{Rect: Rect{}}
	}
	w := rect.X1 - rect.X0
	m := &Mask{R: rect, A: make([]byte, w*(rect.Y1-rect.Y0))}
	r.Fill(p, rule, rect, func(y, x0, x1 int, cov uint8) {
		row := m.A[(y-rect.Y0)*w : (y-rect.Y0+1)*w]
		for x := x0; x < x1; x++ {
			row[x-rect.X0] = cov
		}
	})
	if old := clip.Mask; old != nil {
		ow := old.R.X1 - old.R.X0
		for y := rect.Y0; y < rect.Y1; y++ {
			row := m.A[(y-rect.Y0)*w : (y-rect.Y0+1)*w]
			orow := old.A[(y-old.R.Y0)*ow : (y-old.R.Y0+1)*ow]
			for x := rect.X0; x < rect.X1; x++ {
				row[x-rect.X0] = byte(uint32(row[x-rect.X0]) * uint32(orow[x-old.R.X0]) / 255)
			}
		}
	}
	return Clip{Rect: rect, Mask: m}
}

func floorInt(v float64) int {
	if v < -1e9 {
		return -1e9
	}
	if v > 1e9 {
		return 1e9
	}
	i := int(v)
	if float64(i) > v {
		i--
	}
	return i
}

// pixelRect reports whether p is one axis-aligned rectangle, and which
// pixels it covers: its sides moved to the nearest pixel boundaries. A
// clip that only softens the edge pixels of what it shows is not worth a
// mask; content clipped to a rectangle (a page, a viewport, a cell) is
// the common case and stays fast.
func pixelRect(p *Path) (Rect, bool) {
	if len(p.Points) < 4 || len(p.Points) > 5 || p.Ops[0] != MoveTo {
		return Rect{}, false
	}
	for _, op := range p.Ops[1:] {
		if op != LineTo && op != Close {
			return Rect{}, false
		}
	}
	pts := p.Points[:4]
	if len(p.Points) == 5 && p.Points[4] != p.Points[0] {
		return Rect{}, false
	}
	lo, hi := p.Bounds()
	for _, q := range pts {
		if (q.X != lo.X && q.X != hi.X) || (q.Y != lo.Y && q.Y != hi.Y) {
			return Rect{}, false
		}
	}
	// Two corners on each side.
	if !(pts[0].X == pts[1].X || pts[0].Y == pts[1].Y) {
		return Rect{}, false
	}
	x0, y0 := floorInt(lo.X+0.5), floorInt(lo.Y+0.5)
	x1, y1 := floorInt(hi.X+0.5), floorInt(hi.Y+0.5)
	// A rectangle thinner than a pixel keeps one.
	if x1 == x0 && hi.X > lo.X {
		x1++
	}
	if y1 == y0 && hi.Y > lo.Y {
		y1++
	}
	return Rect{x0, y0, x1, y1}, true
}

// ---- output ----

// Image returns the canvas as an image.RGBA (a copy).
func (c *Canvas) Image() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, c.W, c.H))
	for i, j := 0, 0; i < len(c.Pix); i, j = i+3, j+4 {
		img.Pix[j], img.Pix[j+1], img.Pix[j+2], img.Pix[j+3] = c.Pix[i], c.Pix[i+1], c.Pix[i+2], 255
	}
	return img
}

// At returns the colour of pixel (x, y).
func (c *Canvas) At(x, y int) color.Color {
	if x < 0 || y < 0 || x >= c.W || y >= c.H {
		return color.RGBA{}
	}
	i := 3 * (y*c.W + x)
	return color.RGBA{c.Pix[i], c.Pix[i+1], c.Pix[i+2], 255}
}

// WritePNG writes the canvas as an 8-bit RGB PNG, row by row, with fast
// compression: page renders are large and mostly flat.
func (c *Canvas) WritePNG(w io.Writer) error {
	if c.W <= 0 || c.H <= 0 {
		return errors.New("raster: empty canvas")
	}
	bw := bufio.NewWriterSize(w, 1<<16)
	if _, err := bw.WriteString("\x89PNG\r\n\x1a\n"); err != nil {
		return err
	}
	var hdr [13]byte
	binary.BigEndian.PutUint32(hdr[0:], uint32(c.W))
	binary.BigEndian.PutUint32(hdr[4:], uint32(c.H))
	hdr[8], hdr[9] = 8, 2 // 8 bits, truecolour
	if err := chunk(bw, "IHDR", hdr[:]); err != nil {
		return err
	}
	cw := &chunkWriter{w: bw, typ: "IDAT"}
	zw, err := zlib.NewWriterLevel(cw, zlib.BestSpeed)
	if err != nil {
		return err
	}
	stride := 3 * c.W
	prev := make([]byte, stride)
	line := make([]byte, 1+stride)
	for y := 0; y < c.H; y++ {
		cur := c.Pix[y*stride : (y+1)*stride]
		// The Up filter: flat drawings repeat rows, which it turns into
		// zeros.
		line[0] = 2
		for i := range cur {
			line[1+i] = cur[i] - prev[i]
		}
		if _, err := zw.Write(line); err != nil {
			return err
		}
		prev = cur
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := cw.flush(); err != nil {
		return err
	}
	if err := chunk(bw, "IEND", nil); err != nil {
		return err
	}
	return bw.Flush()
}

func chunk(w io.Writer, typ string, data []byte) error {
	var b [8]byte
	binary.BigEndian.PutUint32(b[:4], uint32(len(data)))
	copy(b[4:], typ)
	crc := crc32.NewIEEE()
	crc.Write(b[4:8])
	crc.Write(data)
	if _, err := w.Write(b[:]); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	binary.BigEndian.PutUint32(b[:4], crc.Sum32())
	_, err := w.Write(b[:4])
	return err
}

// chunkWriter collects compressed data into IDAT chunks of up to 1 MiB.
type chunkWriter struct {
	w   io.Writer
	typ string
	buf []byte
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	c.buf = append(c.buf, p...)
	for len(c.buf) >= 1<<20 {
		if err := chunk(c.w, c.typ, c.buf[:1<<20]); err != nil {
			return 0, err
		}
		c.buf = append(c.buf[:0], c.buf[1<<20:]...)
	}
	return len(p), nil
}

func (c *chunkWriter) flush() error {
	if len(c.buf) == 0 {
		return nil
	}
	err := chunk(c.w, c.typ, c.buf)
	c.buf = c.buf[:0]
	return err
}

// WithMask narrows clip by the soft mask m: inside both, at the product
// of their coverages.
func WithMask(clip Clip, m *Mask) Clip {
	rect := clip.Rect.Intersect(m.R)
	if clip.Mask != nil {
		rect = rect.Intersect(clip.Mask.R)
	}
	if rect.Empty() {
		return Clip{Rect: Rect{}}
	}
	w := rect.X1 - rect.X0
	out := &Mask{R: rect, A: make([]byte, w*(rect.Y1-rect.Y0))}
	mw := m.R.X1 - m.R.X0
	for y := rect.Y0; y < rect.Y1; y++ {
		row := out.A[(y-rect.Y0)*w : (y-rect.Y0+1)*w]
		copy(row, m.A[(y-m.R.Y0)*mw+rect.X0-m.R.X0:])
		if old := clip.Mask; old != nil {
			ow := old.R.X1 - old.R.X0
			orow := old.A[(y-old.R.Y0)*ow+rect.X0-old.R.X0:]
			for i := range row {
				row[i] = byte(uint32(row[i]) * uint32(orow[i]) / 255)
			}
		}
	}
	return Clip{Rect: rect, Mask: out}
}
