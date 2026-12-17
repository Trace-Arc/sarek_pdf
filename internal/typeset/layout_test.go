package typeset

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// monoFace: every character is half an em wide; ascent 0.8, descent 0.2,
// so at size 10 a character is 5pt wide and a normal line is 10pt tall.
func monoFace(t testing.TB) *Face {
	t.Helper()
	adv := map[rune]float32{}
	for r := rune(32); r < 127; r++ {
		adv[r] = 0.5
	}
	f, err := NewFace("mono", Metrics{Ascent: 0.8, Descent: -0.2, Missing: 0.5}, adv)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func base() Style { return Style{Size: 10} }

func newTree(t testing.TB) *Tree {
	return NewTree(base(), []*Face{monoFace(t)}, Limits{})
}

type placed struct {
	text string
	x, y float32
	ws   float32
}

// run lays out tr and returns, per page, the fragments in order.
func run(t testing.TB, tr *Tree, spec PageSpec) [][]placed {
	t.Helper()
	var pages [][]placed
	err := Layout(context.Background(), tr, spec, func(p *Page) error {
		if p.Number != len(pages)+1 {
			t.Fatalf("page number %d, want %d", p.Number, len(pages)+1)
		}
		var ps []placed
		for i := range p.Frags {
			f := &p.Frags[i]
			ps = append(ps, placed{string(p.Text(f)), f.X, f.Y, f.WordSpacing})
		}
		pages = append(pages, ps)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return pages
}

// lines joins fragments sharing a baseline: one string per line.
func lines(page []placed) []string {
	var out []string
	var y float32 = -1
	for _, p := range page {
		if p.y != y {
			out = append(out, "")
			y = p.y
		}
		out[len(out)-1] += p.text
	}
	return out
}

// page100 is 100pt wide (20 characters) and 50pt tall (5 lines) of content.
var page100 = PageSpec{Width: 120, Height: 70, Margin: Edges{10, 10, 10, 10}}

func para(tr *Tree, s Style, text string) NodeID {
	p := tr.Element(tr.Root(), s)
	tr.Text(p, text)
	return p
}

func TestGreedyWrap(t *testing.T) {
	tr := newTree(t)
	para(tr, base(), "aaaa bbbb cccc dddd eeee")
	got := run(t, tr, page100)
	if want := []string{"aaaa bbbb cccc dddd", "eeee"}; !reflect.DeepEqual(lines(got[0]), want) {
		t.Fatalf("lines %q, want %q", lines(got[0]), want)
	}
	// Baselines: margin 10 + ascent 8, then one 10pt line lower.
	if got[0][0].y != 18 || got[0][1].y != 28 || got[0][0].x != 10 {
		t.Fatalf("positions %+v", got[0])
	}
}

func TestExactFitStaysOnLine(t *testing.T) {
	tr := newTree(t)
	para(tr, base(), "aaaaaaaaa bbbbbbbbbb") // 20 characters = 100pt exactly
	if got := lines(run(t, tr, page100)[0]); len(got) != 1 {
		t.Fatalf("lines %q, want one line", got)
	}
}

func TestWhiteSpaceCollapsing(t *testing.T) {
	tr := newTree(t)
	p := tr.Element(tr.Root(), base())
	tr.Text(p, "  a \n\t b  ")
	sp := tr.Element(p, Style{Display: Inline, Size: 10})
	tr.Text(sp, "  c")
	tr.Text(p, " ")
	if got := lines(run(t, tr, page100)[0]); !reflect.DeepEqual(got, []string{"a b c"}) {
		t.Fatalf("got %q", got)
	}
}

func TestWhitespaceOnlyProducesNothing(t *testing.T) {
	tr := newTree(t)
	tr.Text(tr.Root(), " \n ")
	para(tr, Style{Size: 10, Margin: Edges{Top: 20}}, "x")
	got := run(t, tr, page100)
	// The margin still applies: white space did not create a line.
	if got[0][0].y != 10+20+8 {
		t.Fatalf("y %v", got[0][0].y)
	}
}

func TestPreservedWhiteSpace(t *testing.T) {
	tr := newTree(t)
	para(tr, Style{Size: 10, WhiteSpace: WSPre}, "a  b\n\nlong line that never wraps at all")
	got := lines(run(t, tr, page100)[0])
	want := []string{"a  b", "", "long line that never wraps at all"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[2] { // the empty line has no fragment
		t.Fatalf("got %q", got)
	}
	// The empty line still takes its height: third line baseline is 2 lines down.
	pg := run(t, tr, page100)[0]
	if pg[len(pg)-1].y != 18+20 {
		t.Fatalf("y %v", pg[len(pg)-1].y)
	}
}

func TestTabStops(t *testing.T) {
	tr := newTree(t)
	para(tr, Style{Size: 10, WhiteSpace: WSPre}, "ab\tc")
	pg := run(t, tr, PageSpec{Width: 500, Height: 100})
	// Tab stops every 8 spaces = 40pt.
	if len(pg[0]) != 2 || pg[0][1].x != 40 || pg[0][1].text != "c" {
		t.Fatalf("%+v", pg[0])
	}
}

func TestHyphenBreak(t *testing.T) {
	tr := newTree(t)
	para(tr, base(), "aaaaaaaaaaaa well-known") // "...well-" is 18 chars, fits
	got := lines(run(t, tr, page100)[0])
	if !reflect.DeepEqual(got, []string{"aaaaaaaaaaaa well-", "known"}) {
		t.Fatalf("got %q", got)
	}
	tr = newTree(t)
	// "...a x-" would fit in 20 characters, but there is no break before a digit.
	para(tr, base(), "aaaaaaaaaaaaaaaaa x-5")
	if got := lines(run(t, tr, page100)[0]); !reflect.DeepEqual(got, []string{"aaaaaaaaaaaaaaaaa", "x-5"}) {
		t.Fatalf("got %q", got)
	}
}

func TestLongWordOverflows(t *testing.T) {
	tr := newTree(t)
	para(tr, base(), "a "+strings.Repeat("w", 50)+" b")
	got := lines(run(t, tr, page100)[0])
	if !reflect.DeepEqual(got, []string{"a", strings.Repeat("w", 50), "b"}) {
		t.Fatalf("got %q", got)
	}
}

func TestInlineStylesAndLineHeight(t *testing.T) {
	tr := newTree(t)
	p := tr.Element(tr.Root(), base())
	tr.Text(p, "small ")
	big := tr.Element(p, Style{Display: Inline, Size: 20})
	tr.Text(big, "BIG")
	pg := run(t, tr, PageSpec{Width: 500, Height: 100})[0]
	if len(pg) != 2 || pg[0].text != "small " || pg[1].text != "BIG" {
		t.Fatalf("%+v", pg)
	}
	// The 20pt run sets the line: ascent 16 above the baseline.
	if pg[0].y != 16 || pg[1].y != 16 || pg[1].x != 30 {
		t.Fatalf("%+v", pg)
	}
}

func TestAlignment(t *testing.T) {
	for _, tc := range []struct {
		a TextAlign
		x float32
	}{{AlignStart, 10}, {AlignEnd, 10 + 100 - 20}, {AlignCenter, 10 + 40}} {
		tr := newTree(t)
		para(tr, Style{Size: 10, Align: tc.a}, "abcd")
		if x := run(t, tr, page100)[0][0].x; x != tc.x {
			t.Errorf("align %d: x %v, want %v", tc.a, x, tc.x)
		}
	}
}

func TestJustify(t *testing.T) {
	tr := newTree(t)
	para(tr, Style{Size: 10, Align: AlignJustify}, "aaaa bbbb cccc ddd eeee")
	pg := run(t, tr, page100)[0]
	// Line 1 "aaaa bbbb cccc ddd" is 90pt with 3 spaces: 10pt to share.
	if math.Abs(float64(pg[0].ws-10.0/3)) > 1e-4 {
		t.Fatalf("word spacing %v", pg[0].ws)
	}
	if pg[1].ws != 0 { // the last line is not justified
		t.Fatalf("last line justified: %v", pg[1].ws)
	}
}

func TestTextIndent(t *testing.T) {
	tr := newTree(t)
	para(tr, Style{Size: 10, Indent: 20}, "aaaa bbbb cccc dddd")
	pg := run(t, tr, page100)[0]
	if got := lines(pg); !reflect.DeepEqual(got, []string{"aaaa bbbb cccc", "dddd"}) {
		t.Fatalf("got %q", got)
	}
	if pg[0].x != 30 || pg[1].x != 10 {
		t.Fatalf("%+v", pg)
	}
}

func TestMarginsCollapse(t *testing.T) {
	tr := newTree(t)
	para(tr, Style{Size: 10, Margin: Edges{Bottom: 10}}, "a")
	para(tr, Style{Size: 10, Margin: Edges{Top: 20}}, "b")
	pg := run(t, tr, page100)[0]
	if gap := pg[1].y - pg[0].y; gap != 10+20 {
		t.Fatalf("baseline gap %v, want 30 (line + larger margin)", gap)
	}
	// A parent without padding shares its first child's top margin.
	tr = newTree(t)
	outer := tr.Element(tr.Root(), Style{Size: 10, Margin: Edges{Top: 5}})
	in := tr.Element(outer, Style{Size: 10, Margin: Edges{Top: 15}})
	tr.Text(in, "x")
	if y := run(t, tr, page100)[0][0].y; y != 10+15+8 {
		t.Fatalf("y %v", y)
	}
	// Padding separates them.
	tr = newTree(t)
	outer = tr.Element(tr.Root(), Style{Size: 10, Margin: Edges{Top: 5}, Padding: Edges{Top: 1}})
	in = tr.Element(outer, Style{Size: 10, Margin: Edges{Top: 15}})
	tr.Text(in, "x")
	if y := run(t, tr, page100)[0][0].y; y != 10+5+1+15+8 {
		t.Fatalf("y %v", y)
	}
}

func TestPaginationOrphansWidows(t *testing.T) {
	tr := newTree(t)
	var words []string
	for i := 0; i < 7; i++ {
		words = append(words, strings.Repeat(string(rune('a'+i)), 20)) // one line each
	}
	para(tr, base(), strings.Join(words, " "))
	spec := PageSpec{Width: 100, Height: 30} // 3 lines per page
	pages := run(t, tr, spec)
	var counts []int
	for _, p := range pages {
		counts = append(counts, len(lines(p)))
	}
	// 3 + 4 would leave 1 widow on page 3, so page 2 gives one line up.
	if !reflect.DeepEqual(counts, []int{3, 2, 2}) {
		t.Fatalf("lines per page %v", counts)
	}
	if pages[1][0].y != 8 { // top of the new page
		t.Fatalf("y %v", pages[1][0].y)
	}
}

func TestOrphansMoveWholeParagraph(t *testing.T) {
	tr := newTree(t)
	para(tr, base(), "x")
	para(tr, base(), "x")
	// 3 lines; only 1 fits after the two above, fewer than 2 orphans.
	para(tr, base(), strings.Repeat("a", 20)+" "+strings.Repeat("b", 20)+" "+strings.Repeat("c", 20))
	pages := run(t, tr, PageSpec{Width: 100, Height: 30})
	if len(pages) != 2 || len(lines(pages[0])) != 2 || len(lines(pages[1])) != 3 {
		t.Fatalf("pages %v", pages)
	}
}

func TestBreakInsideAvoidAndForcedBreaks(t *testing.T) {
	tr := newTree(t)
	para(tr, base(), "x")
	para(tr, Style{Size: 10, BreakInside: BreakAvoid}, "aaaaaaaaaaaaaaaaaaaa bbbbbbbbbbbbbbbbbbbb bbbbbbbbbbbbbbbbbbbb")
	pages := run(t, tr, PageSpec{Width: 100, Height: 30})
	if len(pages) != 2 || len(pages[1]) != 3 {
		t.Fatalf("pages %v", pages)
	}

	tr = newTree(t)
	para(tr, Style{Size: 10, BreakBefore: BreakPage}, "first") // no blank page before
	para(tr, Style{Size: 10, BreakAfter: BreakPage}, "second")
	para(tr, Style{Size: 10, Margin: Edges{Top: 7}}, "third") // margin kept after a forced break
	pages = run(t, tr, page100)
	if len(pages) != 2 || pages[1][0].text != "third" || pages[1][0].y != 10+7+8 {
		t.Fatalf("pages %v", pages)
	}
}

func TestMarginTruncatedAtUnforcedBreak(t *testing.T) {
	tr := newTree(t)
	for i := 0; i < 3; i++ {
		para(tr, base(), "x")
	}
	para(tr, Style{Size: 10, Margin: Edges{Top: 4}}, "y")
	pages := run(t, tr, PageSpec{Width: 100, Height: 30})
	if len(pages) != 2 || pages[1][0].y != 8 {
		t.Fatalf("pages %v", pages)
	}
}

func TestDisplayNone(t *testing.T) {
	tr := newTree(t)
	p := tr.Element(tr.Root(), base())
	tr.Text(p, "a ")
	h := tr.Element(p, Style{Display: None, Size: 10})
	tr.Text(h, "hidden")
	tr.Text(p, "b")
	hb := tr.Element(tr.Root(), Style{Display: None, Size: 10})
	tr.Text(hb, "hidden block")
	if got := lines(run(t, tr, page100)[0]); !reflect.DeepEqual(got, []string{"a b"}) {
		t.Fatalf("got %q", got)
	}
}

func TestEmptyTreeGivesOnePage(t *testing.T) {
	if pages := run(t, newTree(t), page100); len(pages) != 1 || len(pages[0]) != 0 {
		t.Fatalf("pages %v", pages)
	}
}

// TestTextRoundTrip checks that the words laid out are exactly the input
// words, in order (Constitution Article 3.5).
func TestTextRoundTrip(t *testing.T) {
	src := strings.Repeat("The quick brown fox jumps over the lazy dog; well-known café ünïcode — 123. ", 40)
	tr := newTree(t)
	para(tr, Style{Size: 10, Align: AlignJustify}, src)
	var b strings.Builder
	for _, pg := range run(t, tr, PageSpec{Width: 200, Height: 150}) {
		for _, l := range lines(pg) {
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	got := strings.Fields(strings.ReplaceAll(b.String(), "-\n", "-"))
	if want := strings.Fields(src); !reflect.DeepEqual(got, want) {
		t.Fatalf("text changed by layout")
	}
}

func TestBuilderErrors(t *testing.T) {
	f := monoFace(t)
	cases := map[string]func() *Tree{
		"bad size": func() *Tree {
			tr := NewTree(base(), []*Face{f}, Limits{})
			tr.Element(tr.Root(), Style{Size: float32(math.NaN())})
			return tr
		},
		"bad face": func() *Tree {
			tr := NewTree(base(), []*Face{f}, Limits{})
			tr.Element(tr.Root(), Style{Size: 10, Face: 3})
			return tr
		},
		"bad parent": func() *Tree {
			tr := NewTree(base(), []*Face{f}, Limits{})
			tr.Text(tr.Text(tr.Root(), "x"), "y")
			return tr
		},
		"depth": func() *Tree {
			tr := NewTree(base(), []*Face{f}, Limits{MaxDepth: 3})
			n := tr.Root()
			for i := 0; i < 5; i++ {
				n = tr.Element(n, base())
			}
			return tr
		},
		"nodes": func() *Tree {
			tr := NewTree(base(), []*Face{f}, Limits{MaxNodes: 3})
			for i := 0; i < 5; i++ {
				tr.Text(tr.Root(), "x")
			}
			return tr
		},
		"text": func() *Tree {
			tr := NewTree(base(), []*Face{f}, Limits{MaxText: 4})
			tr.Text(tr.Root(), "hello")
			return tr
		},
	}
	for name, build := range cases {
		tr := build()
		if tr.Err() == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if err := Layout(context.Background(), tr, page100, func(*Page) error { return nil }); err == nil {
			t.Errorf("%s: Layout ignored the builder error", name)
		}
	}
	if !errors.Is(cases["depth"]().Err(), ErrLimit) {
		t.Error("depth error does not wrap ErrLimit")
	}
}

func TestInvalidInput(t *testing.T) {
	if _, err := NewFace("x", Metrics{Ascent: 1, Descent: 0.5}, nil); err == nil {
		t.Error("positive descent accepted")
	}
	if _, err := NewFace("x", Metrics{Ascent: 1}, map[rune]float32{'a': float32(math.Inf(1))}); err == nil {
		t.Error("infinite advance accepted")
	}
	tr := newTree(t)
	for _, spec := range []PageSpec{{}, {Width: 10, Height: 10, Margin: Edges{6, 6, 6, 6}}, {Width: 1e9, Height: 10}} {
		if err := Layout(context.Background(), tr, spec, func(*Page) error { return nil }); err == nil {
			t.Errorf("page %+v accepted", spec)
		}
	}
	tr.Text(tr.Root(), "bad \xff byte")
	pg := run(t, tr, page100)
	if lines(pg[0])[0] != "bad \uFFFD byte" {
		t.Errorf("invalid UTF-8 not replaced: %q", lines(pg[0]))
	}
}

func TestCancellationAndEmitError(t *testing.T) {
	tr := newTree(t)
	for i := 0; i < 50; i++ {
		para(tr, base(), "x")
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	err := Layout(ctx, tr, page100, func(*Page) error {
		if n++; n == 2 {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || n != 2 {
		t.Fatalf("err %v after %d pages", err, n)
	}
	stop := errors.New("stop")
	if err := Layout(context.Background(), tr, page100, func(*Page) error { return stop }); err != stop {
		t.Fatalf("emit error not returned: %v", err)
	}
}

// TestConcurrentLayouts runs many layouts of one tree at once (run with
// -race) and checks they are identical: the tree is read-only.
func TestConcurrentLayouts(t *testing.T) {
	tr := benchTree(t, 30)
	want := fmt.Sprint(run(t, tr, PageSpec{Width: 300, Height: 400}))
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := fmt.Sprint(run(t, tr, PageSpec{Width: 300, Height: 400})); got != want {
				t.Error("concurrent layout differs")
			}
		}()
	}
	wg.Wait()
}

func FuzzLayout(f *testing.F) {
	f.Add("hello world  well-known\n\ttext", uint8(0), uint16(100), uint16(50))
	f.Add(strings.Repeat("x", 300), uint8(3), uint16(1), uint16(1))
	face := monoFace(f)
	f.Fuzz(func(t *testing.T, text string, ws uint8, w, h uint16) {
		tr := NewTree(base(), []*Face{face}, Limits{})
		p := tr.Element(tr.Root(), Style{Size: 10, WhiteSpace: WhiteSpace(ws % 4), Align: TextAlign(ws % 4)})
		tr.Text(p, text)
		spec := PageSpec{Width: float32(w%2000) + 1, Height: float32(h%2000) + 1}
		pages := 0
		err := Layout(context.Background(), tr, spec, func(*Page) error {
			if pages++; pages > len(text)+2 { // at least one line per page
				return errors.New("no progress")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}
