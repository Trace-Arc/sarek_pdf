package render

import (
	"bytes"
	"image"
	"image/jpeg"
	"math"

	"github.com/Trace-Arc/sarek_pdf/internal/images"
	"github.com/Trace-Arc/sarek_pdf/internal/jpx"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/raster"
)

// pixels is an image ready to draw: RGB samples and, when it has
// transparency, an alpha channel, at most as large as it is shown.
type pixels struct {
	w, h  int
	rgb   []byte
	alpha []byte // nil: opaque
}

// source is a decoded image read a row at a time: chans bytes a pixel
// (3 for RGB, 1 for an alpha channel).
type source struct {
	w, h, chans int
	row         func(y int, dst []byte)
}

// maxImagePixels bounds one image. Its samples are read a row at a time
// and reduced to the size the image is shown at, so a large scan costs
// its compressed data and the page's pixels, not its own.
const maxImagePixels = 400_000_000

// imageSize reports whether w x h is an image size to read: positive,
// at most 1 << 20 pixels a side and maxImagePixels in all.
func imageSize(w, h int) bool {
	return w > 0 && h > 0 && w <= 1<<20 && h <= 1<<20 && w <= maxImagePixels/h
}

// drawImage paints an image XObject (or inline image) into the unit
// square of user space (ISO 32000-2 §8.9).
func (rd *renderer) drawImage(s *pdf.Stream, res pdf.Dict) {
	r := rd.r
	d := s.Dict
	w, h := r.Int(d["Width"], 0), r.Int(d["Height"], 0)
	if !imageSize(w, h) {
		return
	}
	ctm := gridFit(rd.gs.ctm)
	inv, ok := ctm.Invert()
	if !ok {
		return
	}
	// An image shown smaller than it is is averaged down to the size it
	// is shown at, so that it does not alias; then every pixel takes the
	// image pixel under its centre.
	nw := min(w, max(1, int(math.Ceil(math.Hypot(ctm[0], ctm[1])))))
	nh := min(h, max(1, int(math.Ceil(math.Hypot(ctm[2], ctm[3])))))
	px := &pixels{w: nw, h: nh}
	stencil := false
	if b, ok := r.Resolve(d["ImageMask"]).(pdf.Boolean); ok && bool(b) {
		src := rd.stencil(s, w, h)
		if src == nil {
			rd.omit(rd.undecodable(s))
			return
		}
		px.alpha, stencil = resample(src, nw, nh), true
	} else {
		src, own := rd.decodeImage(s, res, w, h, nw, nh)
		if src == nil {
			rd.omit(rd.undecodable(s))
			return
		}
		px.rgb = resample(src, nw, nh)
		if m := rd.mask(s, res, nw, nh); m != nil {
			px.alpha = resample(m, nw, nh)
			rd.unblend(s, res, px)
		} else if own != nil {
			px.alpha = resample(own, nw, nh)
		}
	}
	smooth := false
	if b, ok := r.Resolve(d["Interpolate"]).(pdf.Boolean); ok && bool(b) && !stencil {
		smooth = true
	}
	var unit raster.Path
	unit.MoveTo(0, 0)
	unit.LineTo(1, 0)
	unit.LineTo(1, 1)
	unit.LineTo(0, 1)
	unit.Close()
	unit.Transform(ctm)
	cr, cg, cb := rd.gs.fillCS.rgb(rd.gs.fillC)
	fw, fh := float64(px.w), float64(px.h)
	shader := func(x, y int) (uint8, uint8, uint8, uint8) {
		p := inv.Apply(raster.Point{X: float64(x) + 0.5, Y: float64(y) + 0.5})
		if smooth {
			return px.sample(p.X*fw-0.5, (1-p.Y)*fh-0.5)
		}
		ix, iy := int(math.Floor(p.X*fw)), int(math.Floor((1-p.Y)*fh))
		ix, iy = max(0, min(ix, px.w-1)), max(0, min(iy, px.h-1))
		i := iy*px.w + ix
		a := uint8(255)
		if px.alpha != nil {
			a = px.alpha[i]
		}
		if stencil {
			return cr, cg, cb, a
		}
		return px.rgb[3*i], px.rgb[3*i+1], px.rgb[3*i+2], a
	}
	rd.fill(&unit, raster.NonZero, rd.gs.clip, raster.Paint{Alpha: rd.gs.fillAlpha, Shader: shader})
}

// undecodable describes an image that could not be read, by its last
// filter.
func (rd *renderer) undecodable(s *pdf.Stream) string {
	f := rd.r.Resolve(s.Dict["Filter"])
	if a, ok := f.(pdf.Array); ok && len(a) > 0 {
		f = rd.r.Resolve(a[len(a)-1])
	}
	if n, ok := f.(pdf.Name); ok {
		return "an image that could not be decoded (" + string(n) + ")"
	}
	return "an image that could not be decoded"
}

// resample reads src into a w x h buffer: each pixel the mean of the
// area of the source it covers, partial pixels weighted. Only one source
// row is held at a time.
func resample(src *source, w, h int) []byte {
	ch := src.chans
	out := make([]byte, w*h*ch)
	line := make([]byte, src.w*ch)
	if w == src.w && h == src.h {
		for y := 0; y < h; y++ {
			src.row(y, out[y*w*ch:(y+1)*w*ch])
		}
		return out
	}
	// The source columns each target column covers, with their weights.
	type span struct {
		i0  int
		wts []float64
	}
	spans := func(n, m int) []span {
		r := float64(n) / float64(m)
		sp := make([]span, m)
		for d := range sp {
			a, b := float64(d)*r, float64(d+1)*r
			i0, i1 := int(a), min(n, int(math.Ceil(b)))
			wts := make([]float64, i1-i0)
			for i := i0; i < i1; i++ {
				wts[i-i0] = (math.Min(b, float64(i+1)) - math.Max(a, float64(i))) / r
			}
			sp[d] = span{i0, wts}
		}
		return sp
	}
	xs := spans(src.w, w)
	ry := float64(src.h) / float64(h)
	hrow := make([]float64, w*ch)
	acc := make([]float64, w*ch)
	flush := func(ty int) {
		o := out[ty*w*ch : (ty+1)*w*ch]
		for i, v := range acc {
			o[i] = byte(math.Min(255, v+0.5))
		}
		clear(acc)
	}
	ty := 0
	for sy := 0; sy < src.h && ty < h; sy++ {
		src.row(sy, line)
		for tx, sp := range xs {
			for c := 0; c < ch; c++ {
				var v float64
				for j, wt := range sp.wts {
					v += wt * float64(line[(sp.i0+j)*ch+c])
				}
				hrow[tx*ch+c] = v
			}
		}
		// The source row [sy, sy+1) shares its height between the target
		// rows it overlaps.
		a, b := float64(sy), float64(sy+1)
		for ty < h {
			t0, t1 := float64(ty)*ry, float64(ty+1)*ry
			wt := (math.Min(b, t1) - math.Max(a, t0)) / ry
			if wt > 0 {
				for i, v := range hrow {
					acc[i] += wt * v
				}
			}
			if t1 > b {
				break
			}
			flush(ty)
			ty++
		}
	}
	for ; ty < h; ty++ {
		flush(ty)
	}
	return out
}

// stencil reads an image mask: painted (alpha 255) where a sample is 0,
// or 1 with Decode [1 0].
func (rd *renderer) stencil(s *pdf.Stream, w, h int) *source {
	data := rd.imageData(s, w, h)
	if data == nil {
		return nil
	}
	paint := byte(0)
	if dec := rd.r.Numbers(s.Dict["Decode"]); len(dec) == 2 && dec[0] == 1 {
		paint = 1
	}
	stride := (w + 7) / 8
	return &source{w: w, h: h, chans: 1, row: func(y int, dst []byte) {
		row := y * stride
		for x := 0; x < w; x++ {
			dst[x] = 0
			if i := row + x/8; i < len(data) && (data[i]>>(7-uint(x%8)))&1 == paint {
				dst[x] = 255
			}
		}
	}}
}

// imageData returns an image's samples with every filter applied, or
// nil for a format only a codec reads (JPEG, JPEG 2000, JBIG2).
func (rd *renderer) imageData(s *pdf.Stream, w, h int) []byte {
	res, err := rd.r.DecodeStream(s)
	if err != nil && len(res.Data) == 0 {
		return nil
	}
	if res.Remaining == "" {
		return res.Data
	}
	// A bilevel codec the image package reads: back to packed bits, 0
	// black.
	img, err := images.Decode(rd.r, s)
	if err != nil {
		return nil
	}
	g, ok := img.(*image.Gray)
	if !ok {
		return nil
	}
	stride := (w + 7) / 8
	out := make([]byte, stride*h)
	for y := 0; y < h && y < g.Rect.Dy(); y++ {
		for x := 0; x < w && x < g.Rect.Dx(); x++ {
			if g.Pix[y*g.Stride+x] >= 128 {
				out[y*stride+x/8] |= 0x80 >> uint(x%8)
			}
		}
	}
	return out
}

// decodeImage reads a colour image as RGB rows. An image shown at nw x
// nh may be decoded smaller where its codec allows. The second result
// is the alpha channel a JPEG 2000 image carries for SMaskInData.
func (rd *renderer) decodeImage(s *pdf.Stream, res pdf.Dict, w, h, nw, nh int) (*source, *source) {
	r := rd.r
	dec, err := r.DecodeStream(s)
	if err != nil && len(dec.Data) == 0 {
		return nil, nil
	}
	switch dec.Remaining {
	case "":
	case "DCTDecode":
		// The size the JPEG data declares bounds what decoding it costs.
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(dec.Data)); err != nil || !imageSize(cfg.Width, cfg.Height) {
			return nil, nil
		}
		img, err := jpeg.Decode(bytes.NewReader(dec.Data))
		if err != nil {
			return nil, nil
		}
		return imageSource(img), nil
	case "JPXDecode":
		return rd.jpxImage(s, res, dec.Data, nw, nh)
	default:
		// JBIG2, CCITT: what the image package reads.
		if img, err := images.Decode(r, s); err == nil {
			return imageSource(img), nil
		}
		return nil, nil
	}
	cs := rd.colorSpaceOf(s.Dict["ColorSpace"], res, 0)
	if cs.pattern {
		return nil, nil
	}
	bpc := r.Int(s.Dict["BitsPerComponent"], 8)
	if bpc != 1 && bpc != 2 && bpc != 4 && bpc != 8 && bpc != 16 {
		return nil, nil
	}
	return samples(dec.Data, cs, bpc, r.Numbers(s.Dict["Decode"]), w, h), nil
}

// samples reads packed samples of colour space cs as RGB rows.
func samples(data []byte, cs *colorSpace, bpc int, dr []float64, w, h int) *source {
	n := cs.n
	maxv := float64(int(1)<<uint(bpc) - 1)
	// Decode ranges (§8.9.5.2): default [0 1] per component, [0 2^bpc-1]
	// for Indexed.
	if len(dr) < 2*n {
		dr = make([]float64, 2*n)
		for i := 0; i < n; i++ {
			dr[2*i+1] = 1
			if cs.kind == csIndexed {
				dr[2*i+1] = maxv
			}
		}
	}
	stride := (w*n*bpc + 7) / 8
	comp := make([]float64, n)
	// Single-component images (gray, indexed, tints) go through a table.
	var lut [][3]byte
	if n == 1 && bpc <= 8 {
		lut = make([][3]byte, int(maxv)+1)
		for v := range lut {
			comp[0] = dr[0] + float64(v)*(dr[1]-dr[0])/maxv
			r1, g1, b1 := cs.rgb(comp)
			lut[v] = [3]byte{r1, g1, b1}
		}
	}
	// Device RGB and gray at 8 bits with the default decode are copied.
	plain := bpc == 8 && cs.kind == csRGB && dr[0] == 0 && dr[1] == 1 && dr[2] == 0 && dr[3] == 1 && dr[4] == 0 && dr[5] == 1
	return &source{w: w, h: h, chans: 3, row: func(y int, dst []byte) {
		row := y * stride
		if row >= len(data) {
			clear(dst)
			return
		}
		if plain && row+3*w <= len(data) {
			copy(dst, data[row:row+3*w])
			return
		}
		for x := 0; x < w; x++ {
			var c [3]byte
			if lut != nil {
				c = lut[min(sampleBits(data, row, x, bpc), len(lut)-1)]
			} else {
				for k := 0; k < n; k++ {
					v := float64(sampleBits(data, row, x*n+k, bpc))
					comp[k] = dr[2*k] + v*(dr[2*k+1]-dr[2*k])/maxv
				}
				c[0], c[1], c[2] = cs.rgb(comp)
			}
			dst[3*x], dst[3*x+1], dst[3*x+2] = c[0], c[1], c[2]
		}
	}}
}

// sampleBits reads sample i of a row of packed bpc-bit samples.
func sampleBits(data []byte, row, i, bpc int) int {
	switch bpc {
	case 8:
		if row+i < len(data) {
			return int(data[row+i])
		}
	case 16:
		if j := row + 2*i; j+1 < len(data) {
			return int(data[j])<<8 | int(data[j+1])
		}
	default:
		bit := i * bpc
		j := row + bit/8
		if j < len(data) {
			return int(data[j]>>(8-uint(bit%8)-uint(bpc))) & (1<<uint(bpc) - 1)
		}
	}
	return 0
}

// imageSource reads a decoded image as RGB rows.
func imageSource(img image.Image) *source {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return nil
	}
	src := &source{w: w, h: h, chans: 3}
	switch m := img.(type) {
	case *image.Gray:
		src.row = func(y int, dst []byte) {
			for x, v := range m.Pix[y*m.Stride : y*m.Stride+w] {
				dst[3*x], dst[3*x+1], dst[3*x+2] = v, v, v
			}
		}
	case *image.YCbCr:
		src.row = func(y int, dst []byte) {
			for x := 0; x < w; x++ {
				yy := m.Y[m.YOffset(b.Min.X+x, b.Min.Y+y)]
				ci := m.COffset(b.Min.X+x, b.Min.Y+y)
				dst[3*x], dst[3*x+1], dst[3*x+2] = ycc(yy, m.Cb[ci], m.Cr[ci])
			}
		}
	case *image.CMYK:
		src.row = func(y int, dst []byte) {
			row := m.Pix[y*m.Stride:]
			for x := 0; x < w; x++ {
				c, mm, yy, k := float64(row[4*x])/255, float64(row[4*x+1])/255, float64(row[4*x+2])/255, float64(row[4*x+3])/255
				dst[3*x], dst[3*x+1], dst[3*x+2] = to8((1-c)*(1-k)), to8((1-mm)*(1-k)), to8((1-yy)*(1-k))
			}
		}
	default:
		src.row = func(y int, dst []byte) {
			for x := 0; x < w; x++ {
				r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				dst[3*x], dst[3*x+1], dst[3*x+2] = uint8(r>>8), uint8(g>>8), uint8(bl>>8)
			}
		}
	}
	return src
}

// ycc converts JPEG YCbCr to RGB.
func ycc(y, cb, cr uint8) (uint8, uint8, uint8) {
	yy := float64(y)
	b, r := float64(cb)-128, float64(cr)-128
	c := func(v float64) uint8 {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v + 0.5)
	}
	return c(yy + 1.402*r), c(yy - 0.344136*b - 0.714136*r), c(yy + 1.772*b)
}

// unblend undoes the pre-blending of an image with the matte colour its
// soft mask names (§11.6.5.3): c = m + (c' - m) / alpha. Pre-blended
// samples average linearly, so it applies as well to the image reduced
// to the size it is shown at.
func (rd *renderer) unblend(s *pdf.Stream, res pdf.Dict, px *pixels) {
	r := rd.r
	sm := r.Stream(s.Dict["SMask"])
	if sm == nil {
		return
	}
	matte := r.Numbers(sm.Dict["Matte"])
	cs := rd.colorSpaceOf(s.Dict["ColorSpace"], res, 0)
	if cs.kind == csIndexed && cs.base != nil {
		cs = cs.base
	}
	if len(matte) == 0 || len(matte) != cs.n || cs.pattern {
		return
	}
	mr, mg, mb := cs.rgb(matte)
	m := [3]int{int(mr), int(mg), int(mb)}
	for i, a := range px.alpha {
		if a == 0 || a == 255 {
			continue
		}
		for k := 0; k < 3; k++ {
			c := &px.rgb[3*i+k]
			v := float64(m[k]) + float64(int(*c)-m[k])*255/float64(a)
			*c = uint8(max(0, min(255, math.Round(v))))
		}
	}
}

// mask returns the transparency of an image: its soft mask (SMask), its
// explicit mask (an image mask) or its colour key mask (§11.6.5.3,
// §8.9.6), as alpha rows; nil when it is opaque.
func (rd *renderer) mask(s *pdf.Stream, res pdf.Dict, nw, nh int) *source {
	r := rd.r
	if sm := r.Stream(s.Dict["SMask"]); sm != nil {
		mw, mh := r.Int(sm.Dict["Width"], 0), r.Int(sm.Dict["Height"], 0)
		if !imageSize(mw, mh) {
			return nil
		}
		g, _ := rd.decodeImage(sm, nil, mw, mh, min(mw, nw), min(mh, nh))
		if g == nil {
			return nil
		}
		line := make([]byte, 3*g.w)
		return &source{w: g.w, h: g.h, chans: 1, row: func(y int, dst []byte) {
			g.row(y, line)
			for x := range dst {
				dst[x] = line[3*x]
			}
		}}
	}
	switch m := r.Resolve(s.Dict["Mask"]).(type) {
	case *pdf.Stream:
		mw, mh := r.Int(m.Dict["Width"], 0), r.Int(m.Dict["Height"], 0)
		if imageSize(mw, mh) {
			// An explicit mask shows the image where the stencil would
			// paint.
			return rd.stencil(m, mw, mh)
		}
	case pdf.Array:
		return rd.colorKey(s, res, r.Numbers(m))
	}
	return nil
}

// colorKey masks out the samples whose components all lie within the
// ranges of a colour key mask (§8.9.6.4), compared before decoding.
func (rd *renderer) colorKey(s *pdf.Stream, res pdf.Dict, ranges []float64) *source {
	r := rd.r
	w, h := r.Int(s.Dict["Width"], 0), r.Int(s.Dict["Height"], 0)
	dec, err := r.DecodeStream(s)
	if (err != nil && len(dec.Data) == 0) || dec.Remaining != "" {
		return nil
	}
	cs := rd.colorSpaceOf(s.Dict["ColorSpace"], res, 0)
	n := cs.n
	bpc := r.Int(s.Dict["BitsPerComponent"], 8)
	if n == 0 || len(ranges) < 2*n || (bpc != 1 && bpc != 2 && bpc != 4 && bpc != 8 && bpc != 16) {
		return nil
	}
	stride := (w*n*bpc + 7) / 8
	data := dec.Data
	return &source{w: w, h: h, chans: 1, row: func(y int, dst []byte) {
		row := y * stride
		for x := 0; x < w; x++ {
			in := true
			for k := 0; k < n && in; k++ {
				v := float64(sampleBits(data, row, x*n+k, bpc))
				in = v >= ranges[2*k] && v <= ranges[2*k+1]
			}
			dst[x] = 255
			if in {
				dst[x] = 0
			}
		}
	}}
}

// gridFit moves the edges of an image placed square to the pixel grid
// outwards to whole pixels, so that it is drawn sharp, every pixel it
// touches is covered, and images placed side by side meet without
// seams. Edges within a hundredth of a pixel of a boundary stay on it.
func gridFit(m raster.Matrix) raster.Matrix {
	fit := func(o, l float64) (float64, float64) {
		a, b := o, o+l
		if b < a {
			a, b = b, a
		}
		const eps = 0.01
		ra, rb := math.Floor(a+eps), math.Ceil(b-eps)
		if rb <= ra { // thinner than a pixel: keep it one pixel wide
			rb = ra + 1
		}
		if l < 0 {
			return rb, ra - rb
		}
		return ra, rb - ra
	}
	const eps = 1e-6
	switch {
	case math.Abs(m[1]) < eps && math.Abs(m[2]) < eps:
		m[4], m[0] = fit(m[4], m[0])
		m[5], m[3] = fit(m[5], m[3])
	case math.Abs(m[0]) < eps && math.Abs(m[3]) < eps:
		m[4], m[2] = fit(m[4], m[2])
		m[5], m[1] = fit(m[5], m[1])
	}
	return m
}

// sample returns the colour at (sx, sy) in pixel coordinates, by
// bilinear interpolation.
func (p *pixels) sample(sx, sy float64) (uint8, uint8, uint8, uint8) {
	x0, y0 := int(math.Floor(sx)), int(math.Floor(sy))
	fx, fy := sx-float64(x0), sy-float64(y0)
	cl := func(v, n int) int { return max(0, min(v, n-1)) }
	xa, xb, ya, yb := cl(x0, p.w), cl(x0+1, p.w), cl(y0, p.h), cl(y0+1, p.h)
	var out [3]float64
	for k := 0; k < 3; k++ {
		at := func(x, y int) float64 { return float64(p.rgb[3*(y*p.w+x)+k]) }
		top := at(xa, ya)*(1-fx) + at(xb, ya)*fx
		bot := at(xa, yb)*(1-fx) + at(xb, yb)*fx
		out[k] = top*(1-fy) + bot*fy
	}
	a := uint8(255)
	if p.alpha != nil {
		a = p.sampleAlpha(sx, sy)
	}
	return uint8(out[0] + 0.5), uint8(out[1] + 0.5), uint8(out[2] + 0.5), a
}

func (p *pixels) sampleAlpha(sx, sy float64) uint8 {
	x0, y0 := int(math.Floor(sx)), int(math.Floor(sy))
	fx, fy := sx-float64(x0), sy-float64(y0)
	cl := func(v, n int) int { return max(0, min(v, n-1)) }
	xa, xb, ya, yb := cl(x0, p.w), cl(x0+1, p.w), cl(y0, p.h), cl(y0+1, p.h)
	at := func(x, y int) float64 { return float64(p.alpha[y*p.w+x]) }
	top := at(xa, ya)*(1-fx) + at(xb, ya)*fx
	bot := at(xa, yb)*(1-fx) + at(xb, yb)*fx
	return uint8(top*(1-fy) + bot*fy + 0.5)
}

// ---- inline images (§8.9.7) ----

var inlineKeys = map[pdf.Name]pdf.Name{
	"BPC": "BitsPerComponent", "CS": "ColorSpace", "D": "Decode", "DP": "DecodeParms", "F": "Filter",
	"H": "Height", "IM": "ImageMask", "I": "Interpolate", "W": "Width", "L": "Length",
}

var inlineValues = map[pdf.Name]pdf.Name{
	"G": "DeviceGray", "RGB": "DeviceRGB", "CMYK": "DeviceCMYK", "I": "Indexed",
	"AHx": "ASCIIHexDecode", "A85": "ASCII85Decode", "LZW": "LZWDecode", "Fl": "FlateDecode",
	"RL": "RunLengthDecode", "CCF": "CCITTFaxDecode", "DCT": "DCTDecode",
}

func (rd *renderer) inlineImage(p *pdf.Parser, res pdf.Dict) {
	d := pdf.Dict{}
	for {
		o, err := p.ParseObject()
		if err != nil {
			return
		}
		if kw, ok := o.(pdf.Keyword); ok {
			if kw == "ID" {
				break
			}
			continue
		}
		k, ok := o.(pdf.Name)
		if !ok {
			continue
		}
		v, err := p.ParseObject()
		if err != nil {
			return
		}
		if full, ok := inlineKeys[k]; ok {
			k = full
		}
		switch x := v.(type) {
		case pdf.Name:
			if full, ok := inlineValues[x]; ok {
				v = full
			}
		case pdf.Array:
			for i, e := range x {
				if n, ok := e.(pdf.Name); ok {
					if full, ok := inlineValues[n]; ok {
						x[i] = full
					}
				}
			}
		}
		d[k] = v
	}
	if p.Pos < len(p.B) {
		p.Pos++ // the white space after ID
	}
	start := p.Pos
	end := findEI(p.B, start)
	data := p.B[start:end]
	p.Pos = min(end+2, len(p.B))
	if rd.hidden == 0 {
		rd.drawImage(&pdf.Stream{Dict: d, Raw: data}, res)
	}
}

func findEI(b []byte, from int) int {
	for i := from; i+1 < len(b); {
		k := bytes.Index(b[i:], []byte("EI"))
		if k < 0 {
			return len(b)
		}
		at := i + k
		before := at == 0 || pdf.IsWhite(b[at-1])
		after := at+2 >= len(b) || pdf.IsWhite(b[at+2])
		if before && after {
			e := at
			if e > from && pdf.IsWhite(b[e-1]) {
				e--
			}
			return e
		}
		i = at + 2
	}
	return len(b)
}

// jpxBudget bounds the memory one JPEG 2000 image may take to decode; a
// larger one is decoded at a lower resolution.
const jpxBudget = 160 << 20

// jpxImage decodes a JPEG 2000 image (§7.4.9) at the lowest resolution
// that still covers nw x nh. A colour space in the image dictionary
// overrides the one the file declares, and SMaskInData asks for the
// file's opacity channel as the image's soft mask.
func (rd *renderer) jpxImage(s *pdf.Stream, res pdf.Dict, data []byte, nw, nh int) (*source, *source) {
	if w, h, _, err := jpx.Config(data); err != nil || !imageSize(w, h) {
		return nil, nil
	}
	var cs *colorSpace
	if o := s.Dict["ColorSpace"]; o != nil {
		cs = rd.colorSpaceOf(o, res, 0)
	}
	// An Indexed colour space takes the coded samples as indices.
	img, err := jpx.Decode(data, jpx.Options{MinWidth: nw, MinHeight: nh, MaxBytes: jpxBudget,
		Indices: cs != nil && cs.kind == csIndexed})
	if err != nil {
		return nil, nil
	}
	switch {
	case cs != nil:
	case img.Space == jpx.SpaceGray || img.Comps < 3:
		cs = deviceGray
	case img.Space == jpx.SpaceCMYK || (img.Space != jpx.SpaceRGB && img.Comps == 4):
		cs = deviceCMYK
	default:
		cs = deviceRGB
	}
	if cs.pattern || cs.n > img.Comps {
		return nil, nil
	}
	w, h := img.Width, img.Height
	pix := img.Pix
	if img.Comps != cs.n {
		// Channels past the colour space's are not colour.
		pix = make([]byte, w*h*cs.n)
		for i := 0; i < w*h; i++ {
			copy(pix[i*cs.n:i*cs.n+cs.n], img.Pix[i*img.Comps:])
		}
	}
	if img.Alpha != nil && img.Premultiplied {
		for i, a := range img.Alpha {
			for k := 0; k < cs.n; k++ {
				if a == 0 {
					pix[i*cs.n+k] = 0
				} else {
					pix[i*cs.n+k] = byte(min(255, int(pix[i*cs.n+k])*255/int(a)))
				}
			}
		}
	}
	src := samples(pix, cs, 8, nil, w, h)
	if img.Alpha == nil || rd.r.Int(s.Dict["SMaskInData"], 0) == 0 {
		return src, nil
	}
	alpha := img.Alpha
	return src, &source{w: w, h: h, chans: 1, row: func(y int, dst []byte) {
		copy(dst, alpha[y*w:y*w+w])
	}}
}
