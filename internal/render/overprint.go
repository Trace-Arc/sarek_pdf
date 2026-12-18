package render

import "github.com/Trace-Arc/sarek_pdf/internal/pdf"

// Overprint simulation (§8.6.7, §11.7.4.3). A page is drawn in RGB, so
// the colourants under a pixel are taken back from its colour by the
// inverse of the CMYK conversion, with all the grey in black. Painting
// with overprint sets only the colourants the colour names: in
// DeviceCMYK with overprint mode 1 the components that are not zero; in
// Separation and DeviceN the process colourants named, while spot
// colourants darken what is beneath as ink does. Other colour spaces
// paint every colourant, so overprinting does not change them.

// isPDFX reports whether the document declares a PDF/X output intent
// (§14.11.5).
func isPDFX(r *pdf.Reader) bool {
	for _, o := range r.Array(r.Catalog()["OutputIntents"]) {
		if r.Name(r.Dict(o)["S"]) == "GTS_PDFX" {
			return true
		}
	}
	return false
}

// process are the process colourants, in DeviceCMYK order.
var process = map[string]int{"Cyan": 0, "Magenta": 1, "Yellow": 2, "Black": 3}

// overprint returns how a colour c of space cs paints with overprint on,
// or nil when it paints as it would without.
func (rd *renderer) overprint(on bool, cs *colorSpace, c []float64) func([]byte) (uint32, uint32, uint32) {
	if !on || !rd.showOverprint || cs.pattern || cs.none {
		return nil
	}
	switch {
	case cs.kind == csCMYK && rd.gs.opm == 1 && len(c) >= 4:
		var src [4]float64
		var keep [4]bool
		any := false
		for i := range src {
			src[i] = clamp01(c[i])
			keep[i] = c[i] == 0
			any = any || keep[i]
		}
		if !any {
			return nil
		}
		return func(b []byte) (uint32, uint32, uint32) {
			k := cmykOf(b)
			for i := range k {
				if !keep[i] {
					k[i] = src[i]
				}
			}
			return cmykRGB(k)
		}
	case cs.kind == csTint && len(cs.names) > 0 && cs.names[0] != "All":
		// The process colourants the colour sets, and how its spot
		// colourants alone look.
		var set [4]bool
		var val [4]float64
		spots := false
		spot := make([]float64, cs.n)
		for i, n := range cs.names {
			v := 0.0
			if i < len(c) {
				v = clamp01(c[i])
			}
			if p, ok := process[n]; ok {
				set[p], val[p] = true, v
			} else if n != "None" {
				spot[i], spots = v, spots || v > 0
			}
		}
		sr, sg, sb := uint32(255), uint32(255), uint32(255)
		if spots {
			r, g, b := cs.rgb(spot)
			sr, sg, sb = uint32(r), uint32(g), uint32(b)
		}
		return func(b []byte) (uint32, uint32, uint32) {
			k := cmykOf(b)
			for i := range k {
				if set[i] {
					k[i] = val[i]
				}
			}
			r, g, bl := cmykRGB(k)
			return r * sr / 255, g * sg / 255, bl * sb / 255
		}
	}
	return nil
}

// cmykOf takes CMYK back from an RGB pixel: the inverse of the
// conversion colorSpace.rgb uses, with all the grey in black.
func cmykOf(p []byte) [4]float64 {
	r, g, b := float64(p[0])/255, float64(p[1])/255, float64(p[2])/255
	w := max(r, g, b)
	if w == 0 {
		return [4]float64{0, 0, 0, 1}
	}
	return [4]float64{1 - r/w, 1 - g/w, 1 - b/w, 1 - w}
}

func cmykRGB(k [4]float64) (uint32, uint32, uint32) {
	r, g, b := deviceCMYK.rgb(k[:])
	return uint32(r), uint32(g), uint32(b)
}
