package typeset

import (
	"context"
	"strings"
	"testing"
)

const benchWords = "Generated documents are laid out one page at a time, so memory stays " +
	"bounded by the page and not the document. Line breaking measures each word once, " +
	"and styles are shared between elements that look the same. "

// benchTree builds a document of n sections, each a heading and four
// paragraphs of about 100 words with an inline emphasis.
func benchTree(tb testing.TB, n int) *Tree {
	tb.Helper()
	tr := newTree(tb)
	h := Style{Size: 16, Margin: Edges{Top: 12, Bottom: 6}, BreakInside: BreakAvoid}
	p := Style{Size: 10, Margin: Edges{Bottom: 6}, Align: AlignJustify, Indent: 12}
	em := Style{Display: Inline, Size: 10}
	text := strings.Repeat(benchWords, 3)
	for i := 0; i < n; i++ {
		tr.Text(tr.Element(tr.Root(), h), "Section heading")
		for j := 0; j < 4; j++ {
			e := tr.Element(tr.Root(), p)
			tr.Text(e, text)
			tr.Text(tr.Element(e, em), " emphasised words ")
			tr.Text(e, text[:200])
		}
	}
	if tr.Err() != nil {
		tb.Fatal(tr.Err())
	}
	return tr
}

var a4 = PageSpec{Width: 595, Height: 842, Margin: Edges{56, 56, 56, 56}}

func layoutAll(tb testing.TB, tr *Tree) (pages int) {
	err := Layout(context.Background(), tr, a4, func(*Page) error { pages++; return nil })
	if err != nil {
		tb.Fatal(err)
	}
	return pages
}

func BenchmarkLayout(b *testing.B) {
	tr := benchTree(b, 250) // about 100,000 words
	pages := layoutAll(b, tr)
	words := len(strings.Fields(string(tr.text)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		layoutAll(b, tr)
	}
	b.ReportMetric(float64(pages), "pages")
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(words), "ns/word")
}

// TestAllocationBudget enforces Constitution Article 4.8: a warm layout
// allocates a small constant amount, independent of document length,
// because all scratch space is reused from one page to the next.
func TestAllocationBudget(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("allocation budget is measured in full runs without -race")
	}
	small, large := benchTree(t, 5), benchTree(t, 200)
	for _, tc := range []struct {
		name string
		tr   *Tree
	}{{"small", small}, {"large", large}} {
		layoutAll(t, tc.tr) // warm the engine pool
		allocs := testing.AllocsPerRun(20, func() { layoutAll(t, tc.tr) })
		if allocs > 4 {
			t.Errorf("%s document: %.0f allocations per layout, budget 4", tc.name, allocs)
		}
	}
}
