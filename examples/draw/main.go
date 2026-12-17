// Command draw shows the drawing and annotation APIs: it draws a set of
// shapes on top of a page of an existing PDF, adds a sticky note with a
// reply and two links, and writes the result to a new file. With
// -readonly the file is encrypted so that it opens without a password but
// readers allow only printing and copying. With -font, a TrueType font
// (.ttf or .ttc) is embedded and used to write a caption; further fonts,
// separated by commas, are fallbacks for characters the first one lacks.
//
//	go run ./examples/draw -in input.pdf -out drawn.pdf [-page 1] [-readonly] [-font a.ttf,b.ttf]
package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"strings"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
	"github.com/Trace-Arc/sarek_pdf/model"
)

func main() {
	in := flag.String("in", "", "input PDF")
	out := flag.String("out", "drawn.pdf", "output PDF")
	page := flag.Int("page", 1, "page to draw on")
	readonly := flag.Bool("readonly", false, "encrypt: allow printing and copying only")
	fontList := flag.String("font", "", "TrueType fonts for a caption, comma-separated (first preferred)")
	flag.Parse()
	if *in == "" {
		fmt.Fprintln(os.Stderr, "usage: draw -in input.pdf [-out drawn.pdf] [-page 1]")
		os.Exit(2)
	}
	var fonts []*sarekpdf.Font
	for _, path := range strings.Split(*fontList, ",") {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err == nil {
			var f *sarekpdf.Font
			if f, err = sarekpdf.LoadFont(data); err == nil {
				fonts = append(fonts, f)
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "draw:", path+":", err)
			os.Exit(1)
		}
	}
	if err := run(*in, *out, *page, *readonly, fonts); err != nil {
		fmt.Fprintln(os.Stderr, "draw:", err)
		os.Exit(1)
	}
}

func run(in, out string, n int, readonly bool, fonts []*sarekpdf.Font) error {
	doc, err := sarekpdf.Open(in)
	if err != nil {
		return err
	}
	defer doc.Close()

	ed := doc.Edit()
	p, err := ed.Page(n)
	if err != nil {
		return err
	}
	if err := p.DrawCanvas(showcase()); err != nil {
		return err
	}
	if len(fonts) > 0 {
		if err := p.DrawCanvas(caption(fonts)); err != nil {
			return err
		}
	}
	if err := annotate(p, ed.PageCount(), readonly); err != nil {
		return err
	}

	f, err := os.Create(out)
	if err != nil {
		return err
	}
	var opts []sarekpdf.SaveOption
	if readonly {
		opts = append(opts, sarekpdf.WithEncryption(sarekpdf.Encryption{
			Permissions: sarekpdf.PermPrint | sarekpdf.PermPrintHighQuality | sarekpdf.PermCopy | sarekpdf.PermAccessibility,
		}))
	}
	if err := ed.Save(context.Background(), f, opts...); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	w, h := p.Size()
	fmt.Printf("drew on page %d (%.0f x %.0f pt) of %s, wrote %s\n", n, w, h, in, out)
	return nil
}

// caption writes a few lines of text in several scripts with the given
// fonts, below the shapes. Characters none of the fonts has make the
// canvas report an error naming them.
func caption(fonts []*sarekpdf.Font) *sarekpdf.Canvas {
	c := sarekpdf.NewCanvas()
	c.SetFillColor(model.Color{R: 30, G: 40, B: 90})
	c.SetFont(18, fonts...)
	c.FillText(40, 345, "Text with embedded fonts — "+fonts[0].Name())
	c.SetFont(12, fonts...)
	line := "Latin: Zoë Müller · Ελληνικά · Русский"
	if hasAll(fonts, "中文日本語한국어") {
		line += " · 中文 · 日本語 · 한국어"
	}
	c.FillText(40, 368, line)
	y := 388.0
	if hasAll(fonts, "שלוםעולם") {
		// Right-to-left text, with a number inside, ordered automatically.
		c.FillText(40, y, "עברית: שלום עולם 2026")
		y += 20
	}
	if hasAll(fonts, "مرحبابالعالم") {
		// Arabic letters join and take their contextual forms.
		c.FillText(40, y, "العربية: مرحبا بالعالم 2026")
	}
	return c
}

func hasAll(fonts []*sarekpdf.Font, s string) bool {
	for _, r := range s {
		found := false
		for _, f := range fonts {
			found = found || f.Has(r)
		}
		if !found {
			return false
		}
	}
	return true
}

// annotate adds a sticky note with a reply, a link to the last page and a
// link to a web page, beside the shapes.
func annotate(p *sarekpdf.EditPage, last int, locked bool) error {
	note, err := p.AddNote(sarekpdf.Note{
		At:       model.Point{X: 600, Y: 50},
		Author:   "Zoë",
		Subject:  "Example",
		Contents: "Sticky notes take text in any script:\nسلام · 你好 · Привет",
		Locked:   locked,
	})
	if err != nil {
		return err
	}
	if _, err := p.AddNote(sarekpdf.Note{
		At: model.Point{X: 625, Y: 50}, Author: "Ana", Contents: "A reply, shown as a thread.",
		ReplyTo: note, Icon: sarekpdf.IconNote, Color: model.Color{R: 120, G: 200, B: 255},
	}); err != nil {
		return err
	}
	// The pie chart goes to the last page; the star opens a web page.
	if err := p.AddLink(sarekpdf.Link{Rect: model.Rect{X0: 50, Y0: 210, X1: 150, Y1: 310}, Page: last}); err != nil {
		return err
	}
	return p.AddLink(sarekpdf.Link{Rect: model.Rect{X0: 465, Y0: 215, X1: 555, Y1: 305}, URL: "https://pkg.go.dev/github.com/Trace-Arc/sarek_pdf"})
}

// showcase draws one of each kind of shape and style, starting 40 points
// from the top-left corner of the page.
func showcase() *sarekpdf.Canvas {
	var (
		red    = model.Color{R: 220, G: 40, B: 40}
		blue   = model.Color{R: 30, G: 90, B: 220}
		green  = model.Color{R: 20, G: 160, B: 80}
		orange = model.Color{R: 245, G: 150, B: 20}
		dark   = model.Color{R: 40, G: 40, B: 40}
	)
	c := sarekpdf.NewCanvas()
	c.Translate(40, 40)

	// A filled rectangle with an outline.
	c.SetFillColor(red)
	c.SetStrokeColor(dark)
	c.SetLineWidth(2)
	c.Rect(0, 0, 100, 60)
	c.FillStroke(sarekpdf.NonZero)

	// A rounded rectangle, half transparent.
	c.Save()
	c.SetOpacity(1, 0.5)
	c.SetFillColor(blue)
	c.RoundedRect(60, 30, 120, 70, 14)
	c.Fill(sarekpdf.NonZero)
	c.Restore()

	// A circle and an ellipse outline.
	c.SetStrokeColor(green)
	c.SetLineWidth(4)
	c.Circle(240, 40, 35)
	c.Stroke()
	c.Ellipse(340, 40, 50, 25)
	c.Stroke()

	// A dashed line with round caps.
	c.SetStrokeColor(dark)
	c.SetLineWidth(3)
	c.SetLineCap(sarekpdf.RoundCap)
	c.SetDash([]float64{10, 8}, 0)
	c.MoveTo(0, 130)
	c.LineTo(390, 130)
	c.Stroke()
	c.SetDash(nil, 0)

	// A pie chart from arcs.
	slices := []struct {
		share float64
		col   model.Color
	}{{0.45, red}, {0.30, blue}, {0.25, orange}}
	start := -math.Pi / 2
	for _, s := range slices {
		sweep := s.share * 2 * math.Pi
		c.SetFillColor(s.col)
		c.MoveTo(60, 220)
		c.Arc(60, 220, 50, start, sweep)
		c.ClosePath()
		c.Fill(sarekpdf.NonZero)
		start += sweep
	}

	// A smooth curve and an arrow made of a polyline and a polygon.
	c.SetStrokeColor(blue)
	c.SetLineWidth(2.5)
	c.MoveTo(140, 250)
	c.CurveTo(180, 160, 240, 300, 290, 200)
	c.Stroke()
	c.SetStrokeColor(dark)
	c.Polyline(model.Point{X: 310, Y: 250}, model.Point{X: 380, Y: 190})
	c.Stroke()
	c.SetFillColor(dark)
	c.Polygon(model.Point{X: 390, Y: 182}, model.Point{X: 366, Y: 188}, model.Point{X: 380, Y: 204})
	c.Fill(sarekpdf.NonZero)

	// Stripes clipped to a star (the even-odd rule leaves its centre out).
	c.Save()
	star := make([]model.Point, 5)
	for i := range star {
		a := -math.Pi/2 + float64(i)*4*math.Pi/5
		star[i] = model.Point{X: 470 + 45*math.Cos(a), Y: 220 + 45*math.Sin(a)}
	}
	c.Polygon(star...)
	c.Clip(sarekpdf.EvenOdd)
	c.SetStrokeColor(orange)
	c.SetLineWidth(4)
	for x := 420.0; x < 530; x += 10 {
		c.MoveTo(x, 170)
		c.LineTo(x+20, 270)
	}
	c.Stroke()
	c.Restore()
	return c
}
