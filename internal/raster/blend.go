package raster

import "math"

// BlendMode is how painted colour combines with the colour beneath it
// (ISO 32000-2 §11.3.5).
type BlendMode uint8

// The blend modes.
const (
	Normal BlendMode = iota
	Multiply
	Screen
	Overlay
	Darken
	Lighten
	ColorDodge
	ColorBurn
	HardLight
	SoftLight
	Difference
	Exclusion
	Hue
	Saturation
	Color
	Luminosity
)

var blendNames = map[string]BlendMode{
	"Normal": Normal, "Compatible": Normal, "Multiply": Multiply, "Screen": Screen,
	"Overlay": Overlay, "Darken": Darken, "Lighten": Lighten, "ColorDodge": ColorDodge,
	"ColorBurn": ColorBurn, "HardLight": HardLight, "SoftLight": SoftLight,
	"Difference": Difference, "Exclusion": Exclusion, "Hue": Hue, "Saturation": Saturation,
	"Color": Color, "Luminosity": Luminosity,
}

// BlendModeNamed returns the blend mode called name.
func BlendModeNamed(name string) (BlendMode, bool) {
	m, ok := blendNames[name]
	return m, ok
}

// blendRGB is the colour blend mode m makes of source s over backdrop b,
// each channel 0..255.
func blendRGB(m BlendMode, b []byte, sr, sg, sb uint32) (uint32, uint32, uint32) {
	cb := [3]float64{float64(b[0]) / 255, float64(b[1]) / 255, float64(b[2]) / 255}
	cs := [3]float64{float64(sr) / 255, float64(sg) / 255, float64(sb) / 255}
	var r [3]float64
	switch m {
	case Hue:
		r = setLum(setSat(cs, sat(cb)), lum(cb))
	case Saturation:
		r = setLum(setSat(cb, sat(cs)), lum(cb))
	case Color:
		r = setLum(cs, lum(cb))
	case Luminosity:
		r = setLum(cb, lum(cs))
	default:
		for i := range r {
			r[i] = separable(m, cb[i], cs[i])
		}
	}
	return u8(r[0]), u8(r[1]), u8(r[2])
}

func u8(v float64) uint32 {
	switch {
	case v <= 0:
		return 0
	case v >= 1:
		return 255
	}
	return uint32(v*255 + 0.5)
}

func separable(m BlendMode, b, s float64) float64 {
	switch m {
	case Multiply:
		return b * s
	case Screen:
		return b + s - b*s
	case Overlay:
		return hardLight(s, b)
	case Darken:
		return math.Min(b, s)
	case Lighten:
		return math.Max(b, s)
	case ColorDodge:
		switch {
		case b == 0:
			return 0
		case s >= 1:
			return 1
		}
		return math.Min(1, b/(1-s))
	case ColorBurn:
		switch {
		case b >= 1:
			return 1
		case s <= 0:
			return 0
		}
		return 1 - math.Min(1, (1-b)/s)
	case HardLight:
		return hardLight(b, s)
	case SoftLight:
		if s <= 0.5 {
			return b - (1-2*s)*b*(1-b)
		}
		d := math.Sqrt(b)
		if b <= 0.25 {
			d = ((16*b-12)*b + 4) * b
		}
		return b + (2*s-1)*(d-b)
	case Difference:
		return math.Abs(b - s)
	case Exclusion:
		return b + s - 2*b*s
	}
	return s
}

func hardLight(b, s float64) float64 {
	if s <= 0.5 {
		return b * 2 * s
	}
	t := 2*s - 1
	return b + t - b*t
}

func lum(c [3]float64) float64 { return 0.3*c[0] + 0.59*c[1] + 0.11*c[2] }

func setLum(c [3]float64, l float64) [3]float64 {
	d := l - lum(c)
	c = [3]float64{c[0] + d, c[1] + d, c[2] + d}
	l = lum(c)
	n := math.Min(c[0], math.Min(c[1], c[2]))
	x := math.Max(c[0], math.Max(c[1], c[2]))
	for i := range c {
		if n < 0 && l-n != 0 {
			c[i] = l + (c[i]-l)*l/(l-n)
		}
		if x > 1 && x-l != 0 {
			c[i] = l + (c[i]-l)*(1-l)/(x-l)
		}
	}
	return c
}

func sat(c [3]float64) float64 {
	return math.Max(c[0], math.Max(c[1], c[2])) - math.Min(c[0], math.Min(c[1], c[2]))
}

// setSat gives c saturation s, keeping the order of its channels.
func setSat(c [3]float64, s float64) [3]float64 {
	lo, mid, hi := 0, 1, 2
	if c[lo] > c[mid] {
		lo, mid = mid, lo
	}
	if c[mid] > c[hi] {
		mid, hi = hi, mid
	}
	if c[lo] > c[mid] {
		lo, mid = mid, lo
	}
	var r [3]float64
	if c[hi] > c[lo] {
		r[mid] = (c[mid] - c[lo]) * s / (c[hi] - c[lo])
		r[hi] = s
	}
	return r
}
