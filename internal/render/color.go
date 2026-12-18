package render

import (
	"math"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// colorSpace converts colour components to RGB (ISO 32000-2 §8.6).
type colorSpace struct {
	n       int // components
	kind    csKind
	base    *colorSpace // Indexed, Separation, DeviceN, ICC alternate
	lookup  []byte      // Indexed
	hival   int
	tint    *function // Separation, DeviceN
	none    bool      // Separation /None: paints nothing
	names   []string  // Separation, DeviceN: the colourants
	white   [3]float64
	pattern bool
}

type csKind uint8

const (
	csGray csKind = iota
	csRGB
	csCMYK
	csLab
	csIndexed
	csTint // Separation, DeviceN
)

var (
	deviceGray = &colorSpace{n: 1, kind: csGray}
	deviceRGB  = &colorSpace{n: 3, kind: csRGB}
	deviceCMYK = &colorSpace{n: 4, kind: csCMYK}
)

// initial returns a colour space's initial colour (§8.6.5).
func (cs *colorSpace) initial() []float64 {
	switch {
	case cs.kind == csCMYK:
		return []float64{0, 0, 0, 1}
	case cs.kind == csLab:
		return []float64{0, 0, 0}
	case cs.kind == csTint:
		v := make([]float64, cs.n)
		for i := range v {
			v[i] = 1
		}
		return v
	}
	return make([]float64, cs.n)
}

func clamp01(v float64) float64 {
	if v != v || v < 0 {
		return 0
	}
	return math.Min(v, 1)
}

func to8(v float64) uint8 { return uint8(clamp01(v)*255 + 0.5) }

// rgb converts components to RGB.
func (cs *colorSpace) rgb(c []float64) (uint8, uint8, uint8) {
	at := func(i int) float64 {
		if i < len(c) {
			return c[i]
		}
		return 0
	}
	switch cs.kind {
	case csGray:
		g := to8(at(0))
		return g, g, g
	case csRGB:
		return to8(at(0)), to8(at(1)), to8(at(2))
	case csCMYK:
		cc, m, y, k := clamp01(at(0)), clamp01(at(1)), clamp01(at(2)), clamp01(at(3))
		return to8((1 - cc) * (1 - k)), to8((1 - m) * (1 - k)), to8((1 - y) * (1 - k))
	case csLab:
		return labRGB(at(0), at(1), at(2), cs.white)
	case csIndexed:
		i := int(math.Round(at(0)))
		i = max(0, min(i, cs.hival))
		bn := cs.base.n
		comp := make([]float64, bn)
		for k := 0; k < bn; k++ {
			if j := i*bn + k; j < len(cs.lookup) {
				comp[k] = float64(cs.lookup[j]) / 255
			}
		}
		if cs.base.kind == csLab { // Lab lookups hold the components' ranges
			comp[0] *= 100
			comp[1], comp[2] = comp[1]*200-100, comp[2]*200-100
		}
		return cs.base.rgb(comp)
	case csTint:
		if cs.tint == nil || cs.base == nil {
			g := to8(1 - at(0))
			return g, g, g
		}
		return cs.base.rgb(cs.tint.eval(c, cs.base.n))
	}
	return 0, 0, 0
}

// labRGB converts CIE L*a*b* to sRGB with the given white point.
func labRGB(l, a, b float64, white [3]float64) (uint8, uint8, uint8) {
	if white[1] == 0 {
		white = [3]float64{0.9505, 1, 1.089}
	}
	fy := (l + 16) / 116
	fx, fz := fy+a/500, fy-b/200
	inv := func(t float64) float64 {
		if t > 6.0/29 {
			return t * t * t
		}
		return 3 * (6.0 / 29) * (6.0 / 29) * (t - 4.0/29)
	}
	x, y, z := white[0]*inv(fx), white[1]*inv(fy), white[2]*inv(fz)
	r := 3.2406*x - 1.5372*y - 0.4986*z
	g := -0.9689*x + 1.8758*y + 0.0415*z
	bl := 0.0557*x - 0.2040*y + 1.0570*z
	gamma := func(v float64) float64 {
		if v <= 0.0031308 {
			return 12.92 * v
		}
		return 1.055*math.Pow(v, 1/2.4) - 0.055
	}
	return to8(gamma(r)), to8(gamma(g)), to8(gamma(bl))
}

// colorSpaceOf resolves a colour space object (a name, or an array).
func (rd *renderer) colorSpaceOf(o pdf.Object, res pdf.Dict, depth int) *colorSpace {
	r := rd.r
	o = r.Resolve(o)
	if depth > 8 {
		return deviceGray
	}
	if n, ok := o.(pdf.Name); ok {
		switch n {
		case "DeviceGray", "G", "CalGray":
			return deviceGray
		case "DeviceRGB", "RGB", "CalRGB":
			return deviceRGB
		case "DeviceCMYK", "CMYK":
			return deviceCMYK
		case "Pattern":
			return &colorSpace{n: 0, pattern: true}
		}
		if cs := r.Dict(res["ColorSpace"])[n]; cs != nil {
			return rd.colorSpaceOf(cs, res, depth+1)
		}
		return deviceGray
	}
	a, ok := o.(pdf.Array)
	if !ok || len(a) == 0 {
		return deviceGray
	}
	switch r.Name(a[0]) {
	case "DeviceGray", "CalGray", "G":
		return deviceGray
	case "DeviceRGB", "CalRGB", "RGB":
		return deviceRGB
	case "DeviceCMYK", "CMYK":
		return deviceCMYK
	case "Lab":
		cs := &colorSpace{n: 3, kind: csLab}
		if len(a) > 1 {
			if w := r.Numbers(r.Dict(a[1])["WhitePoint"]); len(w) == 3 {
				cs.white = [3]float64{w[0], w[1], w[2]}
			}
		}
		return cs
	case "ICCBased":
		if len(a) < 2 {
			return deviceRGB
		}
		s := r.Stream(a[1])
		if s == nil {
			return deviceRGB
		}
		if alt := s.Dict["Alternate"]; alt != nil {
			return rd.colorSpaceOf(alt, res, depth+1)
		}
		switch r.Int(s.Dict["N"], 3) {
		case 1:
			return deviceGray
		case 4:
			return deviceCMYK
		}
		return deviceRGB
	case "Indexed", "I":
		if len(a) < 4 {
			return deviceGray
		}
		cs := &colorSpace{n: 1, kind: csIndexed, base: rd.colorSpaceOf(a[1], res, depth+1), hival: r.Int(a[2], 0)}
		switch l := r.Resolve(a[3]).(type) {
		case pdf.String:
			cs.lookup = []byte(l)
		case *pdf.Stream:
			if res, err := r.DecodeStream(l); err == nil || len(res.Data) > 0 {
				cs.lookup = res.Data
			}
		}
		return cs
	case "Separation":
		if len(a) < 4 {
			return deviceGray
		}
		cs := &colorSpace{n: 1, kind: csTint, base: rd.colorSpaceOf(a[2], res, depth+1), tint: rd.functionOf(a[3], 0),
			names: []string{string(r.Name(a[1]))}}
		switch r.Name(a[1]) {
		case "None":
			cs.none = true
		case "All":
			cs.tint = nil // all colorants: shown as darkness
		}
		return cs
	case "DeviceN":
		if len(a) < 4 {
			return deviceGray
		}
		cs := &colorSpace{n: max(1, len(r.Array(a[1]))), kind: csTint, base: rd.colorSpaceOf(a[2], res, depth+1),
			tint: rd.functionOf(a[3], 0)}
		for _, n := range r.Array(a[1]) {
			cs.names = append(cs.names, string(r.Name(n)))
		}
		return cs
	case "Pattern":
		cs := &colorSpace{pattern: true}
		if len(a) > 1 {
			cs.base = rd.colorSpaceOf(a[1], res, depth+1)
			cs.n = cs.base.n
		}
		return cs
	}
	return deviceGray
}

// ---- functions (§7.10) ----

type function struct {
	typ    int
	domain []float64
	rng    []float64
	// Type 0: sampled.
	size    []int
	bps     int
	encode  []float64
	decode  []float64
	samples []float64 // normalised 0..1, outputs per sample point
	nout    int
	// Type 2: exponential.
	c0, c1 []float64
	n      float64
	// Type 3: stitching.
	fns    []*function
	bounds []float64
	// Type 4: PostScript calculator.
	prog []psOp
	// A list of one-output functions (an array of functions).
	parts []*function
}

func (rd *renderer) functionOf(o pdf.Object, depth int) *function {
	r := rd.r
	if depth > 6 {
		return nil
	}
	if a, ok := r.Resolve(o).(pdf.Array); ok {
		f := &function{typ: -1}
		for _, e := range a {
			if g := rd.functionOf(e, depth+1); g != nil {
				f.parts = append(f.parts, g)
			}
		}
		return f
	}
	var d pdf.Dict
	var data []byte
	switch v := r.Resolve(o).(type) {
	case pdf.Dict:
		d = v
	case *pdf.Stream:
		d = v.Dict
		if res, err := r.DecodeStream(v); err == nil || len(res.Data) > 0 {
			data = res.Data
		}
	default:
		return nil
	}
	f := &function{typ: r.Int(d["FunctionType"], -2), domain: r.Numbers(d["Domain"]), rng: r.Numbers(d["Range"])}
	switch f.typ {
	case 0:
		for _, s := range r.Numbers(d["Size"]) {
			f.size = append(f.size, max(1, int(s)))
		}
		f.bps = r.Int(d["BitsPerSample"], 8)
		f.encode, f.decode = r.Numbers(d["Encode"]), r.Numbers(d["Decode"])
		f.nout = len(f.rng) / 2
		total := f.nout
		for _, s := range f.size {
			total *= s
			if total > 1<<22 {
				return nil
			}
		}
		if f.nout == 0 || len(f.size) == 0 || f.bps <= 0 || f.bps > 32 {
			return nil
		}
		f.samples = make([]float64, total)
		maxv := math.Pow(2, float64(f.bps)) - 1
		bit := 0
		for i := range f.samples {
			var v uint64
			for k := 0; k < f.bps; k++ {
				byteI := (bit + k) / 8
				if byteI >= len(data) {
					break
				}
				v = v<<1 | uint64(data[byteI]>>(7-uint((bit+k)%8))&1)
			}
			bit += f.bps
			f.samples[i] = float64(v) / maxv
		}
	case 2:
		f.c0, f.c1 = r.Numbers(d["C0"]), r.Numbers(d["C1"])
		if len(f.c0) == 0 {
			f.c0 = []float64{0}
		}
		if len(f.c1) == 0 {
			f.c1 = []float64{1}
		}
		f.n = r.Num(d["N"], 1)
	case 3:
		for _, e := range r.Array(d["Functions"]) {
			f.fns = append(f.fns, rd.functionOf(e, depth+1))
		}
		f.bounds, f.encode = r.Numbers(d["Bounds"]), r.Numbers(d["Encode"])
	case 4:
		f.prog = parsePS(data)
	default:
		return nil
	}
	return f
}

// eval evaluates f at in, returning n outputs at least (padded with 0).
func (f *function) eval(in []float64, n int) []float64 {
	out := f.evalRaw(in)
	for len(out) < n {
		out = append(out, 0)
	}
	return out
}

func (f *function) evalRaw(in []float64) []float64 {
	if f == nil {
		return nil
	}
	if f.typ == -1 {
		var out []float64
		for _, p := range f.parts {
			out = append(out, p.evalRaw(in)...)
		}
		return out
	}
	x := append([]float64(nil), in...)
	for i := range x {
		if 2*i+1 < len(f.domain) {
			x[i] = math.Max(f.domain[2*i], math.Min(f.domain[2*i+1], x[i]))
		}
	}
	var out []float64
	switch f.typ {
	case 0:
		out = f.sampled(x)
	case 2:
		t := 0.0
		if len(x) > 0 {
			t = x[0]
		}
		p := math.Pow(t, f.n)
		out = make([]float64, len(f.c0))
		for i := range out {
			c1 := 1.0
			if i < len(f.c1) {
				c1 = f.c1[i]
			}
			out[i] = f.c0[i] + p*(c1-f.c0[i])
		}
	case 3:
		t := 0.0
		if len(x) > 0 {
			t = x[0]
		}
		k := 0
		for k < len(f.bounds) && t >= f.bounds[k] {
			k++
		}
		if k >= len(f.fns) {
			return nil
		}
		lo, hi := 0.0, 1.0
		if len(f.domain) >= 2 {
			lo, hi = f.domain[0], f.domain[1]
		}
		if k > 0 {
			lo = f.bounds[k-1]
		}
		if k < len(f.bounds) {
			hi = f.bounds[k]
		}
		e0, e1 := 0.0, 1.0
		if 2*k+1 < len(f.encode) {
			e0, e1 = f.encode[2*k], f.encode[2*k+1]
		}
		u := e0
		if hi != lo {
			u = e0 + (t-lo)*(e1-e0)/(hi-lo)
		}
		out = f.fns[k].evalRaw([]float64{u})
	case 4:
		out = runPS(f.prog, x)
	}
	for i := range out {
		if 2*i+1 < len(f.rng) {
			out[i] = math.Max(f.rng[2*i], math.Min(f.rng[2*i+1], out[i]))
		}
	}
	return out
}

// sampled interpolates a type 0 function (multilinear in each input).
func (f *function) sampled(x []float64) []float64 {
	m := len(f.size)
	idx := make([]float64, m)
	for i := 0; i < m; i++ {
		xi := 0.0
		if i < len(x) {
			xi = x[i]
		}
		d0, d1 := 0.0, 1.0
		if 2*i+1 < len(f.domain) {
			d0, d1 = f.domain[2*i], f.domain[2*i+1]
		}
		e0, e1 := 0.0, float64(f.size[i]-1)
		if 2*i+1 < len(f.encode) {
			e0, e1 = f.encode[2*i], f.encode[2*i+1]
		}
		e := e0
		if d1 != d0 {
			e = e0 + (xi-d0)*(e1-e0)/(d1-d0)
		}
		idx[i] = math.Max(0, math.Min(float64(f.size[i]-1), e))
	}
	out := make([]float64, f.nout)
	// Interpolate over the 2^m corners (m is small in practice).
	corners := 1 << min(m, 8)
	for c := 0; c < corners; c++ {
		w := 1.0
		off := 0
		stride := f.nout
		for i := 0; i < m; i++ {
			lo := math.Floor(idx[i])
			frac := idx[i] - lo
			p := int(lo)
			if c>>i&1 == 1 {
				if p+1 < f.size[i] {
					p++
				}
				w *= frac
			} else {
				w *= 1 - frac
			}
			off += p * stride
			stride *= f.size[i]
		}
		if w == 0 {
			continue
		}
		for o := 0; o < f.nout; o++ {
			if off+o < len(f.samples) {
				out[o] += w * f.samples[off+o]
			}
		}
	}
	for o := range out {
		d0, d1 := 0.0, 1.0
		if 2*o+1 < len(f.decode) {
			d0, d1 = f.decode[2*o], f.decode[2*o+1]
		} else if 2*o+1 < len(f.rng) {
			d0, d1 = f.rng[2*o], f.rng[2*o+1]
		}
		out[o] = d0 + out[o]*(d1-d0)
	}
	return out
}
