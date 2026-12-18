// Package jpx decodes JPEG 2000 images (ISO/IEC 15444-1): bare
// codestreams and the JP2 file format.
package jpx

import (
	"errors"
	"math"
)

// Space is the colour space an image declares.
type Space int

const (
	SpaceUnknown Space = iota // the PDF or the channel count decides
	SpaceGray
	SpaceRGB
	SpaceCMYK
	SpaceICC // see Image.ICC
)

// Image is a decoded image, 8 bits a sample.
type Image struct {
	Width, Height int
	// Comps is the number of colour samples a pixel has in Pix.
	Comps int
	Pix   []byte
	// Alpha is the opacity channel, or nil; Premultiplied says whether
	// the colour samples are premultiplied by it.
	Alpha         []byte
	Premultiplied bool
	Space         Space
	ICC           []byte
	// Reduced is how many times the image was halved in each direction
	// to give the size asked for.
	Reduced int
}

// Options steer decoding.
type Options struct {
	// MinWidth and MinHeight let the decoder stop at a lower resolution
	// that is still at least this large.
	MinWidth, MinHeight int
	// MaxPixels bounds the decoded size (default 1 << 28).
	MaxPixels int
	// MaxBytes bounds the memory decoding takes (default 256 MiB): an
	// image that would need more is decoded at a lower resolution.
	MaxBytes int
	// Indices asks for the components as they are coded, up to 255,
	// without a palette the file has: for an image whose colours an
	// index table outside the file gives.
	Indices bool
}

// ErrUnsupported is returned for valid images this decoder does not read.
var ErrUnsupported = errors.New("jpx: unsupported image")

// Config reads an image's size and number of components without
// decoding it.
func Config(b []byte) (w, h, comps int, err error) {
	info, err := container(b)
	if err != nil {
		return 0, 0, 0, err
	}
	r := &reader{b: info.code}
	if r.u16() != mSOC || r.u16() != mSIZ {
		return 0, 0, 0, errFormat
	}
	s, ok := r.segment()
	if !ok {
		return 0, 0, 0, errFormat
	}
	var hd header
	if err := parseSIZ(s, &hd); err != nil {
		return 0, 0, 0, err
	}
	return hd.x1 - hd.x0, hd.y1 - hd.y0, len(hd.comps), nil
}

// Decode decodes a JPEG 2000 image.
func Decode(b []byte, o Options) (*Image, error) {
	if o.MaxPixels <= 0 {
		o.MaxPixels = 1 << 28
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = 256 << 20
	}
	info, err := container(b)
	if err != nil {
		return nil, err
	}
	h, tiles, err := parse(info.code)
	if err != nil {
		return nil, err
	}
	// Discard the resolution levels the caller does not need.
	maxD := maxLevels
	for _, c := range h.main.cod {
		maxD = min(maxD, c.levels)
	}
	d := maxD
	for d > 0 && (ceilShift(h.x1, d)-ceilShift(h.x0, d) < o.MinWidth || ceilShift(h.y1, d)-ceilShift(h.y0, d) < o.MinHeight) {
		d--
	}
	if o.MinWidth <= 0 && o.MinHeight <= 0 {
		d = 0
	}
	// Planes and the output at one byte a sample, and the largest tile's
	// coefficients at four.
	for ; d < maxD && footprint(h, d) > o.MaxBytes; d++ {
	}
	planes := make([]*plane, len(h.comps))
	total := 0
	for c, comp := range h.comps {
		p := &plane{x0: ceilShift(ceilDiv(h.x0, comp.dx), d), y0: ceilShift(ceilDiv(h.y0, comp.dy), d)}
		p.w = ceilShift(ceilDiv(h.x1, comp.dx), d) - p.x0
		p.h = ceilShift(ceilDiv(h.y1, comp.dy), d) - p.y0
		if p.w <= 0 || p.h <= 0 {
			return nil, errFormat
		}
		total += p.w * p.h
		if total > o.MaxPixels*4 || p.w > o.MaxPixels/p.h {
			return nil, ErrUnsupported
		}
		planes[c] = p
	}
	// The output grid is the finest component's.
	h.gdx, h.gdy = h.comps[0].dx, h.comps[0].dy
	for _, c := range h.comps {
		h.gdx, h.gdy = min(h.gdx, c.dx), min(h.gdy, c.dy)
	}
	W := ceilShift(ceilDiv(h.x1, h.gdx), d) - ceilShift(ceilDiv(h.x0, h.gdx), d)
	H := ceilShift(ceilDiv(h.y1, h.gdy), d) - ceilShift(ceilDiv(h.y0, h.gdy), d)
	if W > o.MaxPixels/H {
		return nil, ErrUnsupported
	}
	for _, p := range planes {
		p.pix = make([]byte, p.w*p.h)
	}
	if o.Indices {
		info.pal = nil
	}
	// Components that index a palette keep their coded values.
	raw := make([]bool, len(h.comps))
	for c := range raw {
		raw[c] = o.Indices
	}
	if info.pal != nil {
		if info.cmap == nil {
			raw[0] = true
		}
		for _, m := range info.cmap {
			if m.typ == 1 && m.comp < len(raw) {
				raw[m.comp] = true
			}
		}
	}
	var dec t1
	decoded := 0
	for i, td := range tiles {
		if td == nil {
			continue
		}
		if err := decodeTile(h, td, i%h.ntx, i/h.ntx, d, planes, &dec, raw); err != nil {
			continue
		}
		decoded++
	}
	if decoded == 0 {
		return nil, errFormat
	}
	return assemble(h, info, planes, W, H, d)
}

// footprint estimates the bytes decoding at reduction d takes.
func footprint(h *header, d int) int {
	tw := ceilShift(min(h.tw, h.x1-h.x0), d) + 1
	th := ceilShift(min(h.th, h.y1-h.y0), d) + 1
	n := 0
	for _, c := range h.comps {
		w := ceilShift(ceilDiv(h.x1, c.dx), d) - ceilShift(ceilDiv(h.x0, c.dx), d)
		ht := ceilShift(ceilDiv(h.y1, c.dy), d) - ceilShift(ceilDiv(h.y0, c.dy), d)
		n += 2*w*ht + 4*ceilDiv(tw, c.dx)*ceilDiv(th, c.dy)
	}
	return n
}

// plane is one component at the decoded resolution.
type plane struct {
	x0, y0, w, h int
	pix          []byte
}

// decodeTile decodes one tile into the planes.
func decodeTile(h *header, td *tileData, tx, ty, d int, planes []*plane, dec *t1, raw []bool) error {
	tcs, err := geometry(h, td.p, tx, ty, d)
	if err != nil {
		return err
	}
	pk := &packets{tcs: tcs, p: td.p, data: td.data,
		tx0: max(h.tx0+tx*h.tw, h.x0), ty0: max(h.ty0+ty*h.th, h.y0)}
	switch {
	case td.ppt != nil:
		pk.hdr = &bits{b: td.ppt}
	case td.ppm != nil:
		pk.hdr = &bits{b: td.ppm}
	}
	// A truncated tile keeps what arrived before the end.
	_ = pk.run()

	nc := len(tcs)
	ints := make([][]int32, nc)
	floats := make([][]float32, nc)
	tops := make([]levelDims, nc)
	for c, tc := range tcs {
		top := tc.cod.levels - min(d, tc.cod.levels)
		lv := dims(tc, top)
		w, hh := lv[top].w, lv[top].h
		tops[c] = lv[top]
		if w <= 0 || hh <= 0 {
			continue
		}
		if tc.cod.reversible {
			ints[c] = make([]int32, w*hh)
		} else {
			floats[c] = make([]float32, w*hh)
		}
		for r := 0; r <= top; r++ {
			res := tc.res[r]
			for k, b := range res.bands {
				ox, oy := 0, 0
				if r > 0 {
					if b.kind&1 != 0 {
						ox = lv[r-1].w
					}
					if b.kind&2 != 0 {
						oy = lv[r-1].h
					}
				}
				for _, pr := range res.prec {
					if pr == nil {
						continue
					}
					for _, cb := range pr.bands[k].blocks {
						if len(cb.segs) == 0 {
							continue
						}
						last, lastSig := dec.decode(cb, b, tc.cod.style)
						cb.segs = nil
						if last < 0 {
							continue
						}
						place(dec, cb, b, tc, last, lastSig, ox+cb.x0-b.x0, oy+cb.y0-b.y0, w, ints[c], floats[c])
					}
				}
			}
		}
		if tc.cod.reversible {
			idwtInt(ints[c], w, lv)
		} else {
			idwtFloat(floats[c], w, lv)
		}
	}
	if td.p.mct && nc >= 3 && tops[0] == tops[1] && tops[1] == tops[2] {
		switch {
		case ints[0] != nil && ints[1] != nil && ints[2] != nil:
			rct(ints[0], ints[1], ints[2])
		case floats[0] != nil && floats[1] != nil && floats[2] != nil:
			ict(floats[0], floats[1], floats[2])
		}
	}
	for c, tc := range tcs {
		lt := tops[c]
		if lt.w <= 0 || lt.h <= 0 {
			continue
		}
		// A component with fewer levels than the reduction is sampled.
		step := 1 << (d - min(d, tc.cod.levels))
		store(planes[c], tc.comp, lt, step, ints[c], floats[c], raw[c])
	}
	return nil
}

// place writes a decoded code-block's coefficients into the tile buffer
// at (bx, by). Each magnitude is reconstructed at the middle of the
// interval its undecoded bit-planes leave open.
func place(t *t1, cb *codeblock, b *band, tc *tileComp, last int, lastSig bool, bx, by, stride int, ints []int32, floats []float32) {
	w, h := cb.x1-cb.x0, cb.y1-cb.y0
	roi := tc.roi
	for y := 0; y < h; y++ {
		di := (by+y)*stride + bx
		for x := 0; x < w; x++ {
			m := t.mag[y*w+x]
			if m == 0 {
				continue
			}
			f := t.flags[(y+1)*t.stride+x+1]
			p := last
			if lastSig && f&fVisit == 0 {
				p++
			}
			if roi > 0 && m >= 1<<roi {
				// A region-of-interest coefficient, scaled up by the shift.
				m >>= roi
				p = max(0, p-roi)
			}
			if ints != nil {
				v := m + int32(1<<p)>>1
				if f&fNeg != 0 {
					v = -v
				}
				ints[di+x] = v
			} else {
				v := (float32(m) + float32(int32(1)<<p)/2) * b.delta
				if f&fNeg != 0 {
					v = -v
				}
				floats[di+x] = v
			}
		}
	}
}

// rct inverts the reversible component transform (G.2).
func rct(y0, y1, y2 []int32) {
	for i := range y0 {
		g := y0[i] - (y1[i]+y2[i])>>2
		y0[i], y1[i], y2[i] = y2[i]+g, g, y1[i]+g
	}
}

// ict inverts the irreversible component transform (G.3).
func ict(y0, y1, y2 []float32) {
	for i := range y0 {
		y, cb, cr := y0[i], y1[i], y2[i]
		y0[i] = y + 1.402*cr
		y1[i] = y - 0.34413*cb - 0.71414*cr
		y2[i] = y + 1.772*cb
	}
}

// store level-shifts a tile-component, brings it to 8 bits and copies
// it into its plane.
func store(p *plane, comp component, lt levelDims, step int, ints []int32, floats []float32, indices bool) {
	// Unsigned samples were shifted down by half their range; signed ones
	// are shown the same way.
	shift := 1 << (comp.prec - 1)
	maxv := 1<<comp.prec - 1
	to8 := func(v int) byte {
		v += shift
		if v < 0 {
			v = 0
		} else if v > maxv {
			v = maxv
		}
		if comp.prec == 8 || (indices && v < 256) {
			return byte(v)
		}
		if indices {
			return 255
		}
		return byte((v*255 + maxv/2) / maxv)
	}
	ox, oy := ceilDiv(lt.x0, step)-p.x0, ceilDiv(lt.y0, step)-p.y0
	for y := 0; y < lt.h; y += step {
		py := oy + y/step
		if py < 0 || py >= p.h {
			continue
		}
		row := p.pix[py*p.w:]
		for x := 0; x < lt.w; x += step {
			px := ox + x/step
			if px < 0 || px >= p.w {
				continue
			}
			var v int
			if ints != nil {
				v = int(ints[y*lt.w+x])
			} else {
				f := float64(floats[y*lt.w+x])
				if f != f {
					f = 0
				}
				v = int(math.Floor(math.Max(-1e9, math.Min(1e9, f)) + 0.5))
			}
			row[px] = to8(v)
		}
	}
}
