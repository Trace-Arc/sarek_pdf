package sarekpdf

import (
	"context"
	"strings"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/testfont"
)

// hebrewFont covers Hebrew letters, two vowel points, Latin, digits and
// brackets.
func hebrewFont(t testing.TB) *Font {
	t.Helper()
	glyphs := append(runes(" ", 250), runes("אבגדהוזחטיכלמנסעפצקרשתםןףךץabcdefghijklmnopqrstuvwxyzABC0123456789().,-:[]", 500)...)
	// Marks with zero advance, drawn to the right of their origin (qamats,
	// below) and to the left of it (dagesh, a dot), as fonts differ.
	glyphs = append(glyphs,
		testfont.Glyph{Runes: []rune{0x05B8}, Box: &[4]int{300, -200, 400, -100}},
		testfont.Glyph{Runes: []rune{0x05BC}, Box: &[4]int{-350, 300, -250, 400}})
	f, err := LoadFont(testfont.Build(testfont.Font{Name: "Test Hebrew", Glyphs: glyphs}))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// visual returns the characters of s in the order they are drawn.
func visual(t *testing.T, s string, dir TextDirection, fonts ...*Font) string {
	t.Helper()
	runs, err := layoutText(s, fonts, dir)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	var b strings.Builder
	for _, r := range runs {
		for _, x := range r.texts {
			b.WriteString(x)
		}
	}
	return b.String()
}

func TestRightToLeftOrder(t *testing.T) {
	he := hebrewFont(t)
	for _, tc := range []struct {
		logical string
		dir     TextDirection
		visual  string
	}{
		{"abc אבג def", TextAuto, "abc גבא def"},   // Hebrew inside a Latin line
		{"אבג abc", TextAuto, "abc גבא"},           // Latin inside a Hebrew line
		{"אבג 123 דה", TextAuto, "הד 123 גבא"},     // numbers keep their order
		{"(א)", TextAuto, "(א)"},                   // brackets mirror, so they still enclose
		{"אבג abc", TextLTR, "גבא abc"},            // forced base direction
		{"abc", TextRTL, "abc"},                    // a Latin word alone
		{"אבג [abc] דה", TextAuto, "הד [abc] גבא"}, // a bracketed Latin phrase in Hebrew
		{"a\u200Fb\u200E", TextAuto, "ab"},         // direction marks are not drawn
		// Right to left, a letter's marks are written before it, last first,
		// so that reversing the line (as text extraction does) gives the
		// letter, then its marks in order.
		{"\u05E9\u05B8\u05DC", TextAuto, "\u05DC\u05B8\u05E9"},
		{"\u05E9\u05BC\u05B8\u05DC", TextAuto, "\u05DC\u05B8\u05BC\u05E9"},
	} {
		if got := visual(t, tc.logical, tc.dir, he); got != tc.visual {
			t.Errorf("%q (direction %d): drawn as %q, want %q", tc.logical, tc.dir, got, tc.visual)
		}
	}
}

// TestMarksCentredOverBase checks that each combining mark is moved so
// its outline is centred over its base letter, whatever side of its
// origin the font drew it on, and that marks add no width.
func TestMarksCentredOverBase(t *testing.T) {
	he := hebrewFont(t)
	runs, err := layoutText("\u05E9\u05BC\u05B8\u05DC", []*Font{he}, TextAuto)
	if err != nil || len(runs) != 1 {
		t.Fatal(err, runs)
	}
	r := runs[0] // written: lamed, shin's marks (qamats, dagesh), shin
	if len(r.glyphs) != 4 || r.texts[0] != "\u05DC" || r.texts[3] != "\u05E9" {
		t.Fatalf("drawn %q", r.texts)
	}
	// Shin's origin is at 500 (after lamed); a 100-unit mark is centred
	// when its outline starts 200 after it, whichever side of its origin
	// the font drew it on.
	for k, lo := range map[int]float64{2: -350, 1: 300} { // dagesh, qamats
		if start := r.xs[k] + lo; start != 500+200 {
			t.Errorf("mark %q outline starts at %v, want 700", r.texts[k], start)
		}
	}
	if r.width != 1000 {
		t.Errorf("run width %v, want 1000 (marks add no width)", r.width)
	}
	c := NewCanvas()
	c.SetFont(10, he)
	if a, b := c.MeasureText("\u05E9\u05BC\u05B8"), c.MeasureText("\u05E9"); a != b {
		t.Errorf("marks change the measured width: %v vs %v", a, b)
	}
}

func TestRightToLeftRoundTrip(t *testing.T) {
	he := hebrewFont(t)
	out := drawDoc(t, func(c *Canvas) {
		c.SetFont(14, he)
		c.FillText(40, 50, "שלום עולם")
	})
	text, _ := out.Text(context.Background())
	if got := strings.TrimSpace(text); got != "שלום עולם" {
		t.Fatalf("extracted %q", got)
	}
}

func TestTextDirectionState(t *testing.T) {
	he := hebrewFont(t)
	c := NewCanvas()
	c.SetFont(10, he)
	c.SetTextDirection(TextRTL)
	c.Save()
	c.SetTextDirection(TextLTR)
	c.Restore()
	if c.font.dir != TextRTL {
		t.Error("Restore did not restore the text direction")
	}
	c.SetFont(12, he) // a new font keeps the direction
	if c.font.dir != TextRTL {
		t.Error("SetFont reset the text direction")
	}
	c.SetTextDirection(9)
	if c.Err() == nil {
		t.Error("invalid direction accepted")
	}
}

func TestStillRefusedScripts(t *testing.T) {
	he := hebrewFont(t)
	for _, s := range []string{"ܫܠܡܐ", "ආයුබෝවන්", "សួស្តី"} {
		c := NewCanvas()
		c.SetFont(12, he)
		c.FillText(0, 10, s)
		if c.Err() == nil || !strings.Contains(c.Err().Error(), "shaping") {
			t.Errorf("%q: %v", s, c.Err())
		}
	}
}

func BenchmarkFillTextHebrew(b *testing.B) {
	he := hebrewFont(b)
	line := "הצעת מחיר 2026 עבור (abc) שלום עולם 123.45 סה\"כ"
	line = strings.ReplaceAll(line, "\"", "")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := NewCanvas()
		c.SetFont(10, he)
		for y := 0; y < 50; y++ {
			c.FillText(10, float64(10+12*y), line)
		}
		if _, err := c.Overlay(); err != nil {
			b.Fatal(err)
		}
	}
}
