// Command flow shows document generation: it lays out a report with
// headings, justified paragraphs, right-to-left text and a table whose
// header row repeats on every page, numbers the pages, and writes it as
// a new PDF. With -append, the report is added after the pages of an
// existing PDF instead.
//
// -font names TrueType fonts (.ttf or .ttc), comma-separated: the first
// sets the text and the others are fallbacks for characters it lacks,
// such as Arabic or Hebrew letters. -bold names a bold font for headings.
// -images names JPEG or PNG files, comma-separated, shown in a table of
// photographs with captions.
//
//	go run ./examples/flow -font regular.ttf[,fallback.ttf] [-bold bold.ttf] [-images a.jpg,b.png] [-out report.pdf] [-append in.pdf] [-rows 40]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
)

func main() {
	fontList := flag.String("font", "", "TrueType fonts, comma-separated (first preferred)")
	boldPath := flag.String("bold", "", "TrueType font for headings (default: the first -font)")
	out := flag.String("out", "report.pdf", "output PDF")
	appendTo := flag.String("append", "", "existing PDF to append the report to")
	rows := flag.Int("rows", 40, "rows in the table")
	imageList := flag.String("images", "", "JPEG or PNG files to show, comma-separated")
	flag.Parse()
	fonts, err := loadFonts(*fontList)
	if err != nil || len(fonts) == 0 {
		fmt.Fprintln(os.Stderr, "usage: flow -font regular.ttf[,fallback.ttf] [-bold bold.ttf] [-out report.pdf]", err)
		os.Exit(2)
	}
	bold := fonts
	if *boldPath != "" {
		b, err := loadFonts(*boldPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "flow:", err)
			os.Exit(1)
		}
		bold = append(b, fonts[1:]...)
	}
	var images []*sarekpdf.Image
	for _, path := range strings.Split(*imageList, ",") {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		var img *sarekpdf.Image
		if err == nil {
			img, err = sarekpdf.LoadImage(data)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "flow:", path+":", err)
			os.Exit(1)
		}
		images = append(images, img)
	}
	if err := run(*out, *appendTo, report(fonts, bold, *rows, images), fonts); err != nil {
		fmt.Fprintln(os.Stderr, "flow:", err)
		os.Exit(1)
	}
}

func loadFonts(list string) ([]*sarekpdf.Font, error) {
	var fonts []*sarekpdf.Font
	for _, path := range strings.Split(list, ",") {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		f, err := sarekpdf.LoadFont(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		fonts = append(fonts, f)
	}
	return fonts, nil
}

func report(fonts, bold []*sarekpdf.Font, rows int, images []*sarekpdf.Image) *sarekpdf.Flow {
	grey, rule := sarekpdf.RGB(0x55, 0x55, 0x55), sarekpdf.RGB(0xBB, 0xBB, 0xBB)
	f := sarekpdf.NewFlow(sarekpdf.Style{Fonts: fonts, Size: 10, LineHeight: 1.35})
	root := f.Root()

	h := f.Block(root, sarekpdf.Style{Fonts: bold, Size: 18, Margin: sarekpdf.Edges{Bottom: 4}})
	f.Text(h, "Quarterly inspection report")
	sub := f.Block(root, sarekpdf.Style{Color: grey, Margin: sarekpdf.Edges{Bottom: 12}})
	f.Text(sub, "Generated with sarek_pdf: text is laid out, shaped and paginated by the library.")

	p := f.Block(root, sarekpdf.Style{Align: sarekpdf.AlignJustify, Margin: sarekpdf.Edges{Bottom: 8}})
	f.Text(p, "Every paragraph is broken into lines between words and justified by widening its spaces. ")
	em := f.Span(p, sarekpdf.Style{Fonts: bold})
	f.Text(em, "Styled spans")
	f.Text(p, " flow with the text around them. Paragraphs avoid leaving a single line at the bottom or "+
		"the top of a page, and table rows move to the next page rather than being cut, unless a row "+
		"is taller than a whole page, in which case it is split between lines.")

	if fonts[len(fonts)-1].Has('ع') {
		ar := f.Block(root, sarekpdf.Style{Direction: sarekpdf.TextRTL, Margin: sarekpdf.Edges{Bottom: 8},
			Padding: sarekpdf.Edges{Top: 6, Right: 8, Bottom: 6, Left: 8}, Background: sarekpdf.RGB(0xF3, 0xF6, 0xFA),
			Border: sarekpdf.Border{Width: sarekpdf.Edges{Right: 3}, Color: *sarekpdf.RGB(0x2F, 0x6F, 0xB3)}})
		f.Text(ar, "تُكتب الفقرات العربية من اليمين إلى اليسار، وتبقى الأرقام مثل 2026 والكلمات اللاتينية مثل PDF في ترتيبها الصحيح.")
	}

	if len(images) > 0 {
		h := f.Block(root, sarekpdf.Style{Fonts: bold, Size: 13, Margin: sarekpdf.Edges{Top: 6, Bottom: 6}})
		f.Text(h, "Photographs")
		pics := f.Table(root, sarekpdf.Style{CellSpacing: 6, Margin: sarekpdf.Edges{Bottom: 8}},
			sarekpdf.Percent(50), sarekpdf.Percent(50))
		var row sarekpdf.Node
		for i, img := range images {
			if i%2 == 0 {
				row = f.Row(pics, sarekpdf.Style{})
			}
			c := f.Cell(row, sarekpdf.Style{Background: sarekpdf.RGB(0xF3, 0xF6, 0xFA),
				Padding: sarekpdf.Edges{Top: 6, Right: 6, Bottom: 6, Left: 6}})
			w, h := img.Size()
			f.Image(c, img, sarekpdf.Style{Align: sarekpdf.AlignCenter}, 0, 160) // 160pt tall, or less to fit
			cap := f.Block(c, sarekpdf.Style{Size: 8, Color: grey, Align: sarekpdf.AlignCenter, Margin: sarekpdf.Edges{Top: 4}})
			f.Text(cap, fmt.Sprintf("Photograph %d (%d×%d pixels)", i+1, w, h))
		}
	}

	h2 := f.Block(root, sarekpdf.Style{Fonts: bold, Size: 13, Margin: sarekpdf.Edges{Top: 6, Bottom: 6}})
	f.Text(h2, "Findings")
	cell := sarekpdf.Style{Padding: sarekpdf.Edges{Top: 4, Right: 5, Bottom: 4, Left: 5},
		Border: sarekpdf.Border{Width: sarekpdf.Edges{Bottom: 0.5}, Color: *rule}}
	head := cell
	head.Fonts, head.Background, head.Color = bold, sarekpdf.RGB(0x2F, 0x6F, 0xB3), sarekpdf.RGB(255, 255, 255)
	tb := f.Table(root, sarekpdf.Style{}, sarekpdf.Points(28), sarekpdf.Percent(22), sarekpdf.AutoWidth, sarekpdf.Points(60))
	hr := f.HeaderRow(tb, sarekpdf.Style{})
	for _, s := range []string{"#", "Area", "Observation", "Status"} {
		f.Text(f.Cell(hr, head), s)
	}
	notes := []string{
		"Surface finish within tolerance.",
		"Minor corrosion on the lower flange; schedule cleaning and a protective coating before the next inspection cycle.",
		"Fasteners re-torqued to specification. All readings recorded in the maintenance log.",
	}
	for i := 0; i < rows; i++ {
		r := f.Row(tb, sarekpdf.Style{})
		f.Text(f.Cell(r, cell), fmt.Sprint(i+1))
		f.Text(f.Cell(r, cell), fmt.Sprintf("Section %c-%d", 'A'+i%5, 10+i))
		f.Text(f.Cell(r, cell), notes[i%len(notes)])
		status := cell
		status.Align = sarekpdf.AlignCenter
		f.Text(f.Cell(r, status), []string{"Open", "Closed", "Review"}[i%3])
	}
	return f
}

func run(out, appendTo string, f *sarekpdf.Flow, fonts []*sarekpdf.Font) error {
	ctx := context.Background()
	pl := sarekpdf.PageLayout{Width: sarekpdf.A4Width, Height: sarekpdf.A4Height,
		Margin: sarekpdf.Edges{Top: 56, Right: 50, Bottom: 56, Left: 50}}
	pl.Decorate = func(page int, c *sarekpdf.Canvas) {
		c.SetFont(8, fonts...)
		c.SetFillColor(*sarekpdf.RGB(0x88, 0x88, 0x88))
		label := fmt.Sprintf("Page %d", page)
		c.FillText(pl.Width-50-c.MeasureText(label), pl.Height-30, label)
	}
	w, err := os.Create(out)
	if err != nil {
		return err
	}
	defer w.Close()
	if appendTo == "" {
		n, err := sarekpdf.WriteFlow(ctx, w, f, pl)
		if err == nil {
			fmt.Printf("wrote %d pages to %s\n", n, out)
		}
		return err
	}
	doc, err := sarekpdf.Open(appendTo)
	if err != nil {
		return err
	}
	e := doc.Edit()
	n, err := e.AddFlow(ctx, f, pl)
	if err != nil {
		return err
	}
	fmt.Printf("appended %d pages to %s in %s\n", n, appendTo, out)
	return e.Save(ctx, w)
}
