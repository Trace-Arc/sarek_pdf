package sarekpdf_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"strings"
	"sync"
	"testing"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/testfont"
	"github.com/Trace-Arc/sarek_pdf/model"
)

// buildPDF assembles a PDF from its objects (numbered from 1; object 1
// is the catalog) with a correct cross-reference table.
func buildPDF(objs ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

// stream returns a stream object with the given dictionary entries.
func stream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

// onePage builds a one-page PDF of the given size with content and
// resources; more objects follow as 5, 6 and on.
func onePage(w, h float64, res, content string, more ...string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %g %g] /Resources << %s >> /Contents 4 0 R >>", w, h, res),
		stream("", content),
	}
	return buildPDF(append(objs, more...)...)
}

func render(t *testing.T, pdf []byte, opts sarekpdf.RenderOptions) *image.RGBA {
	t.Helper()
	doc, err := sarekpdf.OpenBytes(pdf)
	if err != nil {
		t.Fatal(err)
	}
	img, err := doc.RenderPage(context.Background(), 1, opts)
	if err != nil {
		t.Fatal(err)
	}
	return img.Image()
}

// grey returns the luminance of pixel (x, y).
func grey(m *image.RGBA, x, y int) int {
	c := m.RGBAAt(x, y)
	return (299*int(c.R) + 587*int(c.G) + 114*int(c.B)) / 1000
}

// ink sums the darkness of the pixels of rectangle r, in pixels.
func ink(m *image.RGBA, r image.Rectangle) float64 {
	var s float64
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			s += 1 - float64(grey(m, x, y))/255
		}
	}
	return s
}

// dark is the darkness ink counts for a pixel of colour (r, g, b).
func dark(r, g, b int) float64 { return 1 - float64((299*r+587*g+114*b)/1000)/255 }

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.2f, want %.2f ± %.2f", what, got, want, tol)
	}
}

// boxFont is a font whose glyph for "A" is the rectangle (100, 0)-(400,
// 700) in a 1000-unit em, and whose "B" is a composite of two "A"s.
func boxFont(t testing.TB) *sarekpdf.Font {
	t.Helper()
	f, err := sarekpdf.LoadFont(testfont.Build(testfont.Font{Name: "Box", Glyphs: []testfont.Glyph{
		{Runes: []rune{'A'}, Advance: 500, Box: &[4]int{100, 0, 400, 700}},
		{Runes: []rune{'B'}, Advance: 500, Components: []int{1, 1}},
		{Runes: []rune{' '}, Advance: 250, Box: &[4]int{0, 0, 0, 0}},
	}}))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRenderEmbeddedText(t *testing.T) {
	doc, err := sarekpdf.OpenBytes(onePage(300, 200, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	ed := doc.Edit()
	pg, _ := ed.Page(1)
	c := sarekpdf.NewCanvas()
	c.SetFont(100, boxFont(t))
	c.FillText(100, 100, "A")
	c.SetFillColor(model.Color{R: 255})
	c.FillText(10, 190, "B")
	if err := pg.DrawCanvas(c); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := ed.Save(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	for _, scale := range []float64{1, 2} {
		m := render(t, out.Bytes(), sarekpdf.RenderOptions{Scale: scale})
		s := func(v float64) int { return int(v * scale) }
		// "A" at size 100 on the baseline y=100: x 110..140, y 30..100.
		near(t, "ink of A", ink(m, image.Rect(s(100), s(20), s(150), s(110))), 30*70*scale*scale, 2*scale)
		if g := grey(m, s(125), s(65)); g != 0 {
			t.Errorf("scale %v: inside A grey %d", scale, g)
		}
		// "B" draws its glyph twice, the second 100 units higher, in red.
		r := m.RGBAAt(s(25), s(150))
		if r.R != 255 || r.G != 0 {
			t.Errorf("scale %v: composite glyph pixel %v, want red", scale, r)
		}
		near(t, "ink of B", ink(m, image.Rect(0, s(100), s(80), s(200))), 30*80*scale*scale*dark(255, 0, 0), 3*scale)
	}
}

func TestRenderShapesAndScale(t *testing.T) {
	pdf := onePage(200, 100, "", "0 0 1 rg 10 10 50 30 re f 1 0 0 RG 4 w 100 50 m 180 50 l S")
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 2})
	if b := m.Bounds(); b.Dx() != 400 || b.Dy() != 200 {
		t.Fatalf("size %v, want 400x200", b)
	}
	// The rectangle: PDF y 10..40 is device y 120..180 at scale 2.
	if c := m.RGBAAt(60, 150); c != (color.RGBA{0, 0, 255, 255}) {
		t.Errorf("fill pixel %v", c)
	}
	near(t, "rectangle ink", ink(m, image.Rect(0, 100, 150, 200)), 100*60*dark(0, 0, 255), 1)
	// The line: 4 wide, from x 100 to 180 at y 50 (device 200..360, y 100).
	near(t, "line ink", ink(m, image.Rect(190, 80, 380, 120)), 160*8*dark(255, 0, 0), 1)

	// MaxPixels lowers the scale to fit.
	doc, _ := sarekpdf.OpenBytes(pdf)
	img, err := doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 4, MaxPixels: 500})
	if err != nil {
		t.Fatal(err)
	}
	if img.Width != 500 || img.Height != 250 || img.Scale != 2.5 {
		t.Errorf("fitted %dx%d at %v, want 500x250 at 2.5", img.Width, img.Height, img.Scale)
	}
	if _, err := doc.RenderPage(context.Background(), 2, sarekpdf.RenderOptions{}); err == nil {
		t.Error("page 2 of 1 rendered")
	}
	if _, err := doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: -1}); err == nil {
		t.Error("negative scale accepted")
	}
}

func TestRenderMinLineWidth(t *testing.T) {
	pdf := onePage(100, 100, "", "0.1 w 10 50 m 90 50 l S 0 w 10 20 m 90 20 l S")
	thin := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
	near(t, "0.1 wide line", ink(thin, image.Rect(0, 40, 100, 60)), 80*0.1, 0.5)
	near(t, "hairline", ink(thin, image.Rect(0, 70, 100, 90)), 80, 2)
	wide := render(t, pdf, sarekpdf.RenderOptions{Scale: 1, MinLineWidth: 1.5})
	near(t, "widened line", ink(wide, image.Rect(0, 40, 100, 60)), 80*1.5, 1)
}

func TestRenderRotatedPage(t *testing.T) {
	// A mark in the bottom-left corner of a portrait page turned 90°
	// clockwise lands in the top-left corner of the landscape image.
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 200] /Rotate 90 /Contents 4 0 R >>",
		stream("", "0 g 0 0 20 10 re f"),
	}
	m := render(t, buildPDF(objs...), sarekpdf.RenderOptions{Scale: 1})
	if b := m.Bounds(); b.Dx() != 200 || b.Dy() != 100 {
		t.Fatalf("size %v, want 200x100", b)
	}
	near(t, "corner ink", ink(m, image.Rect(0, 0, 10, 20)), 200, 0.5)
	near(t, "page ink", ink(m, m.Bounds()), 200, 0.5)
}

func TestRenderImageAndOpacity(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2, 2))
	src.Set(0, 0, color.RGBA{255, 0, 0, 255})
	src.Set(1, 0, color.RGBA{0, 255, 0, 255})
	src.Set(0, 1, color.RGBA{0, 0, 255, 255})
	src.Set(1, 1, color.RGBA{0, 0, 0, 255})
	var pb bytes.Buffer
	if err := png.Encode(&pb, src); err != nil {
		t.Fatal(err)
	}
	img, err := sarekpdf.LoadImage(pb.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := sarekpdf.OpenBytes(onePage(100, 100, "", ""))
	ed := doc.Edit()
	pg, _ := ed.Page(1)
	c := sarekpdf.NewCanvas()
	c.DrawImage(img, 10, 10, 40, 40)
	c.SetOpacity(1, 0.5)
	c.SetFillColor(model.Color{})
	c.Rect(60, 60, 30, 30)
	c.Fill(sarekpdf.NonZero)
	if err := pg.DrawCanvas(c); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := ed.Save(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	m := render(t, out.Bytes(), sarekpdf.RenderOptions{Scale: 1})
	for _, tc := range []struct {
		x, y int
		want color.RGBA
	}{
		{20, 20, color.RGBA{255, 0, 0, 255}},
		{40, 20, color.RGBA{0, 255, 0, 255}},
		{20, 40, color.RGBA{0, 0, 255, 255}},
		{40, 40, color.RGBA{0, 0, 0, 255}},
	} {
		if got := m.RGBAAt(tc.x, tc.y); got != tc.want {
			t.Errorf("image pixel (%d,%d) = %v, want %v", tc.x, tc.y, got, tc.want)
		}
	}
	if g := grey(m, 75, 75); g < 126 || g > 129 {
		t.Errorf("half-opaque black over white = %d, want 127 or 128", g)
	}
}

func TestRenderClip(t *testing.T) {
	// A circle clips a square: only the disc shows.
	pdf := onePage(100, 100, "", "q 80 50 m 80 66.57 66.57 80 50 80 c 33.43 80 20 66.57 20 50 c 20 33.43 33.43 20 50 20 c 66.57 20 80 33.43 80 50 c h W n "+
		"0 g 0 0 100 100 re f Q")
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
	near(t, "clipped ink", ink(m, m.Bounds()), math.Pi*30*30, 30)
}

func TestRenderFallbackFont(t *testing.T) {
	// A font the file does not embed draws with the fallback font, its
	// glyphs stretched to the widths the file gives.
	pdf := onePage(200, 100, "/Font << /F1 5 0 R >>", "BT /F1 100 Tf 10 20 Td (A) Tj ET",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /FirstChar 65 /LastChar 65 /Widths [1000] >>")
	none := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
	if v := ink(none, none.Bounds()); v != 0 {
		t.Errorf("text without a fallback font drew %.0f pixels", v)
	}
	fonts := &sarekpdf.FallbackFonts{}
	fonts.Sans[0] = boxFont(t)
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1, Fonts: fonts})
	// Advance 500 stretched to 1000: the box spans x 10+20..10+80.
	near(t, "fallback ink", ink(m, m.Bounds()), 60*70, 3)
	if g := grey(m, 15, 50); g != 255 {
		t.Errorf("left of the stretched glyph grey %d", g)
	}
	if g := grey(m, 60, 50); g != 0 {
		t.Errorf("inside the stretched glyph grey %d", g)
	}
}

func TestRenderFontWithoutWidths(t *testing.T) {
	// A font not embedded that no width is known for advances by the
	// fallback program's widths (500 units for A).
	pdf := onePage(200, 100, "/Font << /F1 5 0 R >>", "BT /F1 20 Tf 0 0 1 rg 10 20 Td (AAA) Tj ET",
		"<< /Type /Font /Subtype /Type1 /BaseFont /CustomSans /Encoding /WinAnsiEncoding >>")
	fonts := &sarekpdf.FallbackFonts{}
	fonts.Sans[0] = boxFont(t)
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1, Fonts: fonts})
	var starts []int
	for x, in := 0, false; x < 200; x++ {
		c := m.RGBAAt(x, 75)
		blue := c.B > 200 && c.R < 60
		if blue && !in {
			starts = append(starts, x)
		}
		in = blue
	}
	if len(starts) != 3 || starts[1]-starts[0] != 10 || starts[2]-starts[1] != 10 {
		t.Errorf("glyphs start at %v, want 10 points apart", starts)
	}
}

func TestRenderType3Font(t *testing.T) {
	pdf := onePage(100, 100, "/Font << /T3 5 0 R >>", "BT 1 0 0 rg /T3 20 Tf 10 10 Td (aa) Tj ET",
		"<< /Type /Font /Subtype /Type3 /FontBBox [0 0 1000 1000] /FontMatrix [0.001 0 0 0.001 0 0] "+
			"/CharProcs << /sq 6 0 R >> /Encoding << /Differences [97 /sq] >> /FirstChar 97 /LastChar 97 /Widths [1000] >>",
		stream("", "1000 0 0 0 1000 1000 d1 0 0 500 1000 re f"))
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
	// Two glyphs 20 wide apart, each a 10 by 20 box, in red.
	near(t, "type 3 ink", ink(m, m.Bounds()), 2*10*20*dark(255, 0, 0), 1)
	if c := m.RGBAAt(35, 80); c != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("second glyph pixel %v", c)
	}
}

func TestRenderAxialShading(t *testing.T) {
	pdf := onePage(100, 10, "/Shading << /Sh 5 0 R >>", "/Sh sh",
		"<< /ShadingType 2 /ColorSpace /DeviceGray /Coords [0 0 100 0] /Extend [true true] "+
			"/Function << /FunctionType 2 /Domain [0 1] /C0 [0] /C1 [1] /N 1 >> >>")
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
	for x := 5; x < 100; x += 10 {
		want := (float64(x) + 0.5) / 100 * 255
		near(t, fmt.Sprintf("gradient at %d", x), float64(grey(m, x, 5)), want, 1.5)
	}
}

func TestRenderOptionalContentOff(t *testing.T) {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /OCProperties << /OCGs [5 0 R] /D << /OFF [5 0 R] >> >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /Properties << /L 5 0 R >> >> /Contents 4 0 R >>",
		stream("", "/OC /L BDC 0 g 0 0 50 50 re f EMC 0 g 50 50 10 10 re f"),
		"<< /Type /OCG /Name (Hidden) >>",
	}
	m := render(t, buildPDF(objs...), sarekpdf.RenderOptions{Scale: 1})
	near(t, "visible ink", ink(m, m.Bounds()), 100, 0.5)
}

func TestRenderEncrypted(t *testing.T) {
	doc, _ := sarekpdf.OpenBytes(onePage(100, 100, "", "0 g 10 10 20 20 re f"))
	var out bytes.Buffer
	if err := doc.Edit().Save(context.Background(), &out, sarekpdf.WithEncryption(sarekpdf.Encryption{UserPassword: "u", OwnerPassword: "o"})); err != nil {
		t.Fatal(err)
	}
	enc, err := sarekpdf.OpenBytes(out.Bytes(), sarekpdf.WithPassword("u"))
	if err != nil {
		t.Fatal(err)
	}
	img, err := enc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	near(t, "encrypted page ink", ink(img.Image(), img.Image().Bounds()), 400, 0.5)
}

func TestRenderPNGAndConcurrency(t *testing.T) {
	doc, _ := sarekpdf.OpenBytes(onePage(300, 200, "", "0 0 1 rg 10 10 100 100 re f"))
	var wg sync.WaitGroup
	sums := make([]float64, 8)
	for i := range sums {
		wg.Add(1)
		go func() {
			defer wg.Done()
			img, err := doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 1.5})
			if err != nil {
				t.Error(err)
				return
			}
			var b bytes.Buffer
			if err := img.WritePNG(&b); err != nil {
				t.Error(err)
				return
			}
			back, err := png.Decode(&b)
			if err != nil {
				t.Error(err)
				return
			}
			rgba := image.NewRGBA(back.Bounds())
			for y := 0; y < back.Bounds().Dy(); y++ {
				for x := 0; x < back.Bounds().Dx(); x++ {
					rgba.Set(x, y, back.At(x, y))
				}
			}
			sums[i] = ink(rgba, rgba.Bounds())
		}()
	}
	wg.Wait()
	for _, s := range sums[1:] {
		if s != sums[0] {
			t.Fatalf("renders differ: %v", sums)
		}
	}
	near(t, "ink", sums[0], 150*150*dark(0, 0, 255), 1)
}

func TestRenderCancelled(t *testing.T) {
	doc, _ := sarekpdf.OpenBytes(onePage(100, 100, "", "0 g 0 0 10 10 re f"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := doc.RenderPage(ctx, 1, sarekpdf.RenderOptions{}); err == nil {
		t.Error("cancelled render succeeded")
	}
}

func FuzzRenderPage(f *testing.F) {
	f.Add("0 g 10 10 50 50 re f")
	f.Add("q 1 0 0 RG 2 w [3 1] 0 d 10 10 m 90 90 l 10 90 l h S Q")
	f.Add("BT /F1 12 Tf 10 10 Td (Hi) Tj ET")
	f.Add("q 10 10 m 90 10 l 50 90 l h W* n 0 g 0 0 100 100 re f Q")
	f.Add("/Sh sh")
	f.Add("BI /W 2 /H 2 /CS /G /BPC 8 ID \x00\xff\xff\x00 EI")
	f.Add("BT /F2 50 Tf 0 10 Td (AB) Tj /F3 50 Tf (\\300B) Tj /F4 50 Tf <000A0014> Tj ET")
	f.Add("/Mul gs 1 0 0 rg 0 0 50 50 re f /Msk gs 0 0 1 rg 20 20 60 60 re f")
	f.Add("q 50 0 0 40 0 0 cm /J Do Q q 1 0 0 rg 48 0 0 24 10 50 cm /B Do Q")
	f.Add("/H gs /GK Do /Mul gs /GI Do 1 0 0 rg 0 0 50 50 re f")
	f.Add("1 0 0 0 k 0 0 99 99 re f /OPs gs 0 1 0 0 k 9 9 50 50 re f /Sep cs 0.5 scn 20 20 9 9 re f /M Do")
	jpx, _ := os.ReadFile("internal/jpx/testdata/rpcl.j2k")
	jb, _ := os.ReadFile("internal/jbig2/testdata/page.jb2")
	jbg, _ := os.ReadFile("internal/jbig2/testdata/globals.jb2")
	cff := stream("/Subtype /Type1C", string(testfont.CFF()))
	t1 := stream("", string(testfont.Type1(false)))
	cid := stream("/Subtype /CIDFontType0C", string(testfont.CIDCFF()))
	f.Fuzz(func(t *testing.T, content string) {
		pdf := onePage(100, 100, "/Font << /F1 5 0 R /F2 7 0 R /F3 8 0 R /F4 9 0 R >> /Shading << /Sh 6 0 R >> "+
			"/XObject << /J 18 0 R /B 19 0 R /GK 21 0 R /GI 22 0 R /M 23 0 R >> "+
			"/ColorSpace << /Sep [/Separation /Black /DeviceCMYK << /FunctionType 2 /Domain [0 1] /C0 [0 0 0 0] /C1 [0 0 0 1] /N 1 >>] >> "+
			"/ExtGState << /Mul << /BM /Multiply >> /H << /ca 0.5 >> /Msk << /SMask << /S /Luminosity /G 15 0 R >> >> /OPs << /OP true /OPM 1 >> >>", content,
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			"<< /ShadingType 3 /ColorSpace /DeviceRGB /Coords [50 50 0 50 50 40] /Function << /FunctionType 2 /Domain [0 1] /C0 [1 0 0] /C1 [0 0 1] /N 1 >> >>",
			"<< /Type /Font /Subtype /Type1 /BaseFont /C /FontDescriptor 10 0 R >>",
			"<< /Type /Font /Subtype /Type1 /BaseFont /T /FontDescriptor 11 0 R >>",
			"<< /Type /Font /Subtype /Type0 /BaseFont /D /Encoding /Identity-H /DescendantFonts [12 0 R] >>",
			"<< /Type /FontDescriptor /FontName /C /Flags 32 /FontFile3 13 0 R >>",
			"<< /Type /FontDescriptor /FontName /T /Flags 32 /FontFile 14 0 R >>",
			"<< /Type /Font /Subtype /CIDFontType0 /BaseFont /D /FontDescriptor 16 0 R >>",
			cff, t1,
			stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100]", content),
			"<< /Type /FontDescriptor /FontName /D /Flags 4 /FontFile3 17 0 R >>",
			cid,
			stream("/Type /XObject /Subtype /Image /Width 41 /Height 29 /Filter /JPXDecode /SMaskInData 1", string(jpx)),
			stream("/Type /XObject /Subtype /Image /Width 48 /Height 24 /ImageMask true /Filter /JBIG2Decode /DecodeParms << /JBIG2Globals 20 0 R >>", string(jb)),
			stream("", string(jbg)),
			stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Group << /S /Transparency /K true >>", content),
			stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Group << /S /Transparency /I true >>", content),
			stream("/Type /XObject /Subtype /Image /Width 2 /Height 1 /ColorSpace /DeviceRGB /BitsPerComponent 8 /SMask 24 0 R", "\xff\x80\x80\x10\x20\x30"),
			stream("/Type /XObject /Subtype /Image /Width 2 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Matte [1 1 1]", "\x80\x01"))
		doc, err := sarekpdf.OpenBytes(pdf)
		if err != nil {
			return
		}
		// Hostile content may fail to draw, but must never crash.
		if _, err := doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 1, Overprint: sarekpdf.OverprintOn}); err != nil && strings.Contains(err.Error(), "internal error") {
			t.Fatal(err)
		}
	})
}

func FuzzRenderForm(f *testing.F) {
	for _, w := range []string{
		"/FT /Tx /Rect [10 10 110 40] /V (AAA) /DA (/Helv 0 Tf 0 0 1 rg) /MK << /BC [0 0 1] /BG [1 1 0] /R 90 >>",
		"/FT /Tx /Ff 4096 /Rect [10 10 110 90] /V (A B AAAAAAAAAAAAAAAAAAAAAAAA\rB) /DA (/Helv 0 Tf 0 g) /Q 2",
		"/FT /Tx /Ff 16777216 /MaxLen 4 /Rect [10 10 110 40] /V (ABAB) /DA (/Helv 12 Tf 0 g) /MK << /BC [0] >> /BS << /S /D /D [2 1] >>",
		"/FT /Ch /Rect [10 10 110 90] /Opt [(A) [(b) (B)]] /V (b) /TI 1 /I [0 1] /DA (/Helv 9 Tf 0 g)",
		"/FT /Btn /Ff 32768 /Rect [10 10 30 30] /AS /On /MK << /CA (H) >> /DA (/ZaDb 0 Tf 1 0 0 rg)",
		"/FT /Btn /Ff 65536 /Rect [10 10 90 40] /MK << /CA (Go) /BG [0.5] >> /DA (/Helv 0 Tf 0 g)",
	} {
		f.Add(w, false)
	}
	f.Add("/FT /Tx /Rect [10 10 110 40] /V (AB) /DA (/Helv 9 Tf 0 g) /AP << /N 7 0 R >>", true)
	fonts := &sarekpdf.FallbackFonts{}
	fonts.Sans[0] = boxFont(f)
	f.Fuzz(func(t *testing.T, widget string, need bool) {
		ap := stream("/Type /XObject /Subtype /Form /BBox [0 0 100 30]", "0 g 0 0 100 30 re S /Tx BMC BT ET EMC")
		pdf := formPDF(fmt.Sprintf("/NeedAppearances %v", need), []string{"<< /Type /Annot /Subtype /Widget /F 4 " + widget + " >>"}, ap)
		doc, err := sarekpdf.OpenBytes(pdf)
		if err != nil {
			return
		}
		if _, err := doc.RenderPage(context.Background(), 1, sarekpdf.RenderOptions{Scale: 1, Annotations: true, Fonts: fonts}); err != nil && strings.Contains(err.Error(), "internal error") {
			t.Fatal(err)
		}
	})
}

func TestRenderImageKinds(t *testing.T) {
	// A 200 x 200 checkerboard of single pixels shown 20 x 20 averages to
	// mid grey.
	checker := make([]byte, 200*200)
	for i := range checker {
		if (i%200+i/200)%2 == 0 {
			checker[i] = 255
		}
	}
	// A 2 x 1 RGB image with a soft mask: the left pixel opaque, the right
	// one clear.
	rgb := string([]byte{0, 0, 0, 0, 0, 0})
	// A 4 x 1 gray image keyed out where it is 0x80..0x90.
	keyed := string([]byte{0, 0x88, 0, 0x88})
	// A 2 x 2 stencil: painted where 0 (left column).
	stencil := string([]byte{0x40, 0x40})
	// A 2 x 1 indexed image of red and green.
	indexed := string([]byte{0, 1})
	pdf := onePage(100, 100, "/XObject << /C 5 0 R /S 6 0 R /K 8 0 R /M 9 0 R /I 10 0 R >>",
		"q 20 0 0 20 0 80 cm /C Do Q "+
			"q 20 0 0 10 30 80 cm /S Do Q "+
			"q 40 0 0 10 0 60 cm /K Do Q "+
			"q 0 0 1 rg 20 0 0 20 50 70 cm /M Do Q "+
			"q 20 0 0 10 0 40 cm /I Do Q",
		stream("/Type /XObject /Subtype /Image /Width 200 /Height 200 /ColorSpace /DeviceGray /BitsPerComponent 8", string(checker)),
		stream("/Type /XObject /Subtype /Image /Width 2 /Height 1 /ColorSpace /DeviceRGB /BitsPerComponent 8 /SMask 7 0 R", rgb),
		stream("/Type /XObject /Subtype /Image /Width 2 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8", string([]byte{255, 0})),
		stream("/Type /XObject /Subtype /Image /Width 4 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Mask [128 144]", keyed),
		stream("/Type /XObject /Subtype /Image /Width 2 /Height 2 /ImageMask true /BitsPerComponent 1", stencil),
		stream("/Type /XObject /Subtype /Image /Width 2 /Height 1 /ColorSpace [/Indexed /DeviceRGB 1 <FF000000FF00>] /BitsPerComponent 8", indexed),
	)
	m := render(t, pdf, sarekpdf.RenderOptions{Scale: 1})
	for y := 2; y < 18; y += 5 {
		for x := 2; x < 18; x += 5 {
			if g := grey(m, x, y); g < 120 || g > 135 {
				t.Errorf("reduced checkerboard at (%d,%d) = %d, want mid grey", x, y, g)
			}
		}
	}
	if g := grey(m, 35, 15); g != 0 {
		t.Errorf("opaque half of the soft-masked image = %d", g)
	}
	if g := grey(m, 45, 15); g != 255 {
		t.Errorf("clear half of the soft-masked image = %d", g)
	}
	for i, want := range []int{0, 255, 0, 255} {
		if g := grey(m, 5+10*i, 35); g != want {
			t.Errorf("colour-keyed pixel %d = %d, want %d", i, g, want)
		}
	}
	if c := m.RGBAAt(55, 15); c != (color.RGBA{0, 0, 255, 255}) {
		t.Errorf("stencil painted %v, want the fill colour", c)
	}
	if g := grey(m, 65, 15); g != 255 {
		t.Errorf("stencil left %d where it should not paint", g)
	}
	if c := m.RGBAAt(5, 55); c != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("indexed pixel 0 = %v", c)
	}
	if c := m.RGBAAt(15, 55); c != (color.RGBA{0, 255, 0, 255}) {
		t.Errorf("indexed pixel 1 = %v", c)
	}
}
