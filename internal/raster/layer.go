package raster

// Transparency groups drawn apart (ISO 32000-2 §11.4): a layer holds
// what a group paints, and is composited onto what lies beneath when
// the group ends.

// layer is the state of a canvas a group is drawn on.
type layer struct {
	alpha    []byte // the group's alpha, a byte a pixel
	isolated bool   // Pix is the group's own colour; else the group over Back
	back     []byte // non-isolated: the backdrop the group began on
	knockout bool
	// knockout: the colour and alpha each element is composited with
	k0, ka0 []byte
}

// NewLayer returns a canvas for a transparency group covering area of
// parent. An isolated group starts transparent; a non-isolated one sees
// what lies beneath it. In a knockout group each element replaces, by
// its shape, what earlier ones painted. A group on a layer that is
// itself transparent is drawn as isolated.
func NewLayer(parent *Canvas, area Rect, isolated, knockout bool) *Canvas {
	area = area.Intersect(parent.Bounds())
	w, h := area.X1-area.X0, area.Y1-area.Y0
	c := &Canvas{W: w, H: h, X0: area.X0, Y0: area.Y0, Shape: parent.Shape, Pix: make([]byte, 3*w*h)}
	if parent.layer != nil && parent.layer.isolated {
		isolated = true
	}
	l := &layer{alpha: make([]byte, w*h), isolated: isolated, knockout: knockout}
	if !isolated {
		for y := 0; y < h; y++ {
			copy(c.Pix[3*y*w:3*(y+1)*w], parent.row(area.Y0 + y)[3*(area.X0-parent.X0):])
		}
		l.back = append([]byte(nil), c.Pix...)
	}
	if knockout {
		l.k0 = append([]byte(nil), c.Pix...)
		l.ka0 = make([]byte, w*h)
	}
	c.layer = l
	return c
}

// row returns the pixels of page row y, from the canvas's first column.
func (c *Canvas) row(y int) []byte {
	return c.Pix[3*(y-c.Y0)*c.W : 3*(y-c.Y0+1)*c.W]
}

// layerSpan paints a span on a layer, pixel by pixel.
func (c *Canvas) layerSpan(y, x0, x1 int, cov, alpha uint32, m *Mask, paint *Paint) {
	var mrow []byte
	if m != nil {
		mw := m.R.X1 - m.R.X0
		mrow = m.A[(y-m.R.Y0)*mw : (y-m.R.Y0+1)*mw]
	}
	for x := x0; x < x1; x++ {
		shape := cov * 256 // 0..65280
		if mrow != nil {
			shape = shape * uint32(mrow[x-m.R.X0]) / 255
		}
		r, g, b := uint32(paint.R), uint32(paint.G), uint32(paint.B)
		op := alpha // opacity within the shape, 0..256
		if paint.Shader != nil {
			sr, sg, sb, sa := paint.Shader(x, y)
			r, g, b = uint32(sr), uint32(sg), uint32(sb)
			op = op * uint32(sa) / 255
		}
		if shape == 0 || op == 0 {
			continue
		}
		if paint.Over != nil && !c.Shape {
			r, g, b = paint.Over(c.backdrop((y-c.Y0)*c.W + x - c.X0))
		}
		if c.Shape {
			r, g, b = 255, 255, 255
		}
		c.put((y-c.Y0)*c.W+x-c.X0, [3]uint32{r, g, b}, float32(shape)/65280, float32(op)/256, paint.Blend)
	}
}

// backdrop is the colour under layer pixel i for overprinting: the
// group's colour where it has any, white where it is empty.
func (c *Canvas) backdrop(i int) []byte {
	p := c.Pix[3*i : 3*i+3 : 3*i+3]
	if c.layer.alpha[i] == 0 {
		return whitePixel[:]
	}
	return p
}

var whitePixel = [3]byte{255, 255, 255}

// put composites colour s onto layer pixel i: shape is how much of the
// pixel the element covers, op its opacity there.
func (c *Canvas) put(i int, s [3]uint32, shape, op float32, mode BlendMode) {
	l := c.layer
	p := c.Pix[3*i : 3*i+3 : 3*i+3]
	var cb [3]float32
	var ab float32
	if l.knockout {
		// Against the group's initial backdrop, then in place of what
		// was there by the element's shape.
		k := l.k0[3*i : 3*i+3]
		cb = [3]float32{float32(k[0]), float32(k[1]), float32(k[2])}
		ab = float32(l.ka0[i]) / 255
	} else {
		cb = [3]float32{float32(p[0]), float32(p[1]), float32(p[2])}
		ab = float32(l.alpha[i]) / 255
	}
	as := op
	if !l.knockout {
		as *= shape
	}
	mix := [3]float32{float32(s[0]), float32(s[1]), float32(s[2])}
	if mode != Normal && !c.Shape {
		bl := [3]byte{byte(cb[0] + 0.5), byte(cb[1] + 0.5), byte(cb[2] + 0.5)}
		br, bg, bb := blendRGB(mode, bl[:], s[0], s[1], s[2])
		bm := [3]float32{float32(br), float32(bg), float32(bb)}
		if l.isolated {
			// Blending applies only where the group already has alpha.
			for k := range mix {
				mix[k] = (1-ab)*mix[k] + ab*bm[k]
			}
		} else {
			mix = bm
		}
	}
	var out [3]float32
	var ao float32
	if l.isolated {
		ao = as + ab - as*ab
		if ao <= 0 {
			return
		}
		f := as / ao
		for k := range out {
			out[k] = cb[k] + f*(mix[k]-cb[k])
		}
	} else {
		// The colour stays composited over the backdrop; the group's own
		// alpha is kept apart.
		ao = as + ab - as*ab
		for k := range out {
			out[k] = cb[k] + as*(mix[k]-cb[k])
		}
	}
	if l.knockout {
		cur := [3]float32{float32(p[0]), float32(p[1]), float32(p[2])}
		ca := float32(l.alpha[i]) / 255
		for k := range out {
			out[k] = cur[k] + shape*(out[k]-cur[k])
		}
		ao = ca + shape*(ao-ca)
	}
	p[0], p[1], p[2] = to8f(out[0]), to8f(out[1]), to8f(out[2])
	l.alpha[i] = to8f(ao * 255)
}

func to8f(v float32) byte {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return byte(v + 0.5)
}

// Composite draws a finished group layer onto c at opacity alpha (0..1),
// with blend mode mode and, if m is not nil, a soft mask.
func (c *Canvas) Composite(src *Canvas, alpha float64, mode BlendMode, m *Mask) {
	l := src.layer
	area := src.Bounds().Intersect(c.Bounds())
	if m != nil {
		area = area.Intersect(m.R)
	}
	for y := area.Y0; y < area.Y1; y++ {
		srow := src.row(y)
		for x := area.X0; x < area.X1; x++ {
			si := (y-src.Y0)*src.W + x - src.X0
			a := float32(l.alpha[si]) / 255
			if a == 0 {
				continue
			}
			sp := srow[3*(x-src.X0) : 3*(x-src.X0)+3]
			col := [3]float32{float32(sp[0]), float32(sp[1]), float32(sp[2])}
			if !l.isolated {
				// Remove the backdrop the group was composited over
				// (§11.4.8, an opaque backdrop).
				bk := l.back[3*si : 3*si+3]
				for k := range col {
					col[k] += (col[k] - float32(bk[k])) * (1/a - 1)
				}
			}
			op := a * float32(alpha)
			if m != nil {
				op *= float32(m.A[(y-m.R.Y0)*(m.R.X1-m.R.X0)+x-m.R.X0]) / 255
			}
			if op <= 0 {
				continue
			}
			s := [3]uint32{uint32(to8f(col[0])), uint32(to8f(col[1])), uint32(to8f(col[2]))}
			if c.layer != nil {
				c.put((y-c.Y0)*c.W+x-c.X0, s, 1, op, mode)
				continue
			}
			p := c.row(y)[3*(x-c.X0) : 3*(x-c.X0)+3 : 3*(x-c.X0)+3]
			r, g, b := s[0], s[1], s[2]
			switch {
			case c.Shape:
				r, g, b = 255, 255, 255
			case mode != Normal:
				r, g, b = blendRGB(mode, p, r, g, b)
			}
			w := uint32(op*65280 + 0.5)
			p[0] = blend(p[0], r, w)
			p[1] = blend(p[1], g, w)
			p[2] = blend(p[2], b, w)
		}
	}
}
