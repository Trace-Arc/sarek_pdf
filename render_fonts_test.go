package sarekpdf_test

import (
	"context"
	"fmt"
	"image"
	"testing"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/testfont"
)

// Glyphs of the test fonts at size 100 are a tenth of their size in font
// units: A is the box (10, 0)-(60, 70) from the origin.

func TestRenderCFFFont(t *testing.T) {
	desc := "<< /Type /FontDescriptor /FontName /Test /Flags 32 /FontBBox [0 0 1000 1000] /ItalicAngle 0 " +
		"/Ascent 800 /Descent -200 /CapHeight 700 /StemV 80 /FontFile3 6 0 R >>"
	prog := stream("/Subtype /Type1C", string(testfont.CFF()))
	for _, tc := range []struct{ name, enc string }{
		// The program's built-in (standard) encoding: A, then B's curve.
		{"built-in", ""},
		// Differences: A draws Agrave, B the large box.
		{"differences", "/Encoding << /Differences [65 /Agrave /box.alt] >>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pdf := onePage(300, 200, "/Font << /F1 5 0 R >>", "BT /F1 100 Tf 0 10 Td (AB) Tj ET",
				"<< /Type /Font /Subtype /Type1 /BaseFont /Test /FirstChar 65 /LastChar 66 /Widths [700 700] "+
					tc.enc+" /FontDescriptor 7 0 R >>", prog, desc)
			m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
			a := ink(m, image.Rect(0, 100, 70, 200))
			switch tc.name {
			case "built-in":
				near(t, "ink of A", a, 50*70, 2)
				if v := ink(m, image.Rect(70, 0, 300, 200)); v < 200 {
					t.Errorf("B drew %.0f pixels", v)
				}
			default:
				near(t, "ink of Agrave", a+ink(m, image.Rect(0, 90, 70, 100)), 50*70+10*10, 2)
				near(t, "ink of box.alt", ink(m, image.Rect(70, 0, 300, 200)), 100*100, 2)
			}
		})
	}
}

func TestRenderCIDKeyedCFFFont(t *testing.T) {
	pdf := onePage(300, 200, "/Font << /F1 5 0 R >>", "BT /F1 100 Tf 0 10 Td <000A0014> Tj ET",
		"<< /Type /Font /Subtype /Type0 /BaseFont /CIDTest /Encoding /Identity-H /DescendantFonts [6 0 R] >>",
		"<< /Type /Font /Subtype /CIDFontType0 /BaseFont /CIDTest /CIDSystemInfo << /Registry (Test) /Ordering (Identity) /Supplement 0 >> "+
			"/DW 1000 /FontDescriptor 7 0 R >>",
		"<< /Type /FontDescriptor /FontName /CIDTest /Flags 4 /FontBBox [0 0 1000 1000] /ItalicAngle 0 "+
			"/Ascent 800 /Descent -200 /CapHeight 700 /StemV 80 /FontFile3 8 0 R >>",
		stream("/Subtype /CIDFontType0C", string(testfont.CIDCFF())))
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
	// CID 10: a 50 box; CID 20, its font dictionary's matrix doubling it,
	// a 100 box from x 100.
	near(t, "CID 10", ink(m, image.Rect(0, 0, 100, 200)), 50*50, 2)
	near(t, "CID 20", ink(m, image.Rect(100, 0, 300, 200)), 100*100, 2)
}

func TestRenderType1Font(t *testing.T) {
	prog := testfont.Type1(false)
	for _, hex := range []bool{false, true} {
		if hex {
			prog = testfont.Type1(true)
		}
		pdf := onePage(300, 200, "/Font << /F1 5 0 R >>", "BT /F1 100 Tf 0 10 Td (\\300B) Tj ET",
			"<< /Type /Font /Subtype /Type1 /BaseFont /Test /FirstChar 66 /LastChar 192 /Widths [700 "+
				repeat("0 ", 125)+"700] /FontDescriptor 6 0 R >>",
			"<< /Type /FontDescriptor /FontName /Test /Flags 32 /FontBBox [0 0 1000 1000] /ItalicAngle 0 "+
				"/Ascent 800 /Descent -200 /CapHeight 700 /StemV 80 /FontFile 7 0 R >>",
			stream("/Length1 0 /Length2 0 /Length3 0", string(prog)))
		m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
		// Agrave by the built-in encoding: A, and the accent moved to
		// x 15..25, y 80..90.
		near(t, "ink of Agrave", ink(m, image.Rect(0, 0, 70, 200)), 50*70+10*10, 2)
		if g := grey(m, 20, 200-10-85); g != 0 {
			t.Errorf("hex %v: accent pixel grey %d", hex, g)
		}
		// B: a flex curve rising 10 over x 80..110.
		near(t, "ink of B", ink(m, image.Rect(70, 0, 300, 200)), 300, 120)
	}
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

// A composite font whose encoding is a predefined CMap sarek_pdf does
// not carry draws its text with the fallback fonts, not with the glyphs
// the codes would select read as CIDs.
func TestRenderUnknownCMapUsesFallback(t *testing.T) {
	tu := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap 1 begincodespacerange <00> <80> endcodespacerange " +
		"1 beginbfchar <41> <0041> endbfchar endcmap CMapName currentdict /CMap defineresource pop end end"
	pdf := onePage(300, 200, "/Font << /F1 5 0 R >>", "BT /F1 100 Tf 0 10 Td (A) Tj ET",
		"<< /Type /Font /Subtype /Type0 /BaseFont /CIDTest /Encoding /90ms-RKSJ-H /DescendantFonts [6 0 R] /ToUnicode 9 0 R >>",
		"<< /Type /Font /Subtype /CIDFontType0 /BaseFont /CIDTest /CIDSystemInfo << /Registry (Adobe) /Ordering (Japan1) /Supplement 2 >> "+
			"/DW 1000 /FontDescriptor 7 0 R >>",
		"<< /Type /FontDescriptor /FontName /CIDTest /Flags 4 /FontBBox [0 0 1000 1000] /ItalicAngle 0 "+
			"/Ascent 800 /Descent -200 /CapHeight 700 /StemV 80 /FontFile3 8 0 R >>",
		stream("/Subtype /CIDFontType0C", string(testfont.CIDCFF())),
		stream("", tu))
	fonts := &sarekpdf.FallbackFonts{}
	fonts.Sans[0] = boxFont(t)
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1, Fonts: fonts})
	// The fallback's A (x 100..400 of advance 500) stretched to 1000.
	near(t, "fallback A", ink(m, m.Bounds()), 60*70, 3)
}

func TestRenderBlendModes(t *testing.T) {
	for _, tc := range []struct {
		bm      string
		r, g, b uint8
	}{
		{"/Multiply", 0, 0, 0},
		{"/Screen", 255, 0, 255},
		{"/Difference", 255, 0, 255},
		{"/Lighten", 255, 0, 255},
		{"[/Unknown /Darken]", 0, 0, 0},
		{"/Normal", 0, 0, 255},
		{"/Luminosity", 94, 0, 0}, // red at blue's luminosity, clipped into range
	} {
		pdf := onePage(20, 20, "/ExtGState << /G 5 0 R >>", "1 0 0 rg 0 0 20 20 re f /G gs 0 0 1 rg 5 5 10 10 re f",
			"<< /Type /ExtGState /BM "+tc.bm+" >>")
		m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
		c := m.RGBAAt(10, 10)
		if absDiff(c.R, tc.r) > 2 || absDiff(c.G, tc.g) > 2 || absDiff(c.B, tc.b) > 2 {
			t.Errorf("%s: pixel %v, want (%d, %d, %d)", tc.bm, c, tc.r, tc.g, tc.b)
		}
		if c := m.RGBAAt(2, 2); c.R != 255 || c.G != 0 || c.B != 0 {
			t.Errorf("%s: backdrop changed to %v", tc.bm, c)
		}
	}
}

func absDiff(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

func TestRenderSoftMasks(t *testing.T) {
	group := stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Group << /S /Transparency /CS /DeviceGray >>",
		"1 g 0 0 50 100 re f 0.5 g 50 0 25 100 re f")
	alphaGroup := stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Resources << /ExtGState << /H << /ca 0.5 >> >> >>",
		"/H gs 0 g 0 0 50 100 re f")
	for _, tc := range []struct {
		name, mask       string
		left, mid, right int // grey after filling black through the mask
	}{
		{"luminosity", "/S /Luminosity /G 6 0 R", 0, 128, 255},
		{"transfer", "/S /Luminosity /G 6 0 R /TR << /FunctionType 2 /Domain [0 1] /C0 [1] /C1 [0] /N 1 >>", 255, 128, 0},
		{"backdrop", "/S /Luminosity /G 6 0 R /BC [1]", 0, 128, 0},
		{"alpha", "/S /Alpha /G 7 0 R", 128, 255, 255},
	} {
		pdf := onePage(100, 100, "/ExtGState << /M 5 0 R /N << /SMask /None >> >>",
			"q /M gs 0 g 0 0 100 100 re f Q",
			"<< /Type /ExtGState /SMask << /Type /Mask "+tc.mask+" >> >>", group, alphaGroup)
		m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
		for _, p := range []struct{ x, want int }{{25, tc.left}, {60, tc.mid}, {90, tc.right}} {
			if g := grey(m, p.x, 50); g < p.want-3 || g > p.want+3 {
				t.Errorf("%s: grey at x %d is %d, want %d", tc.name, p.x, g, p.want)
			}
		}
		// SMask /None, and the end of the q, both remove the mask.
		pdf = onePage(100, 100, "/ExtGState << /M 5 0 R /N << /SMask /None >> >>",
			"q /M gs /N gs 0 g 0 0 100 50 re f Q 0 g 0 50 100 50 re f",
			"<< /Type /ExtGState /SMask << /Type /Mask "+tc.mask+" >> >>", group, alphaGroup)
		m = render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
		near(t, tc.name+" unmasked", ink(m, m.Bounds()), 100*100, 1)
	}
}

// What cannot be drawn is reported, once each.
func TestRenderReportsOmissions(t *testing.T) {
	pdf := onePage(100, 100, "/Font << /F1 5 0 R >> /XObject << /Im 6 0 R >>",
		"BT /F1 10 Tf 10 20 Td (AA) Tj (C) Tj ET q 50 0 0 50 0 0 cm /Im Do /Im Do Q",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /FirstChar 65 /LastChar 67 /Widths [500 500 500] >>",
		stream("/Type /XObject /Subtype /Image /Width 2 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /JPXDecode", "notjpx"))
	doc, err := sarekpdf.OpenBytes(pdf)
	if err != nil {
		t.Fatal(err)
	}
	img, err := doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 1})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"text in font Helvetica, which the file does not embed, with no fallback font",
		"an image that could not be decoded (JPXDecode)",
	}
	if fmt.Sprint(img.Omitted) != fmt.Sprint(want) {
		t.Errorf("omitted %q, want %q", img.Omitted, want)
	}
	// With a fallback font, only the characters it lacks.
	fonts := &sarekpdf.FallbackFonts{}
	fonts.Sans[0] = boxFont(t)
	img, err = doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 1, Fonts: fonts})
	if err != nil {
		t.Fatal(err)
	}
	if len(img.Omitted) != 2 || img.Omitted[0] != "characters the fallback fonts do not have, in font Helvetica" {
		t.Errorf("omitted %q", img.Omitted)
	}
}
