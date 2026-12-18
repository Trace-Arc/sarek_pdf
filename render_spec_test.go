package sarekpdf_test

import (
	"context"
	"fmt"
	"image/color"
	"testing"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
)

func TestRenderUserUnit(t *testing.T) {
	// Units of 3 points: a 100 by 50 unit page is 300 by 150 points.
	pdf := buildPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 50] /UserUnit 3 /Contents 4 0 R >>",
		stream("", "0 0 50 50 re f"),
	)
	doc, err := sarekpdf.OpenBytes(pdf)
	if err != nil {
		t.Fatal(err)
	}
	img, err := doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 1})
	if err != nil {
		t.Fatal(err)
	}
	if img.Width != 300 || img.Height != 150 || img.Scale != 3 {
		t.Fatalf("got %dx%d at scale %v, want 300x150 at 3", img.Width, img.Height, img.Scale)
	}
	m := img.Image()
	if grey(m, 140, 75) > 10 || grey(m, 160, 75) < 245 {
		t.Errorf("the square does not cover the left half")
	}
	// A size limit applies to the page's true size.
	img, _ = doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 1, MaxPixels: 150})
	if img.Width != 150 || img.Height != 75 {
		t.Errorf("limited: %dx%d, want 150x75", img.Width, img.Height)
	}
}

func TestRenderMatte(t *testing.T) {
	// Red at half opacity, stored pre-blended with white: (1, .5, .5).
	// Over black it shows as dark red, not pink.
	img := stream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceRGB /BitsPerComponent 8 /SMask 6 0 R",
		"\xff\x80\x80")
	mask := stream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Matte [1 1 1]",
		"\x80")
	pdf := onePage(100, 100, "/XObject << /I 5 0 R >>", "0 g 0 0 100 100 re f 100 0 0 100 0 0 cm /I Do", img, mask)
	c := render(t, pdf, sarekpdf.RenderOptions{Scale: 1}).RGBAAt(50, 50)
	if absDiff(c.R, 128) > 3 || c.G > 3 || c.B > 3 {
		t.Errorf("pixel %v, want (128,0,0)", c)
	}
}

func TestRenderOverprint(t *testing.T) {
	const pdfx = " /OutputIntents [<< /Type /OutputIntent /S /GTS_PDFX /OutputConditionIdentifier (CGATS TR 001) >>]"
	page := func(catalog, content string) []byte {
		return buildPDF(
			"<< /Type /Catalog /Pages 2 0 R"+catalog+" >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /ExtGState << /O << /OP true /OPM 1 >> /Z << /OP true /OPM 0 >> >>"+
				" /ColorSpace << /K [/Separation /Black /DeviceCMYK 5 0 R] /S [/Separation /Spot /DeviceRGB 6 0 R] >> >> /Contents 4 0 R >>",
			stream("", "1 0 0 0 k 0 0 100 100 re f "+content+" 25 25 50 50 re f"),
			"<< /FunctionType 2 /Domain [0 1] /C0 [0 0 0 0] /C1 [0 0 0 1] /N 1 >>",
			"<< /FunctionType 2 /Domain [0 1] /C0 [1 1 1] /C1 [1 1 0] /N 1 >>",
		)
	}
	cyan, blue, magenta := color.RGBA{0, 255, 255, 255}, color.RGBA{0, 0, 255, 255}, color.RGBA{255, 0, 255, 255}
	for _, tc := range []struct {
		name, catalog, content string
		mode                   sarekpdf.Overprint
		want                   color.RGBA
	}{
		// Magenta with overprint mode 1 over cyan leaves the cyan: blue.
		{"cmyk", pdfx, "/O gs 0 1 0 0 k", sarekpdf.OverprintAuto, blue},
		{"not pdfx", "", "/O gs 0 1 0 0 k", sarekpdf.OverprintAuto, magenta},
		{"on", "", "/O gs 0 1 0 0 k", sarekpdf.OverprintOn, blue},
		{"off", pdfx, "/O gs 0 1 0 0 k", sarekpdf.OverprintOff, magenta},
		// Overprint mode 0 sets every component, zeros too.
		{"mode 0", pdfx, "/Z gs 0 1 0 0 k", sarekpdf.OverprintAuto, magenta},
		// Without overprint nothing changes.
		{"no op", pdfx, "0 1 0 0 k", sarekpdf.OverprintAuto, magenta},
		// A black separation sets only black: half black over cyan.
		{"black", pdfx, "/O gs /K cs 0.5 scn", sarekpdf.OverprintAuto, color.RGBA{0, 128, 128, 255}},
		// A yellow spot ink over cyan prints green.
		{"spot", pdfx, "/O gs /S cs 1 scn", sarekpdf.OverprintAuto, color.RGBA{0, 255, 0, 255}},
		// RGB paints every colourant.
		{"rgb", pdfx, "/O gs 1 0 1 rg", sarekpdf.OverprintAuto, magenta},
	} {
		m := render(t, page(tc.catalog, tc.content), sarekpdf.RenderOptions{Scale: 1, Overprint: tc.mode})
		if c := m.RGBAAt(50, 50); absDiff(c.R, tc.want.R) > 2 || absDiff(c.G, tc.want.G) > 2 || absDiff(c.B, tc.want.B) > 2 {
			t.Errorf("%s: inside %v, want %v", tc.name, c, tc.want)
		}
		if c := m.RGBAAt(5, 5); c != cyan {
			t.Errorf("%s: outside %v", tc.name, fmt.Sprint(c))
		}
	}
}
