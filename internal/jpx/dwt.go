package jpx

// Inverse discrete wavelet transforms (Annex F). A tile-component's
// coefficients sit in one buffer: each resolution's lower resolution in
// its top-left corner, its HL subband to the right, LH below and HH
// below right. Each level interleaves those four quadrants and lifts
// them into the next resolution in place.

// Lifting constants of the irreversible 9-7 filter (Table F.4).
const (
	liftA = -1.586134342059924
	liftB = -0.052980118572961
	liftG = 0.882911075530934
	liftD = 0.443506852043971
	liftK = 1.230174104914001
)

// strip is how many columns a vertical pass lifts together.
const strip = 16

// levelDims gives the size of each resolution of a tile-component up to
// and including top, and the parity of its origin.
type levelDims struct {
	w, h   int
	x0, y0 int
}

func dims(tc *tileComp, top int) []levelDims {
	d := make([]levelDims, top+1)
	for r := 0; r <= top; r++ {
		res := tc.res[r]
		d[r] = levelDims{w: res.x1 - res.x0, h: res.y1 - res.y0, x0: res.x0, y0: res.y0}
	}
	return d
}

// idwtInt runs the reversible 5-3 synthesis over levels 1..top of buf
// (stride wide).
func idwtInt(buf []int32, stride int, lv []levelDims) {
	var tmp []int32
	for r := 1; r < len(lv); r++ {
		w, h, x0, y0 := lv[r].w, lv[r].h, lv[r].x0, lv[r].y0
		if w == 0 || h == 0 {
			continue
		}
		lw, lh := lv[r-1].w, lv[r-1].h
		if cap(tmp) < max(w, h)*strip {
			tmp = make([]int32, max(w, h)*strip)
		}
		// Rows.
		for y := 0; y < h; y++ {
			row := buf[y*stride : y*stride+w]
			t := tmp[:w]
			interleave(t, row, lw, x0&1)
			lift53(t, x0&1, 1, w)
			copy(row, t)
		}
		// Columns, strip by strip.
		for cx := 0; cx < w; cx += strip {
			n := min(strip, w-cx)
			t := tmp[:h*n]
			for y := 0; y < h; y++ {
				ty := deinterleaved(y, lh, y0&1)
				copy(t[ty*n:ty*n+n], buf[y*stride+cx:y*stride+cx+n])
			}
			lift53(t, y0&1, n, h)
			for y := 0; y < h; y++ {
				copy(buf[y*stride+cx:y*stride+cx+n], t[y*n:y*n+n])
			}
		}
	}
}

// idwtFloat runs the irreversible 9-7 synthesis.
func idwtFloat(buf []float32, stride int, lv []levelDims) {
	var tmp []float32
	for r := 1; r < len(lv); r++ {
		w, h, x0, y0 := lv[r].w, lv[r].h, lv[r].x0, lv[r].y0
		if w == 0 || h == 0 {
			continue
		}
		lw, lh := lv[r-1].w, lv[r-1].h
		if cap(tmp) < max(w, h)*strip {
			tmp = make([]float32, max(w, h)*strip)
		}
		for y := 0; y < h; y++ {
			row := buf[y*stride : y*stride+w]
			t := tmp[:w]
			interleave(t, row, lw, x0&1)
			lift97(t, x0&1, 1, w)
			copy(row, t)
		}
		for cx := 0; cx < w; cx += strip {
			n := min(strip, w-cx)
			t := tmp[:h*n]
			for y := 0; y < h; y++ {
				ty := deinterleaved(y, lh, y0&1)
				copy(t[ty*n:ty*n+n], buf[y*stride+cx:y*stride+cx+n])
			}
			lift97(t, y0&1, n, h)
			for y := 0; y < h; y++ {
				copy(buf[y*stride+cx:y*stride+cx+n], t[y*n:y*n+n])
			}
		}
	}
}

// deinterleaved returns where sample i of a quadrant-ordered line (nl
// low samples first, then the high ones) goes in the interleaved line
// whose first sample has parity par (0: a low sample).
func deinterleaved(i, nl, par int) int {
	if i < nl {
		return 2*i + par
	}
	return 2*(i-nl) + 1 - par
}

func interleave[T int32 | float32](dst, src []T, nl, par int) {
	for i, v := range src {
		dst[deinterleaved(i, nl, par)] = v
	}
}

// mirror reflects index i into [0, n) by whole-sample symmetric
// extension.
func mirror(i, n int) int {
	if n == 1 {
		return 0
	}
	for i < 0 || i >= n {
		if i < 0 {
			i = -i
		}
		if i >= n {
			i = 2*(n-1) - i
		}
	}
	return i
}

// lift53 lifts a line of n samples (each m wide: m columns lifted
// together) whose first sample has parity par.
func lift53(x []int32, par, m, n int) {
	if n == 1 {
		if par == 1 {
			for k := 0; k < m; k++ {
				x[k] /= 2
			}
		}
		return
	}
	// Even (low) samples: X(2n) -= floor((X(2n-1) + X(2n+1) + 2) / 4).
	for i := par; i < n; i += 2 {
		a, b := mirror(i-1, n)*m, mirror(i+1, n)*m
		row := x[i*m : i*m+m]
		for k := range row {
			row[k] -= (x[a+k] + x[b+k] + 2) >> 2
		}
	}
	// Odd (high) samples: X(2n+1) += floor((X(2n) + X(2n+2)) / 2).
	for i := 1 - par; i < n; i += 2 {
		a, b := mirror(i-1, n)*m, mirror(i+1, n)*m
		row := x[i*m : i*m+m]
		for k := range row {
			row[k] += (x[a+k] + x[b+k]) >> 1
		}
	}
}

// lift97 lifts like lift53 with the 9-7 filter.
func lift97(x []float32, par, m, n int) {
	if n == 1 {
		if par == 1 {
			for k := 0; k < m; k++ {
				x[k] /= 2
			}
		}
		return
	}
	for i := 0; i < n; i++ {
		row := x[i*m : i*m+m]
		f := float32(liftK)
		if (i+par)&1 == 1 {
			f = 1 / liftK
		}
		for k := range row {
			row[k] *= f
		}
	}
	step := func(start int, c float32) {
		for i := start; i < n; i += 2 {
			a, b := mirror(i-1, n)*m, mirror(i+1, n)*m
			row := x[i*m : i*m+m]
			for k := range row {
				row[k] -= c * (x[a+k] + x[b+k])
			}
		}
	}
	step(par, liftD)
	step(1-par, liftG)
	step(par, liftB)
	step(1-par, liftA)
}
