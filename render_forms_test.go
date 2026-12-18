package sarekpdf_test

import (
	"fmt"
	"image"
	"strings"
	"testing"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
)

// formPDF is a 200 by 100 page whose form has the given widgets (objects
// 6 on) and more objects after them; acro adds to the form dictionary.
func formPDF(acro string, widgets []string, more ...string) []byte {
	var refs []string
	for i := range widgets {
		refs = append(refs, fmt.Sprintf("%d 0 R", 6+i))
	}
	r := strings.Join(refs, " ")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [" + r + "] /DR << /Font << /Helv 5 0 R >> >> /DA (/Helv 0 Tf 0 g) " + acro + " >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 100] /Annots [" + r + "] /Contents 4 0 R >>",
		stream("", ""),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
	}
	objs = append(objs, widgets...)
	return buildPDF(append(objs, more...)...)
}

// inkBox returns the bounds of the pixels that pass keep.
func inkBox(m *image.RGBA, keep func(r, g, b uint8) bool) image.Rectangle {
	var box image.Rectangle
	for y := m.Rect.Min.Y; y < m.Rect.Max.Y; y++ {
		for x := m.Rect.Min.X; x < m.Rect.Max.X; x++ {
			c := m.RGBAAt(x, y)
			if keep(c.R, c.G, c.B) {
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return box
}

func isDark(r, g, b uint8) bool { return int(r)+int(g)+int(b) < 200 }
func isBlue(r, g, b uint8) bool { return b > 200 && r < 60 && g < 60 }

func formRender(t *testing.T, pdf []byte) *image.RGBA {
	fonts := &sarekpdf.FallbackFonts{}
	fonts.Sans[0] = boxFont(t)
	return render(t, pdf, sarekpdf.RenderOptions{Scale: 1, Fonts: fonts, Annotations: true})
}

func TestRenderTextField(t *testing.T) {
	// No appearance stream: the value is drawn in the DA's font, size
	// and colour, at Helvetica's widths (667 units for A).
	w := "<< /Type /Annot /Subtype /Widget /FT /Tx /T (a) /Rect [10 10 110 40] /F 4 /V (AAA) /DA (/Helv 20 Tf 0 0 1 rg) >>"
	m := formRender(t, formPDF("", []string{w}))
	box := inkBox(m, isBlue)
	// Three glyphs 13.3 points apart, each stretched to 8 wide, from
	// x = 12.
	if box.Min.X < 12 || box.Min.X > 17 || box.Dx() < 31 || box.Dx() > 37 {
		t.Errorf("text spans %v", box)
	}
	// Centred vertically: the glyphs are 14 tall on a baseline 10 above
	// the field's bottom.
	if box.Max.Y < 100-21 || box.Max.Y > 100-19 {
		t.Errorf("baseline at %d", 100-box.Max.Y)
	}
	if v := inkBox(render(t, formPDF("", []string{w}), sarekpdf.RenderOptions{Scale: 1}), isBlue); !v.Empty() {
		t.Errorf("drawn without annotations: %v", v)
	}
	// Centred text.
	c := strings.Replace(w, "/F 4", "/F 4 /Q 1", 1)
	box = inkBox(formRender(t, formPDF("", []string{c})), isBlue)
	if mid := (box.Min.X + box.Max.X) / 2; mid < 58 || mid > 62 {
		t.Errorf("centred text spans %v", box)
	}
}

func TestRenderNeedAppearances(t *testing.T) {
	// The file's appearance has a red border and an old value; with
	// NeedAppearances the value is drawn anew and the border kept.
	ap := stream("/Type /XObject /Subtype /Form /BBox [0 0 100 30] /Resources << /Font << /Helv 5 0 R >> >>",
		"1 0 0 RG 2 w 1 1 98 28 re S /Tx BMC BT /Helv 20 Tf 0 0 1 rg 60 0 Td (A) Tj ET EMC")
	w := "<< /Type /Annot /Subtype /Widget /FT /Tx /T (a) /Rect [10 10 110 40] /F 4 /V (AA) /DA (/Helv 20 Tf 0 0 1 rg) /AP << /N 7 0 R >> >>"
	for _, need := range []bool{false, true} {
		m := formRender(t, formPDF(fmt.Sprintf("/NeedAppearances %v", need), []string{w}, ap))
		box := inkBox(m, isBlue)
		red := inkBox(m, func(r, g, b uint8) bool { return r > 200 && g < 60 && b < 60 })
		if red.Dx() < 95 {
			t.Errorf("need %v: border %v", need, red)
		}
		left := box.Min.X < 30
		if box.Empty() || left != need {
			t.Errorf("need %v: text at %v", need, box)
		}
	}
}

func TestRenderCheckBox(t *testing.T) {
	for _, state := range []string{"Yes", "Off"} {
		w := "<< /Type /Annot /Subtype /Widget /FT /Btn /T (c) /Rect [10 10 40 40] /F 4 /AS /" + state +
			" /V /" + state + " /MK << /BC [0 0 1] >> /DA (/ZaDb 0 Tf 0 g) >>"
		m := formRender(t, formPDF("", []string{w}))
		if b := inkBox(m, isBlue); b.Dx() < 28 || b.Dy() < 28 {
			t.Errorf("%s: border %v", state, b)
		}
		mark := inkBox(m, isDark)
		if on := !mark.Empty(); on != (state == "Yes") {
			t.Errorf("%s: mark %v", state, mark)
		}
		if state == "Yes" && (mark.Min.X < 12 || mark.Max.X > 38) {
			t.Errorf("mark %v outside the box", mark)
		}
	}
}

func TestRenderChoiceFields(t *testing.T) {
	// A combo box shows the display text of the chosen export value.
	combo := "<< /Type /Annot /Subtype /Widget /FT /Ch /Ff 131072 /T (k) /Rect [10 60 110 90] /F 4 /Opt [[(e) (AAA)]] /V (e) /DA (/Helv 20 Tf 0 0 1 rg) >>"
	if b := inkBox(formRender(t, formPDF("", []string{combo})), isBlue); b.Dx() < 24 {
		t.Errorf("combo shows %v", b)
	}
	// A list box highlights its selected option.
	list := "<< /Type /Annot /Subtype /Widget /FT /Ch /T (l) /Rect [10 10 110 50] /F 4 /Opt [(A) (B)] /V (B) /DA (/Helv 12 Tf 0 g) >>"
	m := formRender(t, formPDF("", []string{list}))
	hl := inkBox(m, func(r, g, b uint8) bool { return r > 140 && r < 165 && g > 180 && g < 205 && b > 205 && b < 230 })
	// The second line: 12 points tall from 2 + 12 below the top.
	if hl.Empty() || hl.Min.Y < 100-50+13 || hl.Min.Y > 100-50+16 {
		t.Errorf("highlight %v", hl)
	}
}

func TestRenderCombAndRotation(t *testing.T) {
	// Five cells of 19.2 points: two glyphs centred in the first two.
	comb := "<< /Type /Annot /Subtype /Widget /FT /Tx /Ff 16777216 /MaxLen 5 /T (n) /Rect [10 10 110 40] /F 4 /V (AA) /DA (/Helv 20 Tf 0 0 1 rg) >>"
	m := formRender(t, formPDF("", []string{comb}))
	// The glyphs' left edges, along a row through them: each glyph is
	// centred in its cell, so they are a cell apart, the first starting
	// in the first cell.
	var starts []int
	for x, in := 0, false; x < 200; x++ {
		c := m.RGBAAt(x, 75)
		blue := isBlue(c.R, c.G, c.B)
		if blue && !in {
			starts = append(starts, x)
		}
		in = blue
	}
	if len(starts) != 2 || starts[0] < 14 || starts[0] > 26 || starts[1]-starts[0] < 18 || starts[1]-starts[0] > 21 {
		t.Errorf("comb glyphs start at %v", starts)
	}
	// Turned 90 degrees, the text runs up the field.
	rot := "<< /Type /Annot /Subtype /Widget /FT /Tx /T (r) /Rect [10 10 40 90] /F 4 /MK << /R 90 >> /V (AAA) /DA (/Helv 20 Tf 0 0 1 rg) >>"
	box := inkBox(formRender(t, formPDF("", []string{rot})), isBlue)
	if box.Dy() < 24 || box.Dx() > 16 {
		t.Errorf("rotated text spans %v", box)
	}
}

func TestRenderCheckMarkColour(t *testing.T) {
	// A stroked mark (a cross) takes the default appearance's colour.
	w := "<< /Type /Annot /Subtype /Widget /FT /Btn /T (x) /Rect [10 10 40 40] /F 4 /AS /Yes /V /Yes /MK << /CA (8) >> /DA (/ZaDb 0 Tf 1 0 0 rg) >>"
	m := formRender(t, formPDF("", []string{w}))
	red := inkBox(m, func(r, g, b uint8) bool { return r > 200 && g < 60 && b < 60 })
	if red.Dx() < 10 || red.Dy() < 10 || !inkBox(m, isDark).Empty() {
		t.Errorf("cross: red %v", red)
	}
}
