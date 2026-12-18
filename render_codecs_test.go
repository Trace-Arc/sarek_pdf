package sarekpdf_test

import (
	"context"
	"os"
	"testing"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
)

func readFixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// jpxSample is the JPEG 2000 fixtures' image (internal/jpx tests).
func jpxSample(w, h, c, x, y int) int {
	v := (x*37 + y*23 + c*71) % 256
	if (x/5+y/4)%3 == 0 {
		v = 255 - v
	}
	if c == 1 && x > w/2 {
		v = (v * 3) % 256
	}
	return v
}

func TestRenderJPEG2000(t *testing.T) {
	code := readFixture(t, "internal/jpx/testdata/lossless.j2k")
	gray := readFixture(t, "internal/jpx/testdata/gray12.j2k")
	pdf := onePage(41, 29, "/XObject << /Im 5 0 R /Ma 6 0 R >>",
		"q 41 0 0 29 0 0 cm /Im Do Q",
		stream("/Type /XObject /Subtype /Image /Width 41 /Height 29 /Filter /JPXDecode", code),
		stream("/Type /XObject /Subtype /Image /Width 41 /Height 29 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /JPXDecode", gray))
	doc, err := sarekpdf.OpenBytes(pdf)
	if err != nil {
		t.Fatal(err)
	}
	img, err := doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(img.Omitted) != 0 {
		t.Fatalf("omitted %q", img.Omitted)
	}
	m := img.Image()
	// The colour space comes from the codestream: three components, RGB.
	for _, p := range [][2]int{{0, 0}, {7, 3}, {30, 20}, {40, 28}} {
		c := m.RGBAAt(p[0], p[1])
		got := [3]int{int(c.R), int(c.G), int(c.B)}
		want := [3]int{jpxSample(41, 29, 0, p[0], p[1]), jpxSample(41, 29, 1, p[0], p[1]), jpxSample(41, 29, 2, p[0], p[1])}
		if got != want {
			t.Errorf("pixel %v = %v, want %v", p, got, want)
		}
	}

	// A JPEG 2000 soft mask, and an image shown smaller than it is
	// (decoded at a lower resolution).
	pdf = onePage(41, 29, "/XObject << /Im 5 0 R >>",
		"q 41 0 0 29 0 0 cm /Im Do Q q 10 0 0 7 0 0 cm /Im Do Q",
		stream("/Type /XObject /Subtype /Image /Width 41 /Height 29 /Filter /JPXDecode /SMask 6 0 R", code),
		stream("/Type /XObject /Subtype /Image /Width 41 /Height 29 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /JPXDecode", gray))
	m = render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
	x, y := 30, 20
	a := (jpxSample(41, 29, 0, x, y)*16 + x%16) * 255 / 4095
	want := 255 + (jpxSample(41, 29, 0, x, y)-255)*a/255
	if got := int(m.RGBAAt(x, y).R); got < want-2 || got > want+2 {
		t.Errorf("masked red = %d, want %d", got, want)
	}
}

func TestRenderJBIG2(t *testing.T) {
	page := readFixture(t, "internal/jbig2/testdata/page.jb2")
	globals := readFixture(t, "internal/jbig2/testdata/globals.jb2")
	bits := []byte(readFixture(t, "internal/jbig2/testdata/page.bits"))
	for _, mask := range []bool{false, true} {
		im := "/ColorSpace /DeviceGray /BitsPerComponent 1"
		content := "q 48 0 0 24 0 0 cm /Im Do Q"
		if mask {
			// As a stencil mask, painting red where the samples are 0:
			// the bitmap's black.
			im = "/ImageMask true"
			content = "1 0 0 rg " + content
		}
		pdf := onePage(48, 24, "/XObject << /Im 5 0 R >>", content,
			stream("/Type /XObject /Subtype /Image /Width 48 /Height 24 "+im+" /Filter /JBIG2Decode /DecodeParms << /JBIG2Globals 6 0 R >>", page),
			stream("", globals))
		m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
		bad, set := 0, 0
		for y := 0; y < 24; y++ {
			for x := 0; x < 48; x++ {
				black := bits[y*6+x/8]>>(7-x%8)&1 == 1
				c := m.RGBAAt(x, y)
				var ok bool
				switch {
				case !mask:
					// 1 in the bitmap is black.
					ok = black == (c.R < 128)
				default:
					ok = black == (c.G < 128)
				}
				if black {
					set++
				}
				if !ok {
					bad++
				}
			}
		}
		if bad != 0 || set == 0 {
			t.Errorf("mask %v: %d pixels wrong (%d black)", mask, bad, set)
		}
	}
}

func TestRenderTransparencyGroups(t *testing.T) {
	squares := "1 0 0 rg 0 0 60 60 re f 0 0 1 rg 30 30 60 60 re f"
	form := func(group, content string) string {
		return stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Group << /S /Transparency "+group+
			" >> /Resources << /ExtGState << /H << /ca 0.5 >> /M << /BM /Multiply >> >> >>", content)
	}
	type px struct {
		x, y    int
		r, g, b int
	}
	for _, tc := range []struct {
		name, group, inner, outer string
		want                      []px
	}{
		// At half opacity the group is composited as one: where the
		// squares overlap only the blue shows, at half strength.
		{"opacity", "", squares, "/H gs", []px{{15, 85, 255, 128, 128}, {45, 55, 128, 128, 255}, {75, 25, 128, 128, 255}}},
		// In a knockout group the second square replaces the first.
		{"knockout", "/K true", "/H gs " + squares, "", []px{{15, 85, 255, 128, 128}, {45, 55, 128, 128, 255}}},
		// Multiply inside an isolated group blends with nothing beneath:
		// the rectangle keeps its colour over the yellow page.
		{"isolated", "/I true", "/M gs 0.2 0.8 0.9 rg 10 10 80 80 re f", "", []px{{50, 50, 51, 204, 230}}},
		// In a non-isolated group it blends with the page.
		{"non-isolated", "", "/M gs 0.2 0.8 0.9 rg 10 10 80 80 re f", "", []px{{50, 50, 51, 204, 0}}},
	} {
		bg := "1 1 1 rg"
		if tc.name == "isolated" || tc.name == "non-isolated" {
			bg = "1 1 0 rg"
		}
		pdf := onePage(100, 100, "/XObject << /G 5 0 R >> /ExtGState << /H << /ca 0.5 >> >>",
			bg+" 0 0 100 100 re f q "+tc.outer+" /G Do Q", form(tc.group, tc.inner))
		m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
		for _, p := range tc.want {
			c := m.RGBAAt(p.x, p.y)
			if absDiff(c.R, uint8(p.r)) > 2 || absDiff(c.G, uint8(p.g)) > 2 || absDiff(c.B, uint8(p.b)) > 2 {
				t.Errorf("%s: pixel (%d,%d) = %v, want (%d,%d,%d)", tc.name, p.x, p.y, c, p.r, p.g, p.b)
			}
		}
	}
}
