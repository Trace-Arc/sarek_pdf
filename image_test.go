package sarekpdf

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/model"
)

func pngBytes(t testing.TB, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// pattern is a w×h image whose every pixel has its own colour.
func pattern(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(40 * x), uint8(40 * y), uint8(7*x + 13*y), 255})
		}
	}
	return img
}

func loadImage(t testing.TB, data []byte) *Image {
	t.Helper()
	img, err := LoadImage(data)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// pageImages extracts the images of a document with their data.
func pageImages(t *testing.T, data []byte) []*model.Image {
	t.Helper()
	d, err := OpenBytes(data, WithImages(true), WithImageData(true))
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Extract(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []*model.Image
	for _, p := range res.Pages {
		for _, b := range p.Blocks {
			if im, ok := b.(*model.Image); ok {
				out = append(out, im)
			}
		}
	}
	return out
}

func samePixels(t *testing.T, got []byte, want image.Image) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Size() != want.Bounds().Size() {
		t.Fatalf("size %v, want %v", img.Bounds().Size(), want.Bounds().Size())
	}
	b := want.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r1, g1, b1, _ := img.At(x, y).RGBA()
			r2, g2, b2, _ := want.At(x, y).RGBA()
			if r1>>8 != r2>>8 || g1>>8 != g2>>8 || b1>>8 != b2>>8 {
				t.Fatalf("pixel %d,%d: %v, want %v", x, y, img.At(x, y), want.At(x, y))
			}
		}
	}
}

// TestImageRoundTrip draws PNG images of each kind embedded without
// decoding, and checks that their pixels come back unchanged.
func TestImageRoundTrip(t *testing.T) {
	pal := image.NewPaletted(image.Rect(0, 0, 5, 3), color.Palette{color.Black, color.White, color.RGBA{200, 10, 10, 255}})
	for i := range pal.Pix {
		pal.Pix[i] = uint8(i % 3)
	}
	gray := image.NewGray(image.Rect(0, 0, 4, 4))
	for i := range gray.Pix {
		gray.Pix[i] = uint8(i * 16)
	}
	for name, src := range map[string]image.Image{"rgb": pattern(6, 4), "palette": pal, "gray": gray} {
		img := loadImage(t, pngBytes(t, src))
		e := mustOpen(t, onePage("", "")).Edit()
		p, _ := e.Page(1)
		c := NewCanvas()
		c.DrawImage(img, 10, 20, 60, 40)
		if err := p.DrawCanvas(c); err != nil {
			t.Fatal(err)
		}
		ims := pageImages(t, save(t, e))
		if len(ims) != 1 || ims[0].Format != "png" {
			t.Fatalf("%s: images %+v", name, ims)
		}
		samePixels(t, ims[0].Data, src)
		// Extracted boxes are in display space, like the canvas.
		want := model.Rect{X0: 10, Y0: 20, X1: 70, Y1: 60}
		if bb := ims[0].BBox; math.Abs(bb.X0-want.X0)+math.Abs(bb.Y0-want.Y0)+math.Abs(bb.X1-want.X1)+math.Abs(bb.Y1-want.Y1) > 0.01 {
			t.Errorf("%s: box %+v, want %+v", name, bb, want)
		}
	}
}

func exifJPEG(t testing.TB, img image.Image, orientation uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	ifd := make([]byte, 18)
	binary.BigEndian.PutUint16(ifd, 1)
	binary.BigEndian.PutUint16(ifd[2:], 0x0112)
	binary.BigEndian.PutUint16(ifd[4:], 3)
	binary.BigEndian.PutUint32(ifd[6:], 1)
	binary.BigEndian.PutUint16(ifd[10:], orientation)
	body := append([]byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08"), ifd...)
	body = append(body, "GPSLatitude 51.5"...)
	seg := append([]byte{0xFF, 0xE1, byte((len(body) + 2) >> 8), byte(len(body) + 2)}, body...)
	data := b.Bytes()
	return append(append(append([]byte{}, data[:2]...), seg...), data[2:]...)
}

func TestJPEGEmbeddedAsIs(t *testing.T) {
	src := exifJPEG(t, pattern(16, 8), 1)
	img := loadImage(t, src)
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
	f.Image(f.Root(), img, Style{}, 0, 0)
	out, _ := writeFlow(t, f, testPage)
	if bytes.Contains(out, []byte("GPSLatitude")) {
		t.Fatal("Exif metadata embedded")
	}
	ims := pageImages(t, out)
	if len(ims) != 1 || ims[0].Format != "jpeg" || ims[0].Width != 16 || ims[0].Height != 8 {
		t.Fatalf("images %+v", ims)
	}
	// The entropy-coded data is unchanged: no recompression.
	if !bytes.HasSuffix(src, ims[0].Data[len(ims[0].Data)-200:]) {
		t.Fatal("JPEG data was re-encoded")
	}
	// Natural size: 16x8 pixels at 96 per inch.
	if bb := ims[0].BBox; math.Abs(bb.X1-bb.X0-12) > 0.01 || math.Abs(bb.Y1-bb.Y0-6) > 0.01 {
		t.Fatalf("box %+v", bb)
	}
}

// displayed returns the stored image turned and flipped for display, as
// the Exif orientation values are defined.
func displayed(src *image.RGBA, o int) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 1:
				dx, dy = x, y
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6: // rotate 90° clockwise
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8: // rotate 90° counter-clockwise
				dx, dy = y, w-1-x
			}
			out.Set(dx, dy, src.At(x, y))
		}
	}
	return out
}

// TestOrientationPlacement checks, for every Exif orientation, that the
// matrix DrawImage uses puts each stored pixel where the displayed image
// has it.
func TestOrientationPlacement(t *testing.T) {
	src := pattern(3, 2)
	for o := 1; o <= 8; o++ {
		img := &Image{}
		img.im = loadImage(t, exifJPEG(t, src, uint16(o))).im
		dw, dh := img.Size()
		want := displayed(src, o)
		if want.Bounds().Dx() != dw || want.Bounds().Dy() != dh {
			t.Fatalf("orientation %d: size %dx%d", o, dw, dh)
		}
		// Draw one display pixel per point at the origin.
		m := img.placement(0, 0, float64(dw), float64(dh))
		w, h := src.Bounds().Dx(), src.Bounds().Dy()
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				// The centre of stored pixel (x, y) in image space (v up).
				u, v := (float64(x)+0.5)/float64(w), 1-(float64(y)+0.5)/float64(h)
				px, py := m[0]*u+m[2]*v+m[4], m[1]*u+m[3]*v+m[5]
				if got := want.At(int(px), int(py)); got != src.At(x, y) {
					t.Fatalf("orientation %d: stored pixel %d,%d lands on %.1f,%.1f showing %v, want %v",
						o, x, y, px, py, got, src.At(x, y))
				}
			}
		}
	}
}

func TestTransparencyKeptAsSoftMask(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for i := 0; i < len(src.Pix); i += 4 {
		copy(src.Pix[i:], []byte{0, 100, 200, uint8(i * 4)})
	}
	img := loadImage(t, pngBytes(t, src))
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
	f.Image(f.Root(), img, Style{}, 50, 0)
	out, _ := writeFlow(t, f, testPage)
	// Image dictionaries are stream dictionaries, written in the clear.
	if n := bytes.Count(out, []byte("/SMask")); n != 1 {
		t.Fatalf("%d soft mask references, want 1", n)
	}
	ims := pageImages(t, out)
	if len(ims) != 1 || ims[0].Width != 4 {
		t.Fatalf("images %+v", ims)
	}
	samePixels(t, ims[0].Data, opaque(src))
}

// opaque returns img with every pixel's colour at full opacity.
func opaque(img *image.NRGBA) *image.NRGBA {
	out := image.NewNRGBA(img.Bounds())
	copy(out.Pix, img.Pix)
	for i := 3; i < len(out.Pix); i += 4 {
		out.Pix[i] = 255
	}
	return out
}

func TestImageEmbeddedOnceAndFlowPlacement(t *testing.T) {
	img := loadImage(t, pngBytes(t, pattern(200, 100)))
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
	for i := 0; i < 3; i++ {
		f.Text(f.Block(f.Root(), Style{PageBreakBefore: i > 0}), "Figure")
		// Wider than the 260pt content box: shrunk to fit, proportions kept.
		f.Image(f.Root(), img, Style{Align: AlignCenter}, 400, 0)
	}
	tb := f.Table(f.Root(), Style{}, Points(60), AutoWidth)
	r := f.Row(tb, Style{})
	f.Image(f.Cell(r, Style{}), img, Style{}, 0, 30)
	f.Text(f.Cell(r, Style{}), "caption")
	out, pages := writeFlow(t, f, testPage)
	if pages != 4 { // the table row does not fit under the third image
		t.Fatalf("%d pages", pages)
	}
	ims := pageImages(t, out)
	if len(ims) != 4 {
		t.Fatalf("%d images placed", len(ims))
	}
	if bb := ims[0].BBox; math.Abs(bb.X1-bb.X0-260) > 0.01 || math.Abs(bb.Y1-bb.Y0-130) > 0.01 {
		t.Fatalf("shrunk image box %+v", bb)
	}
	if bb := ims[3].BBox; math.Abs(bb.X1-bb.X0-60) > 0.01 || math.Abs(bb.Y1-bb.Y0-30) > 0.01 {
		t.Fatalf("cell image box %+v", bb)
	}
	if n := bytes.Count(out, []byte("/Subtype /Image")) + bytes.Count(out, []byte("/Subtype/Image")); n > 1 {
		t.Fatalf("image written %d times", n)
	}
	again, _ := writeFlow(t, f, testPage)
	if !bytes.Equal(out, again) {
		t.Fatal("output differs between runs")
	}
}

func TestImageErrors(t *testing.T) {
	if _, err := LoadImage([]byte("not an image")); err == nil {
		t.Error("LoadImage accepted garbage")
	}
	img := loadImage(t, pngBytes(t, pattern(2, 2)))
	c := NewCanvas()
	c.DrawImage(nil, 0, 0, 1, 1)
	if c.Err() == nil {
		t.Error("nil image accepted")
	}
	c = NewCanvas()
	c.MoveTo(0, 0)
	c.DrawImage(img, 0, 0, 1, 1)
	if c.Err() == nil {
		t.Error("image drawn while a path was open")
	}
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
	f.Image(f.Root(), img, Style{}, -1, 0)
	if f.Err() == nil {
		t.Error("negative size accepted")
	}
	f = NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
	f.Image(f.Span(f.Root(), Style{}), img, Style{}, 0, 0)
	if f.Err() == nil {
		t.Error("image in a span accepted")
	}
}

func TestLoadImageScaled(t *testing.T) {
	// A sideways photo larger than the limit: reduced, still a JPEG, still
	// turned upright.
	big := exifJPEG(t, pattern(400, 200), 6)
	img, err := LoadImageScaled(big, 100)
	if err != nil {
		t.Fatal(err)
	}
	if w, h := img.Size(); w != 50 || h != 100 || img.im.Format() != "jpeg" {
		t.Fatalf("scaled photo %dx%d, %s", w, h, img.im.Format())
	}
	// Small enough: embedded as it is.
	small, err := LoadImageScaled(big, 1000)
	if err != nil || small.im.Width != 400 {
		t.Fatalf("unscaled %v %v", small, err)
	}
	// Transparency survives the reduction, and gives no colour.
	alpha := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	copy(alpha.Pix, []byte{255, 0, 0, 255, 0, 0, 255, 0, 255, 0, 0, 255, 0, 0, 255, 0,
		255, 0, 0, 255, 0, 0, 255, 0, 255, 0, 0, 255, 0, 0, 255, 0})
	img, err = LoadImageScaled(pngBytes(t, alpha), 2)
	if err != nil {
		t.Fatal(err)
	}
	if img.im.Mask() == nil || img.im.Width != 2 || img.im.Height != 1 {
		t.Fatalf("scaled PNG %+v", img.im)
	}
	// GIF: its first frame.
	var g bytes.Buffer
	pal := image.NewPaletted(image.Rect(0, 0, 3, 3), color.Palette{color.Black, color.White})
	if err := gif.Encode(&g, pal, nil); err != nil {
		t.Fatal(err)
	}
	if img, err := LoadImageScaled(g.Bytes(), 0); err != nil || img.im.Width != 3 {
		t.Fatalf("GIF: %v", err)
	}
}
