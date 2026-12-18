package jpx

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// The fixtures were written by an independent encoder from the image
// synthetic draws, each with other coding options.

// synthetic is sample c of pixel (x, y) of the fixtures' w x h image.
func synthetic(w, h, c, x, y int) int {
	v := (x*37 + y*23 + c*71) % 256
	if (x/5+y/4)%3 == 0 {
		v = 255 - v
	}
	if c == 1 && x > w/2 {
		v = (v * 3) % 256
	}
	return v
}

func load(t testing.TB, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// psnr compares an RGB decoding with the synthetic image.
func psnr(img *Image, w, h int) float64 {
	sum := 0.0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			for c := 0; c < img.Comps; c++ {
				d := float64(int(img.Pix[(y*w+x)*img.Comps+c]) - synthetic(w, h, c, x, y))
				sum += d * d
			}
		}
	}
	mse := sum / float64(w*h*img.Comps)
	if mse == 0 {
		return math.Inf(1)
	}
	return 10 * math.Log10(255*255/mse)
}

func TestLossless(t *testing.T) {
	for _, c := range []struct {
		file string
		w, h int
	}{
		{"lossless.j2k", 41, 29},
		{"tiles.j2k", 41, 29}, // tiles, image and tile offsets
		{"rpcl.j2k", 41, 29},  // RPCL, precincts, SOP/EPH, layers
		{"modes.j2k", 96, 64}, // every code-block style
		{"roi.j2k", 41, 29},   // a region of interest shift
		{"poc.j2k", 41, 29},   // progression order changes
		{"rgb.jp2", 41, 29},   // the JP2 file format
	} {
		img, err := Decode(load(t, c.file), Options{})
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		if img.Width != c.w || img.Height != c.h || img.Comps != 3 {
			t.Fatalf("%s: %dx%dx%d", c.file, img.Width, img.Height, img.Comps)
		}
		if p := psnr(img, c.w, c.h); !math.IsInf(p, 1) {
			t.Errorf("%s: not lossless (PSNR %.1f dB)", c.file, p)
		}
	}
}

func TestIrreversible(t *testing.T) {
	img, err := Decode(load(t, "irrev.j2k"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	// The 9-7 filter at full rate.
	if p := psnr(img, 41, 29); p < 45 {
		t.Errorf("PSNR %.1f dB", p)
	}
}

func TestGray12(t *testing.T) {
	img, err := Decode(load(t, "gray12.j2k"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if img.Comps != 1 {
		t.Fatalf("%d components", img.Comps)
	}
	// 12-bit samples, scaled to 8 bits.
	for y := 0; y < 29; y++ {
		for x := 0; x < 41; x++ {
			v := synthetic(41, 29, 0, x, y)*16 + x%16
			want := (v*255 + 2047) / 4095
			if got := int(img.Pix[y*41+x]); got != want {
				t.Fatalf("(%d,%d) = %d, want %d", x, y, got, want)
			}
		}
	}
}

func TestSubsampled(t *testing.T) {
	img, err := Decode(load(t, "sub420.j2k"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if img.Width != 40 || img.Height != 28 || img.Comps != 3 {
		t.Fatalf("%dx%dx%d", img.Width, img.Height, img.Comps)
	}
	for y := 0; y < 28; y++ {
		for x := 0; x < 40; x++ {
			p := img.Pix[(y*40+x)*3:]
			want := [3]int{synthetic(40, 28, 0, x, y), synthetic(20, 14, 1, x/2, y/2), synthetic(20, 14, 2, x/2, y/2)}
			for c := range want {
				if int(p[c]) != want[c] {
					t.Fatalf("(%d,%d) component %d = %d, want %d", x, y, c, p[c], want[c])
				}
			}
		}
	}
}

func TestReduce(t *testing.T) {
	b := load(t, "lossless.j2k")
	for _, c := range []struct{ minW, w, h, d int }{
		{41, 41, 29, 0}, {21, 21, 15, 1}, {20, 21, 15, 1}, {11, 11, 8, 2}, {1, 11, 8, 2},
	} {
		img, err := Decode(b, Options{MinWidth: c.minW})
		if err != nil {
			t.Fatal(err)
		}
		if img.Width != c.w || img.Height != c.h || img.Reduced != c.d {
			t.Errorf("MinWidth %d: %dx%d reduced %d", c.minW, img.Width, img.Height, img.Reduced)
		}
	}
	// A memory bound lowers the resolution.
	img, err := Decode(b, Options{MaxBytes: 6000})
	if err != nil || img.Reduced == 0 {
		t.Errorf("MaxBytes: %v reduced %d", err, img.Reduced)
	}
}

// box returns a JP2 box.
func box(typ string, body []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))
	return append(append(b, typ...), body...)
}

// TestPalette wraps one component of a codestream in a JP2 file whose
// palette maps it to three colour channels and an opacity channel.
func TestPalette(t *testing.T) {
	code := load(t, "gray12.j2k")
	// The 12-bit component indexes a 256-entry palette; values past it
	// take its last entry.
	pclr := binary.BigEndian.AppendUint16(nil, 256)
	pclr = append(pclr, 4, 7, 7, 7, 7)
	for e := 0; e < 256; e++ {
		pclr = append(pclr, byte(e), byte(255-e), byte(e/2), byte(e^0x55))
	}
	var cmap []byte
	for i := 0; i < 4; i++ {
		cmap = append(cmap, 0, 0, 1, byte(i))
	}
	cdef := binary.BigEndian.AppendUint16(nil, 4)
	for i, a := range [][2]int{{0, 1}, {0, 2}, {0, 3}, {1, 0}} {
		cdef = binary.BigEndian.AppendUint16(cdef, uint16(i))
		cdef = binary.BigEndian.AppendUint16(cdef, uint16(a[0]))
		cdef = binary.BigEndian.AppendUint16(cdef, uint16(a[1]))
	}
	colr := []byte{1, 0, 0, 0, 0, 0, enumSRGB}
	file := append([]byte(nil), jp2Signature...)
	file = append(file, box("ftyp", []byte("jp2 \x00\x00\x00\x00jp2 "))...)
	file = append(file, box("jp2h", bytes.Join([][]byte{box("colr", colr), box("pclr", pclr), box("cmap", cmap), box("cdef", cdef)}, nil))...)
	file = append(file, box("jp2c", code)...)
	img, err := Decode(file, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if img.Comps != 3 || img.Alpha == nil || img.Space != SpaceRGB {
		t.Fatalf("comps %d alpha %v space %v", img.Comps, img.Alpha != nil, img.Space)
	}
	for y := 0; y < 29; y++ {
		for x := 0; x < 41; x++ {
			e := min(255, synthetic(41, 29, 0, x, y)*16+x%16)
			i := y*41 + x
			want := [4]int{e, 255 - e, e / 2, e ^ 0x55}
			got := [4]int{int(img.Pix[3*i]), int(img.Pix[3*i+1]), int(img.Pix[3*i+2]), int(img.Alpha[i])}
			if got != want {
				t.Fatalf("(%d,%d) = %v, want %v", x, y, got, want)
			}
		}
	}
	// Indices leaves the palette to the caller.
	img, err = Decode(file, Options{Indices: true})
	if err != nil || img.Comps != 1 || img.Pix[0] != byte(min(255, synthetic(41, 29, 0, 0, 0)*16)) {
		t.Fatalf("indices: %v comps %d", err, img.Comps)
	}
}

func TestTruncated(t *testing.T) {
	// A codestream cut short keeps the packets that arrived.
	b := load(t, "rpcl.j2k")
	img, err := Decode(b[:len(b)*2/3], Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p := psnr(img, 41, 29); p < 15 {
		t.Errorf("PSNR %.1f dB", p)
	}
}

func TestRejects(t *testing.T) {
	for _, b := range [][]byte{nil, {0xFF, 0x4F}, {0xFF, 0x4F, 0xFF, 0x51, 0, 2}, jp2Signature, []byte("not an image")} {
		if _, err := Decode(b, Options{}); err == nil {
			t.Errorf("% x: decoded", b)
		}
	}
	if _, _, _, err := Config(load(t, "lossless.j2k")[:20]); err == nil {
		t.Error("Config of a cut header succeeded")
	}
}

func FuzzJPX(f *testing.F) {
	for _, n := range []string{"lossless.j2k", "rpcl.j2k", "modes.j2k", "poc.j2k", "rgb.jp2", "sub420.j2k"} {
		f.Add(load(f, n))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		Decode(b, Options{MaxPixels: 1 << 20, MaxBytes: 32 << 20})
	})
}
