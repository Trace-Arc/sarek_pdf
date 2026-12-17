package sarekpdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/Trace-Arc/sarek_pdf/model"
	"testing"
)

var testPage = PageLayout{Width: 300, Height: 200, Margin: Edges{Top: 20, Right: 20, Bottom: 20, Left: 20}}

func writeFlow(t testing.TB, f *Flow, pl PageLayout, opts ...SaveOption) ([]byte, int) {
	t.Helper()
	var buf bytes.Buffer
	n, err := WriteFlow(context.Background(), &buf, f, pl, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), n
}

func sortedWords(s string) []string {
	w := strings.Fields(s)
	sort.Strings(w)
	return w
}

// sampleFlow has a heading, justified paragraphs long enough for several
// pages, a right-to-left paragraph and a table with a header row.
func sampleFlow(t testing.TB, latin, he *Font) (*Flow, string) {
	var all strings.Builder
	f := NewFlow(Style{Fonts: []*Font{latin, he}, Size: 10})
	text := func(n Node, s string) {
		f.Text(n, s)
		all.WriteString(s + " ")
	}
	text(f.Block(f.Root(), Style{Size: 16, Margin: Edges{Bottom: 6}}), "Report 2026")
	for i := 0; i < 4; i++ {
		p := f.Block(f.Root(), Style{Align: AlignJustify, Margin: Edges{Bottom: 6}})
		text(p, fmt.Sprintf("Paragraph %d has words that wrap over several lines, and ", i))
		text(f.Span(p, Style{Color: RGB(200, 0, 0)}), "coloured words")
		text(p, " inside it.")
	}
	text(f.Block(f.Root(), Style{Direction: TextRTL, Background: RGB(240, 240, 240)}), "שלום עולם 123 abc")
	tb := f.Table(f.Root(), Style{CellSpacing: 1}, Points(40), AutoWidth)
	cell := Style{Padding: Edges{Top: 2, Right: 2, Bottom: 2, Left: 2}, Border: Border{Width: Edges{Bottom: 1}}}
	hr := f.HeaderRow(tb, Style{})
	f.Text(f.Cell(hr, cell), "No")
	f.Text(f.Cell(hr, cell), "Item")
	for i := 0; i < 12; i++ {
		r := f.Row(tb, Style{})
		text(f.Cell(r, cell), fmt.Sprint(i+1))
		text(f.Cell(r, cell), fmt.Sprintf("Entry %d of the table", i+1))
	}
	if err := f.Err(); err != nil {
		t.Fatal(err)
	}
	return f, all.String()
}

// TestFlowRoundTrip checks Constitution Article 3.5: every word given to
// a flow is extracted back from the generated document.
func TestFlowRoundTrip(t *testing.T) {
	f, want := sampleFlow(t, latinFont(t), hebrewFont(t))
	data, pages := writeFlow(t, f, testPage)
	if pages < 3 {
		t.Fatalf("%d pages", pages)
	}
	d := mustOpen(t, data)
	if d.NumPages() != pages {
		t.Fatalf("page count %d, WriteFlow said %d", d.NumPages(), pages)
	}
	got, err := d.Text(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Header rows repeat on every page the table spans: leave them out.
	var words []string
	for _, w := range strings.Fields(got) {
		if w != "No" && w != "Item" {
			words = append(words, w)
		}
	}
	sort.Strings(words)
	if w := sortedWords(want); strings.Join(words, " ") != strings.Join(w, " ") {
		t.Fatalf("extracted words differ\n got %q\nwant %q", words, w)
	}
	if n := strings.Count(got, "Item"); n < 2 {
		t.Fatalf("header row on %d pages, want it repeated", n)
	}
	if !strings.Contains(got, "שלום עולם") {
		t.Fatalf("right-to-left text not in reading order: %q", got)
	}
}

func TestWriteFlowDeterministicAndConcurrent(t *testing.T) {
	f, _ := sampleFlow(t, latinFont(t), hebrewFont(t))
	first, _ := writeFlow(t, f, testPage)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var buf bytes.Buffer
			if _, err := WriteFlow(context.Background(), &buf, f, testPage); err != nil {
				t.Error(err)
				return
			}
			if !bytes.Equal(buf.Bytes(), first) {
				t.Error("output differs between layouts of one flow")
			}
		}()
	}
	wg.Wait()
}

func TestWriteFlowEncryptedAndDecorated(t *testing.T) {
	latin := latinFont(t)
	f := NewFlow(Style{Fonts: []*Font{latin}, Size: 10})
	for i := 0; i < 30; i++ {
		f.Text(f.Block(f.Root(), Style{}), fmt.Sprintf("Line %d", i))
	}
	pl := testPage
	pl.Decorate = func(page int, c *Canvas) {
		c.SetFont(8, latin)
		c.FillText(20, 190, fmt.Sprintf("Page %d", page))
	}
	data, pages := writeFlow(t, f, pl, WithEncryption(Encryption{UserPassword: "u", OwnerPassword: "o"}))
	if _, err := OpenBytes(data); err == nil {
		t.Fatal("opened without a password")
	}
	d, err := OpenBytes(data, WithPassword("u"))
	if err != nil {
		t.Fatal(err)
	}
	text, _ := d.Text(context.Background())
	for p := 1; p <= pages; p++ {
		if !strings.Contains(text, fmt.Sprintf("Page %d", p)) {
			t.Fatalf("no page number %d in %q", p, text)
		}
	}
}

func TestAddFlowAppendsPages(t *testing.T) {
	e := mustOpen(t, onePage("", "BT /F1 12 Tf 72 700 Td (Original) Tj ET",
		"/Resources << /Font << /F1 << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> >> >>")).Edit()
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 12})
	f.Text(f.Root(), "Appendix text")
	n, err := e.AddFlow(context.Background(), f, testPage)
	if err != nil || n != 1 {
		t.Fatalf("added %d pages, err %v", n, err)
	}
	d := mustOpen(t, save(t, e))
	if d.NumPages() != 2 {
		t.Fatalf("%d pages", d.NumPages())
	}
	text, _ := d.Text(context.Background())
	if !strings.Contains(text, "Appendix text") {
		t.Fatalf("text %q", text)
	}
	// A failed layout adds nothing.
	bad := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 12})
	bad.Text(bad.Root(), "missing glyph ✓")
	if _, err := e.AddFlow(context.Background(), bad, testPage); err == nil {
		t.Fatal("no error for a character no font has")
	}
	if e.PageCount() != 2 {
		t.Fatalf("failed AddFlow left %d pages", e.PageCount())
	}
}

func TestFlowErrors(t *testing.T) {
	latin := latinFont(t)
	fonts := []*Font{latin}
	cases := map[string]func() error{
		"root without fonts": func() error { return NewFlow(Style{Size: 10}).Err() },
		"span with a box": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			f.Span(f.Root(), Style{Padding: Edges{Top: 1}})
			return f.Err()
		},
		"control character": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			f.Text(f.Root(), "a\x00b")
			return f.Err()
		},
		"unsupported script": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			f.Text(f.Root(), "ආයුබෝවන්")
			return f.Err()
		},
		"cell outside a row": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			f.Cell(f.Root(), Style{})
			return f.Err()
		},
		"too many cells": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			r := f.Row(f.Table(f.Root(), Style{}, AutoWidth), Style{})
			f.Cell(r, Style{})
			f.Cell(r, Style{})
			return f.Err()
		},
		"bad node": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			f.Text(Node(99), "x")
			return f.Err()
		},
		"bad size": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			f.Block(f.Root(), Style{Size: -1})
			return f.Err()
		},
		"missing glyph": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			f.Text(f.Root(), "check ✓")
			_, err := WriteFlow(context.Background(), &bytes.Buffer{}, f, testPage)
			return err
		},
		"bad page": func() error {
			f := NewFlow(Style{Fonts: fonts, Size: 10})
			_, err := WriteFlow(context.Background(), &bytes.Buffer{}, f, PageLayout{Width: 1, Height: 1})
			return err
		},
	}
	for name, run := range cases {
		err := run()
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if !strings.HasPrefix(err.Error(), "sarekpdf: ") {
			t.Errorf("%s: error %q lacks the package prefix", name, err)
		}
	}
	// Errors are sticky.
	f := NewFlow(Style{Fonts: fonts, Size: 10})
	f.Cell(f.Root(), Style{})
	if n := f.Block(f.Root(), Style{}); n != -1 || f.Err() == nil {
		t.Fatal("builder continued after an error")
	}
}

func TestWriteFlowCancelled(t *testing.T) {
	f, _ := sampleFlow(t, latinFont(t), hebrewFont(t))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := WriteFlow(ctx, &bytes.Buffer{}, f, testPage); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

func TestEmptyFlowIsOnePage(t *testing.T) {
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
	data, n := writeFlow(t, f, testPage)
	if n != 1 || mustOpen(t, data).NumPages() != 1 {
		t.Fatalf("%d pages", n)
	}
}

// benchFlow is about 16 dense A4 pages of justified paragraphs.
func benchFlow(tb testing.TB) (*Flow, PageLayout) {
	latin := latinFont(tb)
	f := NewFlow(Style{Fonts: []*Font{latin}, Size: 10})
	words := strings.Fields("generated documents are laid out one page at a time so memory stays bounded by the page")
	for i := 0; i < 200; i++ {
		var s strings.Builder
		for j := 0; j < 100; j++ {
			s.WriteString(words[(i+j)%len(words)] + " ")
		}
		f.Text(f.Block(f.Root(), Style{Align: AlignJustify, Margin: Edges{Bottom: 6}}), s.String())
	}
	return f, PageLayout{Width: A4Width, Height: A4Height, Margin: Edges{Top: 56, Right: 56, Bottom: 56, Left: 56}}
}

func BenchmarkWriteFlow(b *testing.B) {
	f, pl := benchFlow(b)
	var buf bytes.Buffer
	pages, err := WriteFlow(context.Background(), &buf, f, pl)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		if _, err := WriteFlow(context.Background(), &buf, f, pl); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Microseconds())/float64(b.N)/float64(pages), "µs/page")
	b.ReportMetric(float64(pages), "pages")
}

func TestJustifiedLinesReachTheRightMargin(t *testing.T) {
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10, Align: AlignJustify})
	// Words of 2, 3 and 5 letters never fill a 260pt line exactly.
	f.Text(f.Root(), strings.Repeat("ab abc abcde ", 20))
	data, _ := writeFlow(t, f, testPage)
	pg, err := mustOpen(t, data).Page(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	var lines []model.Line
	for _, b := range pg.Blocks {
		if p, ok := b.(*model.Paragraph); ok {
			lines = append(lines, p.Lines...)
		}
	}
	if len(lines) < 3 {
		t.Fatalf("%d lines", len(lines))
	}
	for i, l := range lines[:len(lines)-1] { // the last line is not justified
		if math.Abs(l.BBox.X0-20) > 0.01 || math.Abs(l.BBox.X1-280) > 0.01 {
			t.Errorf("line %d spans %.2f..%.2f, want 20..280", i, l.BBox.X0, l.BBox.X1)
		}
	}
}

// TestWriteFlowAllocationBudget enforces Constitution Article 4.8 for
// document generation: shaping and drawing reuse their storage, so a
// page costs a bounded number of allocations (about one per line).
func TestWriteFlowAllocationBudget(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("allocation budget is measured in full runs without -race")
	}
	f, pl := benchFlow(t)
	var buf bytes.Buffer
	pages, err := WriteFlow(context.Background(), &buf, f, pl)
	if err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(5, func() {
		buf.Reset()
		if _, err := WriteFlow(context.Background(), &buf, f, pl); err != nil {
			t.Fatal(err)
		}
	})
	if per := allocs / float64(pages); per > 160 {
		t.Errorf("%.0f allocations per page, budget 160", per)
	}
}

func TestTrackAndLinkToRows(t *testing.T) {
	e := mustOpen(t, onePage("", "")).Edit()
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
	tb := f.Table(f.Root(), Style{}, Points(60), AutoWidth)
	var ids []Node
	for i := 0; i < 20; i++ {
		r := f.Row(tb, Style{})
		id := f.Cell(r, Style{})
		f.Text(id, fmt.Sprintf("p1.%d", i+1))
		f.Text(f.Cell(r, Style{}), "row text")
		f.Track(id)
		ids = append(ids, id)
	}
	type place struct {
		page int
		box  model.Rect
	}
	at := map[Node]place{}
	pl := testPage
	pl.Located = func(n Node, page int, box model.Rect) { at[n] = place{page, box} }
	pages, err := e.AddFlow(context.Background(), f, pl)
	if err != nil {
		t.Fatal(err)
	}
	if len(at) != 20 {
		t.Fatalf("%d rows located", len(at))
	}
	last := at[ids[19]]
	if last.page != 1+pages || last.page < 3 {
		t.Fatalf("last row on page %d of %d", last.page, 1+pages)
	}
	if b := at[ids[0]].box; b.X0 != 20 || b.X1 != 80 || b.Y0 != 20 {
		t.Fatalf("first cell box %+v", b)
	}
	// Link from the drawing's page to the last row, and back.
	p1, _ := e.Page(1)
	if err := p1.AddLink(Link{Rect: model.Rect{X0: 10, Y0: 10, X1: 30, Y1: 30}, Page: last.page,
		At: model.Point{X: last.box.X0, Y: last.box.Y0}}); err != nil {
		t.Fatal(err)
	}
	pr, _ := e.Page(last.page)
	if err := pr.AddLink(Link{Rect: last.box, Page: 1}); err != nil {
		t.Fatal(err)
	}
	d := mustOpen(t, save(t, e))
	if d.NumPages() != 1+pages {
		t.Fatalf("%d pages", d.NumPages())
	}
}

func TestOverflowWrapAnywhere(t *testing.T) {
	url := "https:example.com." + strings.Repeat("abcdefghij", 8) // the test font has no slash
	for _, wrap := range []OverflowWrap{WrapNormal, WrapAnywhere} {
		f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
		tb := f.Table(f.Root(), Style{}, Points(100), AutoWidth)
		f.Text(f.Cell(f.Row(tb, Style{}), Style{OverflowWrap: wrap}), url)
		data, _ := writeFlow(t, f, testPage)
		pg, err := mustOpen(t, data).Page(context.Background(), 1)
		if err != nil {
			t.Fatal(err)
		}
		var right float64
		var text strings.Builder
		for _, b := range pg.Blocks {
			if p, ok := b.(*model.Paragraph); ok {
				for _, l := range p.Lines {
					right = math.Max(right, l.BBox.X1)
					text.WriteString(l.Text())
				}
			}
		}
		// An overflowing word runs off the page, where extraction stops.
		if got := strings.ReplaceAll(text.String(), " ", ""); wrap == WrapAnywhere && got != url {
			t.Fatalf("wrap %d: text %q", wrap, got)
		}
		if inside := right <= 20+100+0.01; inside != (wrap == WrapAnywhere) {
			t.Fatalf("wrap %d: text reaches x=%.1f", wrap, right)
		}
	}
}
