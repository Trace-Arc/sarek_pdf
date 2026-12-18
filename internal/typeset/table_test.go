package typeset

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

type pageOut struct {
	frags []placedFrag
	rects []Rect
}

type placedFrag struct {
	text string
	x, y float32
	w    float32
	rtl  bool
}

func runAll(t testing.TB, tr *Tree, spec PageSpec) []pageOut {
	t.Helper()
	var pages []pageOut
	err := Layout(context.Background(), tr, spec, func(p *Page) error {
		var po pageOut
		for i := range p.Frags {
			f := &p.Frags[i]
			po.frags = append(po.frags, placedFrag{string(p.Text(f)), f.X, f.Y, f.Width, f.RTL})
		}
		po.rects = append(po.rects, p.Rects...)
		pages = append(pages, po)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return pages
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-3 }

// Hebrew letters are 5pt wide in the mono face, like every character.
const (
	alef = "\u05D0"
	bet  = "\u05D1"
	gim  = "\u05D2"
)

func TestRightToLeftParagraph(t *testing.T) {
	tr := newTree(t)
	para(tr, Style{Size: 10, Direction: DirRTL}, alef+bet+gim+" ab")
	pg := runAll(t, tr, page100)[0]
	// The line is 30pt wide and starts at the right (the start of a
	// right-to-left paragraph): from 10+100-30 = 80. The Latin word is a
	// left-to-right run, visually left of the Hebrew word and the space
	// that follows it; run texts stay in logical order.
	want := []placedFrag{{"ab", 80, 18, 10, false}, {alef + bet + gim + " ", 90, 18, 20, true}}
	if !reflect.DeepEqual(pg.frags, want) {
		t.Fatalf("frags\n got %+v\nwant %+v", pg.frags, want)
	}
}

func TestAutoDirectionAndNumbers(t *testing.T) {
	tr := newTree(t)
	// Direction from the first strong letter: Hebrew, so right to left;
	// the number keeps its own left-to-right order.
	para(tr, base(), alef+bet+" 123 "+gim)
	pg := runAll(t, tr, page100)[0]
	var texts []string
	for _, f := range pg.frags {
		texts = append(texts, f.text)
	}
	want := []string{" " + gim, "123", alef + bet + " "}
	if !reflect.DeepEqual(texts, want) {
		t.Fatalf("visual order %q, want %q", texts, want)
	}
	if !pg.frags[0].rtl || pg.frags[1].rtl {
		t.Fatalf("directions %+v", pg.frags)
	}
	if last := pg.frags[len(pg.frags)-1]; !near(last.x+last.w, 110) {
		t.Fatalf("line does not end at the right margin: %+v", last)
	}
}

func TestRightToLeftWrapKeepsLogicalLines(t *testing.T) {
	tr := newTree(t)
	w := strings.Repeat(alef, 9)
	para(tr, Style{Size: 10, Direction: DirRTL}, w+" "+w+" "+w)
	pg := runAll(t, tr, page100)[0]
	// 9 letters = 45pt; two words and a space = 95pt fit on a line.
	ys := map[float32]int{}
	for _, f := range pg.frags {
		ys[f.y]++
	}
	if len(ys) != 2 {
		t.Fatalf("lines %+v", pg.frags)
	}
}

func TestWordSplitAtDirectionChange(t *testing.T) {
	tr := newTree(t)
	para(tr, Style{Size: 10, Direction: DirLTR}, "ab"+alef+bet)
	pg := runAll(t, tr, page100)[0]
	if len(pg.frags) != 2 || pg.frags[0].text != "ab" || pg.frags[1].text != alef+bet || !pg.frags[1].rtl {
		t.Fatalf("%+v", pg.frags)
	}
}

func TestBackgroundAndBorderSlicedAcrossPages(t *testing.T) {
	tr := newTree(t)
	box := tr.Element(tr.Root(), Style{Size: 10, HasBackground: true, Background: 0xEEEEEE,
		Border: Edges{1, 1, 1, 1}, Padding: Edges{2, 2, 2, 2}})
	tr.Text(box, strings.Repeat("word ", 40)) // 40 words, 3 per line: 14 lines
	pages := runAll(t, tr, page100)
	if len(pages) < 2 {
		t.Fatalf("pages %d", len(pages))
	}
	first, last := pages[0].rects, pages[len(pages)-1].rects
	if len(first) != 1 || len(last) != 1 {
		t.Fatalf("rects %+v / %+v", first, last)
	}
	if r := first[0]; r.Y != 10 || r.Border.Top != 1 || r.Border.Bottom != 0 || !near(r.Y+r.H, 60) {
		t.Fatalf("first piece %+v", r)
	}
	if r := last[0]; r.Y != 10 || r.Border.Top != 0 || r.Border.Bottom != 1 {
		t.Fatalf("last piece %+v", r)
	}
	// The content sits inside border and padding.
	if f := pages[0].frags[0]; f.x != 13 || f.y != 10+3+8 {
		t.Fatalf("text at %v,%v", f.x, f.y)
	}
}

func TestBackgroundWithCollapsedMargin(t *testing.T) {
	tr := newTree(t)
	box := tr.Element(tr.Root(), Style{Size: 10, HasBackground: true, Margin: Edges{Top: 5}})
	in := tr.Element(box, Style{Size: 10, Margin: Edges{Top: 15}})
	tr.Text(in, "x")
	pg := runAll(t, tr, page100)[0]
	// The child's margin collapses through the box: the box starts below
	// the collapsed margin.
	if r := pg.rects[0]; r.Y != 25 || r.H != 10 {
		t.Fatalf("rect %+v", r)
	}
}

// table builds a table on the root of tr with the given columns and rows
// of cell texts; the first row is a header row if header is set.
func table(tr *Tree, ts Style, cols []Column, cs Style, header bool, rows ...[]string) NodeID {
	tb := tr.Table(tr.Root(), ts, cols)
	for i, r := range rows {
		rs := Style{Display: TableRow, Size: 10}
		if header && i == 0 {
			rs.Display = TableHeader
		}
		row := tr.Element(tb, rs)
		for _, text := range r {
			cs.Display = TableCell
			c := tr.Element(row, cs)
			tr.Text(c, text)
		}
	}
	return tb
}

func TestTableColumnsAndCells(t *testing.T) {
	tr := newTree(t)
	table(tr, Style{Size: 10, Spacing: 2}, []Column{{Width: 30}, {}, {Width: 20, Percent: true}},
		Style{Size: 10, Padding: Edges{1, 1, 1, 1}}, false,
		[]string{"a", "bb", "c"})
	pg := runAll(t, tr, page100)[0]
	// Content 100 - 4 spacings of 2 = 92: 30, 20% = 18.4, auto 43.6.
	xs := []float32{10 + 2 + 1, 10 + 2 + 30 + 2 + 1, 10 + 2 + 30 + 2 + 43.6 + 2 + 1}
	for i, f := range pg.frags {
		if !near(f.x, xs[i]) || f.y != 10+2+1+8 {
			t.Fatalf("cell %d at %v,%v, want %v", i, f.x, f.y, xs[i])
		}
	}
}

func TestAutoColumnsShareByContent(t *testing.T) {
	tr := newTree(t)
	// Widest contents 10pt and 30pt: 60pt of extra space is shared 1:3.
	table(tr, Style{Size: 10}, []Column{{}, {}}, Style{Size: 10}, false,
		[]string{"ab", "abcdef"})
	pg := runAll(t, tr, page100)[0]
	if !near(pg.frags[1].x, 10+10+15) {
		t.Fatalf("second column at %v", pg.frags[1].x)
	}
	// Too little room for both on one line: the narrowest widths are
	// kept and the rest shared by how much each would still grow.
	tr = newTree(t)
	long := strings.Repeat("aaaa ", 30)
	table(tr, Style{Size: 10}, []Column{{}, {}}, Style{Size: 10}, false,
		[]string{"aaaa", long})
	pg = runAll(t, tr, page100)[0]
	if x := pg.frags[1].x; x < 10+20 || x > 10+21 {
		t.Fatalf("second column at %v, want about 30", x)
	}
}

func TestColSpanAndRightToLeftTable(t *testing.T) {
	tr := newTree(t)
	tb := tr.Table(tr.Root(), Style{Size: 10, Direction: DirRTL}, []Column{{Width: 50}, {Width: 50}})
	row := tr.Element(tb, Style{Display: TableRow, Size: 10})
	tr.Text(tr.Element(row, Style{Display: TableCell, Size: 10}), "a")
	tr.Text(tr.Element(row, Style{Display: TableCell, Size: 10}), "b")
	row = tr.Element(tb, Style{Display: TableRow, Size: 10})
	tr.Text(tr.Element(row, Style{Display: TableCell, Size: 10, ColSpan: 2, Align: AlignCenter}), "cc")
	pg := runAll(t, tr, page100)[0]
	// The first column is on the right.
	if pg.frags[0].x != 60 || pg.frags[1].x != 10 || pg.frags[2].x != 10+45 {
		t.Fatalf("%+v", pg.frags)
	}
}

func TestRowsMoveAndHeadersRepeat(t *testing.T) {
	tr := newTree(t)
	rows := [][]string{{"H1", "H2"}}
	for i := 0; i < 12; i++ {
		rows = append(rows, []string{"r", "x"})
	}
	table(tr, Style{Size: 10}, []Column{{}, {}}, Style{Size: 10, Border: Edges{1, 1, 1, 1}}, true, rows...)
	pages := runAll(t, tr, page100)
	if len(pages) < 2 {
		t.Fatalf("pages %d", len(pages))
	}
	for i, pg := range pages {
		if pg.frags[0].text != "H1" || pg.frags[0].y != 10+1+8 {
			t.Fatalf("page %d starts with %+v", i+1, pg.frags[0])
		}
		for _, r := range pg.rects {
			if r.Y+r.H > 60+epsilon {
				t.Fatalf("page %d: cell %+v past the bottom", i+1, r)
			}
		}
	}
	n := 0
	for _, pg := range pages {
		for _, f := range pg.frags {
			if f.text == "r" {
				n++
			}
		}
	}
	if n != 12 {
		t.Fatalf("%d body rows placed, want 12", n)
	}
}

func TestTallRowSplitsBetweenLines(t *testing.T) {
	tr := newTree(t)
	para(tr, base(), "before")
	tall := strings.TrimSpace(strings.Repeat("line ", 12)) // 12 lines in a 20pt column
	table(tr, Style{Size: 10}, []Column{{Width: 20}, {}}, Style{Size: 10, Border: Edges{1, 1, 1, 1}}, false,
		[]string{tall, "short"})
	pages := runAll(t, tr, page100)
	lines := 0
	for i, pg := range pages {
		for _, f := range pg.frags {
			if f.text == "line" {
				lines++
				if f.y > 60 {
					t.Fatalf("page %d: line below the content area at %v", i+1, f.y)
				}
			}
		}
		if i > 0 && len(pg.rects) != 2 {
			t.Fatalf("page %d: %d cell boxes, want both cells drawn", i+1, len(pg.rects))
		}
	}
	if lines != 12 {
		t.Fatalf("%d lines placed, want 12", lines)
	}
	// The row was split, not moved: it starts on the first page.
	if len(pages[0].rects) != 2 {
		t.Fatalf("first page rects %+v", pages[0].rects)
	}
}

func TestNestedTableAndVerticalAlign(t *testing.T) {
	tr := newTree(t)
	tb := tr.Table(tr.Root(), Style{Size: 10}, []Column{{Width: 50}, {Width: 50}})
	row := tr.Element(tb, Style{Display: TableRow, Size: 10})
	c1 := tr.Element(row, Style{Display: TableCell, Size: 10})
	inner := tr.Table(c1, Style{Size: 10}, []Column{{}})
	for i := 0; i < 3; i++ {
		tr.Text(tr.Element(tr.Element(inner, Style{Display: TableRow, Size: 10}), Style{Display: TableCell, Size: 10}), "i")
	}
	tr.Text(tr.Element(row, Style{Display: TableCell, Size: 10, VAlign: VAlignBottom}), "b")
	pg := runAll(t, tr, page100)[0]
	var b placedFrag
	for _, f := range pg.frags {
		if f.text == "b" {
			b = f
		}
	}
	if b.y != 10+20+8 { // bottom of a 30pt row
		t.Fatalf("b at %+v", b)
	}
}

func TestTableStructureErrors(t *testing.T) {
	cases := map[string]func(tr *Tree){
		"row outside table": func(tr *Tree) { tr.Element(tr.Root(), Style{Display: TableRow, Size: 10}) },
		"cell outside row":  func(tr *Tree) { tr.Element(tr.Root(), Style{Display: TableCell, Size: 10}) },
		"text in table": func(tr *Tree) {
			tr.Text(tr.Table(tr.Root(), base(), []Column{{}}), "x")
		},
		"block in row": func(tr *Tree) {
			tb := tr.Table(tr.Root(), base(), []Column{{}})
			tr.Element(tr.Element(tb, Style{Display: TableRow, Size: 10}), base())
		},
		"too many cells": func(tr *Tree) {
			tb := tr.Table(tr.Root(), base(), []Column{{}})
			r := tr.Element(tb, Style{Display: TableRow, Size: 10})
			tr.Element(r, Style{Display: TableCell, Size: 10})
			tr.Element(r, Style{Display: TableCell, Size: 10})
		},
		"header after body": func(tr *Tree) {
			tb := tr.Table(tr.Root(), base(), []Column{{}})
			tr.Element(tb, Style{Display: TableRow, Size: 10})
			tr.Element(tb, Style{Display: TableHeader, Size: 10})
		},
		"table via Element": func(tr *Tree) { tr.Element(tr.Root(), Style{Display: Table, Size: 10}) },
		"no columns":        func(tr *Tree) { tr.Table(tr.Root(), base(), nil) },
		"bad percent":       func(tr *Tree) { tr.Table(tr.Root(), base(), []Column{{Width: 120, Percent: true}}) },
		"table in inline": func(tr *Tree) {
			tr.Table(tr.Element(tr.Root(), Style{Display: Inline, Size: 10}), base(), []Column{{}})
		},
	}
	for name, build := range cases {
		tr := newTree(t)
		build(tr)
		if tr.Err() == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

type failFace struct{ *SimpleFace }

func (failFace) Measure([]byte, bool) (float32, error) { return 0, errors.New("cannot set") }

func TestFaceErrorStopsLayout(t *testing.T) {
	tr := NewTree(base(), []Face{failFace{monoFace(t)}}, Limits{})
	para(tr, base(), "x")
	err := Layout(context.Background(), tr, page100, func(*Page) error { return nil })
	if err == nil || err.Error() != "cannot set" {
		t.Fatalf("err %v", err)
	}
}

func FuzzTables(f *testing.F) {
	f.Add("a b c\nd", uint8(3), uint16(40), uint16(80), uint8(1))
	f.Add(strings.Repeat("word ", 200), uint8(1), uint16(30), uint16(30), uint8(7))
	face := monoFace(f)
	f.Fuzz(func(t *testing.T, text string, ncols uint8, w, h uint16, flags uint8) {
		tr := NewTree(base(), []Face{face}, Limits{})
		k := int(ncols%4) + 1
		cols := make([]Column, k)
		for i := range cols {
			if flags&(1<<i) != 0 {
				cols[i] = Column{Width: float32(i * 7)}
			}
		}
		cs := Style{Display: TableCell, Size: 10, Padding: Edges{1, 1, 1, 1}, Border: Edges{float32(flags & 3), 1, 0, 1}, BreakWords: flags&8 != 0}
		tb := tr.Table(tr.Root(), Style{Size: 10, Spacing: float32(flags % 3), Direction: Direction(flags % 3)}, cols)
		words := strings.Fields(text)
		hd := tr.Element(tb, Style{Display: TableHeader, Size: 10})
		for i := 0; i < k; i++ {
			tr.Text(tr.Element(hd, cs), "h")
		}
		for r := 0; r < 1+len(words)%5; r++ {
			row := tr.Element(tb, Style{Display: TableRow, Size: 10})
			for i := 0; i < k; i++ {
				c := tr.Element(row, cs)
				tr.Text(c, text)
				if flags&4 != 0 && i == 0 {
					tr.Image(c, Style{Size: 10}, float32(w%300)+1, float32(h%500)+1, r)
				}
			}
		}
		if tr.Err() != nil {
			t.Fatal(tr.Err())
		}
		spec := PageSpec{Width: float32(w%2000) + 3, Height: float32(h%2000) + 3}
		pages := 0
		err := Layout(context.Background(), tr, spec, func(*Page) error {
			if pages++; pages > 10*len(text)+50 {
				return errors.New("no progress")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func images(t testing.TB, tr *Tree) [][]PlacedImage {
	t.Helper()
	var out [][]PlacedImage
	err := Layout(context.Background(), tr, page100, func(p *Page) error {
		out = append(out, append([]PlacedImage(nil), p.Images...))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestImagePlacementAndScaling(t *testing.T) {
	tr := newTree(t)
	a := tr.Image(tr.Root(), Style{Size: 10, Align: AlignCenter}, 40, 20, 7)
	b := tr.Image(tr.Root(), Style{Size: 10}, 200, 50, 8) // too wide: shrunk to 100x25
	got := images(t, tr)[0]
	want := []PlacedImage{{X: 40, Y: 10, W: 40, H: 20, Ref: 7, Node: a}, {X: 10, Y: 30, W: 100, H: 25, Ref: 8, Node: b}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	// Taller than the page's content: shrunk to fit it, proportions kept.
	tr = newTree(t)
	tr.Image(tr.Root(), Style{Size: 10, Direction: DirRTL}, 10, 100, 1)
	if got := images(t, tr)[0][0]; got.H != 50 || got.W != 5 || got.X != 105 {
		t.Fatalf("got %+v", got)
	}
}

func TestImageMovesToNextPage(t *testing.T) {
	tr := newTree(t)
	para(tr, base(), "a\nb\nc")
	tr.Element(tr.Root(), Style{Size: 10})
	para(tr, Style{Size: 10, WhiteSpace: WSPre}, "a\nb\nc") // 3 more lines: 40pt of 50 used
	tr.Image(tr.Root(), Style{Size: 10}, 20, 25, 1)
	pages := images(t, tr)
	if len(pages) != 2 || len(pages[0]) != 0 || pages[1][0].Y != 10 {
		t.Fatalf("pages %+v", pages)
	}
}

func TestImageInCellAndStructure(t *testing.T) {
	tr := newTree(t)
	tb := tr.Table(tr.Root(), Style{Size: 10}, []Column{{}, {}})
	row := tr.Element(tb, Style{Display: TableRow, Size: 10})
	tr.Text(tr.Element(row, Style{Display: TableCell, Size: 10, VAlign: VAlignBottom}), "x")
	tr.Image(tr.Element(row, Style{Display: TableCell, Size: 10}), Style{Size: 10}, 30, 30, 3)
	pg := runAll(t, tr, page100)[0]
	im := images(t, tr)[0]
	// Content 100: text 5pt and image 30pt wide, 65pt shared by 5:30.
	if len(im) != 1 || im[0].Y != 10 || im[0].H != 30 {
		t.Fatalf("image %+v", im)
	}
	if pg.frags[0].y != 10+20+8 {
		t.Fatalf("text not aligned to the image's bottom: %+v", pg.frags[0])
	}
	for name, build := range map[string]func(*Tree){
		"child of image": func(tr *Tree) { tr.Text(tr.Image(tr.Root(), base(), 1, 1, 0), "x") },
		"image in span": func(tr *Tree) {
			tr.Image(tr.Element(tr.Root(), Style{Display: Inline, Size: 10}), base(), 1, 1, 0)
		},
		"zero size":   func(tr *Tree) { tr.Image(tr.Root(), base(), 0, 1, 0) },
		"via Element": func(tr *Tree) { tr.Element(tr.Root(), Style{Display: Replaced, Size: 10}) },
		"image in a row": func(tr *Tree) {
			tr.Image(tr.Element(tr.Table(tr.Root(), base(), []Column{{}}), Style{Display: TableRow, Size: 10}), base(), 1, 1, 0)
		},
	} {
		tr := newTree(t)
		build(tr)
		if tr.Err() == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestBreakWords(t *testing.T) {
	tr := newTree(t)
	url := "https://example.com/" + strings.Repeat("x", 40) // 60 characters, 300pt
	para(tr, Style{Size: 10, BreakWords: true}, "see "+url)
	got := lines(run(t, tr, page100)[0])
	want := []string{"see", url[:20], url[20:40], url[40:]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	// Without it the word overflows its line.
	tr = newTree(t)
	para(tr, base(), "see "+url)
	if got := lines(run(t, tr, page100)[0]); len(got) != 2 || got[1] != url {
		t.Fatalf("lines %q", got)
	}
	// Marks stay with their base character.
	tr = newTree(t)
	para(tr, Style{Size: 10, BreakWords: true}, strings.Repeat("e\u0301", 30))
	for _, l := range lines(run(t, tr, page100)[0]) {
		if strings.HasPrefix(l, "\u0301") {
			t.Fatalf("line starts with a mark: %q", l)
		}
	}
}

func TestTrackedBoxes(t *testing.T) {
	tr := newTree(t)
	b := tr.Element(tr.Root(), Style{Size: 10, Margin: Edges{Top: 5}})
	tr.Text(b, strings.Repeat("word ", 30)) // 8 lines: crosses a page
	tr.Track(b)
	tb := tr.Table(tr.Root(), Style{Size: 10}, []Column{{Width: 50}, {}})
	row := tr.Element(tb, Style{Display: TableRow, Size: 10})
	tr.Text(tr.Element(row, Style{Display: TableCell, Size: 10}), "a")
	c := tr.Element(row, Style{Display: TableCell, Size: 10})
	tr.Text(c, "b")
	tr.Track(c)
	pages := runAll(t, tr, page100)
	var got []Rect
	for _, p := range pages {
		for _, r := range p.rects {
			if tr.Tracked(r.Node) {
				got = append(got, r)
			}
		}
	}
	if len(got) != 3 || got[0].Node != b || got[1].Node != b || got[2].Node != c {
		t.Fatalf("tracked %+v", got)
	}
	if got[0].Y != 15 || got[0].H != 45 || got[1].Y != 10 {
		t.Fatalf("block pieces %+v", got[:2])
	}
	if got[2].X != 60 || got[2].W != 50 || got[2].H != 10 {
		t.Fatalf("cell box %+v", got[2])
	}
}

func TestThaiBreaks(t *testing.T) {
	// Thai has no spaces between words: lines break before leading vowels,
	// and between characters when a stretch is still too long, never
	// before a mark or a following vowel.
	tr := newTree(t)
	text := "ภาษาไทยเป็นภาษาราชการของประเทศไทยขอบคุณมากครับน้ำใจดีมากที่สุดเลยนะครับผม"
	para(tr, base(), text)
	var got []string
	for _, pg := range run(t, tr, page100) {
		got = append(got, lines(pg)...)
	}
	if len(got) < 2 || strings.Join(got, "") != text {
		t.Fatalf("lines %q", got)
	}
	for _, l := range got {
		if w, _ := monoFace(t).Measure([]byte(l), false); w*10 > 100+epsilon {
			t.Errorf("line %q longer than the 100pt measure", l)
		}
		r := []rune(l)[0]
		if r == 0x0E33 || r == 0x0E32 || (r >= 0x0E31 && r <= 0x0E3A) || (r >= 0x0E47 && r <= 0x0E4E) {
			t.Errorf("line %q starts with a sign that attaches to the one before", l)
		}
	}
	// A leading vowel is a break opportunity: "ไทย" moves whole.
	tr = newTree(t)
	para(tr, base(), strings.Repeat("ก", 18)+"ไทย")
	if got := lines(run(t, tr, page100)[0]); len(got) != 2 || got[1] != "ไทย" {
		t.Fatalf("lines %q", got)
	}
}
