package imgenc

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

func encodePNG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPNGKinds(t *testing.T) {
	rgb := image.NewRGBA(image.Rect(0, 0, 3, 2))
	gray16 := image.NewGray16(image.Rect(0, 0, 3, 2))
	pal := image.NewPaletted(image.Rect(0, 0, 3, 2), color.Palette{color.Black, color.White, color.RGBA{255, 0, 0, 255}})
	alpha := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	for i := range rgb.Pix {
		rgb.Pix[i] = 255 // opaque
	}
	alpha.Pix[3] = 128
	for _, tc := range []struct {
		name   string
		img    image.Image
		format string
		mask   bool
	}{
		{"rgb", rgb, "png", false},
		{"gray16", gray16, "png", false},
		{"palette", pal, "png", false},
		{"alpha", alpha, "raw", true},
	} {
		im, err := Decode(encodePNG(t, tc.img))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if im.Format() != tc.format || (im.Mask() != nil) != tc.mask || im.Width != 3 || im.Height != 2 {
			t.Errorf("%s: format %s, mask %v, %dx%d", tc.name, im.Format(), im.Mask() != nil, im.Width, im.Height)
		}
	}
}

func TestAlphaMaskSamples(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	copy(img.Pix, []byte{10, 20, 30, 255, 40, 50, 60, 0})
	im, err := FromImage(img)
	if err != nil {
		t.Fatal(err)
	}
	s, m := inflate(t, im.data), inflate(t, im.Mask().data)
	if !bytes.Equal(s, []byte{10, 20, 30, 40, 50, 60}) || !bytes.Equal(m, []byte{255, 0}) {
		t.Fatalf("samples %v, mask %v", s, m)
	}
}

// app1Exif builds an Exif APP1 segment with an orientation tag and a
// string that must not reach the output.
func app1Exif(orientation uint16, bo binary.ByteOrder, mark string) []byte {
	tiff := []byte("MM\x00\x2a\x00\x00\x00\x08")
	if bo == binary.LittleEndian {
		tiff = []byte("II\x2a\x00\x08\x00\x00\x00")
	}
	ifd := make([]byte, 2+12+4)
	bo.PutUint16(ifd, 1)
	bo.PutUint16(ifd[2:], 0x0112)
	bo.PutUint16(ifd[4:], 3)
	bo.PutUint32(ifd[6:], 1)
	bo.PutUint16(ifd[10:], orientation)
	body := append(append(append([]byte("Exif\x00\x00"), tiff...), ifd...), mark...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(body)+2))
	return append(seg, body...)
}

func jpegWithExif(t testing.TB, orientation uint16, bo binary.ByteOrder) []byte {
	t.Helper()
	var b bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 8, 4))
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	return append(append(append([]byte{}, data[:2]...), app1Exif(orientation, bo, "GPS 48.85N 2.35E")...), data[2:]...)
}

func TestJPEGOrientationAndMetadata(t *testing.T) {
	for _, bo := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
		im, err := Decode(jpegWithExif(t, 6, bo))
		if err != nil {
			t.Fatal(err)
		}
		if im.Orientation != 6 || im.Width != 8 || im.Height != 4 || im.Format() != "jpeg" {
			t.Fatalf("%+v", im)
		}
		if bytes.Contains(im.data, []byte("GPS")) || bytes.Contains(im.data, []byte("Exif")) {
			t.Fatal("Exif metadata kept")
		}
		if _, err := jpeg.Decode(bytes.NewReader(im.data)); err != nil {
			t.Fatalf("stored JPEG no longer decodes: %v", err)
		}
	}
}

func TestJPEGHeaders(t *testing.T) {
	seg := func(m byte, body ...byte) []byte {
		return append([]byte{0xFF, m, byte((len(body) + 2) >> 8), byte(len(body) + 2)}, body...)
	}
	sof := func(m byte, comps byte) []byte { return seg(m, 8, 0, 2, 0, 3, comps) }
	adobe := seg(0xEE, append([]byte("Adobe"), 0, 100, 0, 0, 0, 0, 2)...)
	soi := []byte{0xFF, 0xD8}
	cmyk := append(append(append(soi, adobe...), sof(0xC2, 4)...), 0xFF, 0xD9)
	im, err := Decode(cmyk)
	if err != nil {
		t.Fatal(err)
	}
	if im.dict["ColorSpace"] != pdf.Name("DeviceCMYK") || im.dict["Decode"] == nil || im.Width != 3 || im.Height != 2 {
		t.Fatalf("%v", im.dict)
	}
	for name, data := range map[string][]byte{
		"lossless":   append(append(soi, sof(0xC3, 3)...), 0xFF, 0xD9),
		"arithmetic": append(append(soi, sof(0xC9, 3)...), 0xFF, 0xD9),
		"no frame":   append(soi, 0xFF, 0xD9),
		"truncated":  append(soi, 0xFF, 0xC0, 0x00),
		"2 comps":    append(append(soi, sof(0xC0, 2)...), 0xFF, 0xD9),
		"not image":  []byte("GIF89a"),
	} {
		if _, err := Decode(data); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestPNGErrors(t *testing.T) {
	good := encodePNG(t, image.NewGray(image.Rect(0, 0, 2, 2)))
	bad := append([]byte(nil), good...)
	bad[20]++ // inside IHDR: the checksum no longer matches
	for name, data := range map[string][]byte{"checksum": bad, "truncated": good[:30]} {
		if _, err := Decode(data); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(encodePNG(f, image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black})))
	f.Add(jpegWithExif(f, 3, binary.LittleEndian))
	f.Fuzz(func(t *testing.T, data []byte) {
		im, err := Decode(data)
		if err == nil && (im.Width <= 0 || im.Height <= 0) {
			t.Fatal("image without a size")
		}
	})
}

func inflate(t *testing.T, b []byte) []byte {
	t.Helper()
	r, err := zlib.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
