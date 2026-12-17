package sarekpdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Trace-Arc/sarek_pdf/internal/content"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// rawPDF assembles a PDF from object bodies; objs[i] becomes object i+1
// and object 1 must be the catalog. Streams are given as
// "<<dict>>stream\n...\nendstream"; /Length is filled in.
func rawPDF(objs ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		if k := strings.Index(o, "stream\n"); k >= 0 && strings.HasPrefix(o, "<<") {
			body := o[k+len("stream\n") : strings.LastIndex(o, "\nendstream")]
			o = strings.Replace(o[:k], ">>", fmt.Sprintf("/Length %d>>", len(body)), 1) + o[k:]
		}
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f\r\n", len(objs)+1)
	for _, off := range offs {
		fmt.Fprintf(&b, "%010d 00000 n\r\n", off)
	}
	fmt.Fprintf(&b, "trailer\n<</Size %d/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

func contentStream(ops string) string { return "<<>>stream\n" + ops + "\nendstream" }

// onePage builds a one-page document with the given page attributes and
// content; object 4 is the content stream and 5 the font /F1.
func onePage(pageAttrs, ops string, extra ...string) []byte {
	objs := []string{
		"<</Type/Catalog/Pages 2 0 R>>",
		"<</Type/Pages/Kids[3 0 R]/Count 1>>",
		"<</Type/Page/Parent 2 0 R/MediaBox[0 0 600 800]/Resources<</Font<</F1 5 0 R>>>>/Contents 4 0 R" + pageAttrs + ">>",
		contentStream(ops),
		"<</Type/Font/Subtype/Type1/BaseFont/Helvetica/Encoding/WinAnsiEncoding>>",
	}
	return rawPDF(append(objs, extra...)...)
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustOpen(t *testing.T, data []byte) *Document {
	t.Helper()
	d, err := OpenBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func save(t *testing.T, e *Editor) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := e.Save(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// marker draws text with its baseline at display point (x, y).
func marker(text string, x, y float64) Overlay {
	return Overlay{
		Ops:   []byte(fmt.Sprintf("BT /M 12 Tf 1 0 0 -1 %g %g Tm (%s) Tj ET", x, y, text)),
		Fonts: map[string]StandardFont{"M": Helvetica},
	}
}

func find(t *testing.T, d *Document, text string) Match {
	t.Helper()
	ms, err := d.Search(context.Background(), text, SearchOptions{CaseSensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || len(ms[0].Rects) == 0 {
		t.Fatalf("%q: %d matches, want 1", text, len(ms))
	}
	return ms[0]
}

func TestEditWithoutChangesKeepsContent(t *testing.T) {
	ctx := context.Background()
	for _, compress := range []bool{false, true} {
		src := samplePDF(compress)
		d := mustOpen(t, src)
		out := mustOpen(t, save(t, d.Edit()))
		want, _ := d.Text(ctx)
		got, err := out.Text(ctx)
		if err != nil || got != want || out.NumPages() != d.NumPages() {
			t.Fatalf("compress=%v: text or page count changed by a rewrite", compress)
		}
		if out.Metadata().Title != d.Metadata().Title {
			t.Errorf("metadata lost: %q", out.Metadata().Title)
		}
	}
}

func TestEditRemoveAnnotations(t *testing.T) {
	src := onePage("/Annots[6 0 R 7 0 R 8 0 R 9 0 R 10 0 R]", "BT /F1 12 Tf 72 700 Td (Sheet) Tj ET",
		"<</Type/Annot/Subtype/Text/Rect[10 10 30 30]/T(Alice)/Contents(old)/Popup 7 0 R>>",
		"<</Type/Annot/Subtype/Popup/Rect[30 30 200 100]/Parent 6 0 R>>",
		"<</Type/Annot/Subtype/Link/Rect[50 50 90 60]/Dest[3 0 R/Fit]>>",
		"<</Type/Annot/Subtype/Text/Rect[40 40 60 60]/T(Other)/Contents(keep)>>",
		"<</Type/Annot/Subtype/Text/Rect[40 40 60 60]/T(Someone)/IRT 6 0 R/Contents(reply)>>",
	)
	e := mustOpen(t, src).Edit()
	var seen []string
	e.RemoveAnnotations(func(a Annotation) bool {
		seen = append(seen, a.Subtype+":"+a.Title)
		return a.Subtype == "Text" && a.Title == "Alice"
	})
	out := mustOpen(t, save(t, e))
	var kept []string
	for _, a := range out.r.Array(out.pages[0].Dict["Annots"]) {
		d := out.r.Dict(a)
		kept = append(kept, string(out.r.Name(d["Subtype"]))+":"+pdf.TextString(out.r.Resolve(d["T"])))
		if dest := out.r.Array(d["Dest"]); len(dest) > 0 && dest[0] != out.pages[0].Ref {
			t.Errorf("link destination not renumbered: %v", dest[0])
		}
	}
	// The pop-up and the reply of the removed note go with it.
	if strings.Join(kept, ",") != "Link:,Text:Other" {
		t.Fatalf("kept %v (offered %v)", kept, seen)
	}
}

func TestEditOverlayPositionOnRotatedAndCroppedPages(t *testing.T) {
	for _, rot := range []int{0, 90, 180, 270} {
		src := onePage(fmt.Sprintf("/CropBox[50 60 550 760]/Rotate %d", rot), "BT /F1 12 Tf 100 300 Td (Sheet) Tj ET")
		e := mustOpen(t, src).Edit()
		p, _ := e.Page(1)
		w, h := p.Size()
		if (rot%180 == 0 && (w != 500 || h != 700)) || (rot%180 != 0 && (w != 700 || h != 500)) {
			t.Fatalf("rotate %d: size %vx%v", rot, w, h)
		}
		if err := p.Draw(marker("MARKER", 100, 120)); err != nil {
			t.Fatal(err)
		}
		out := mustOpen(t, save(t, e))
		r := find(t, out, "MARKER").Rects[0]
		if math.Abs(r.X0-100) > 0.5 || r.Y0 > 120 || r.Y1 < 115 || r.Y0 < 100 {
			t.Errorf("rotate %d: MARKER at %+v, want baseline at (100, 120)", rot, r)
		}
		find(t, out, "Sheet") // the page's own content is still there
	}
}

func TestEditOverlayIsolatedFromUnbalancedContent(t *testing.T) {
	for _, ops := range []string{
		// A scale set at the top level, never saved or restored.
		"3 0 0 3 0 0 cm BT /F1 12 Tf 72 200 Td (Sheet) Tj ET",
		// Stray restores, then a saved state left open with a scale in force.
		"Q Q BT /F1 12 Tf 72 700 Td (Sheet) Tj ET q 3 0 0 3 0 0 cm 1 0 0 rg 0 0 50 50 re W n",
		// Both: a top-level scale, then more saves than restores.
		"2 0 0 2 0 0 cm q q 1 0 0 1 9 9 cm Q BT /F1 12 Tf 72 300 Td (Sheet) Tj ET",
	} {
		e := mustOpen(t, onePage("", ops)).Edit()
		p, _ := e.Page(1)
		p.Draw(marker("MARKER", 100, 120))
		out := mustOpen(t, save(t, e))
		r := find(t, out, "MARKER").Rects[0]
		// Helvetica "MARKER" at 12pt is 51.3pt wide; a leaked scale changes that.
		if w := r.X1 - r.X0; math.Abs(w-51.3) > 2 || math.Abs(r.X0-100) > 0.5 {
			t.Errorf("%q: MARKER at %+v, width %v", ops, r, w)
		}
	}
}

func TestEditAddPage(t *testing.T) {
	d := mustOpen(t, samplePDF(true))
	e := d.Edit()
	p, err := e.AddPage(842, 595)
	if err != nil || p.Number() != d.NumPages()+1 {
		t.Fatalf("AddPage: %v, number %d", err, p.Number())
	}
	p.Draw(marker("Added page", 36, 50))
	out := mustOpen(t, save(t, e))
	if out.NumPages() != d.NumPages()+1 {
		t.Fatalf("%d pages", out.NumPages())
	}
	if w, h, _ := out.PageSize(out.NumPages()); w != 842 || h != 595 {
		t.Fatalf("new page %vx%v", w, h)
	}
	if m := find(t, out, "Added page"); m.Page != out.NumPages() || math.Abs(m.Rects[0].X0-36) > 0.5 {
		t.Fatalf("match %+v", m)
	}
}

func TestEditResourceNamesDoNotClash(t *testing.T) {
	// The page already uses /SkOv1 for its own form XObject.
	src := rawPDF(
		"<</Type/Catalog/Pages 2 0 R>>",
		"<</Type/Pages/Kids[3 0 R]/Count 1>>",
		"<</Type/Page/Parent 2 0 R/MediaBox[0 0 600 800]/Resources<</XObject<</SkOv1 5 0 R>>>>/Contents 4 0 R>>",
		contentStream("/SkOv1 Do"),
		"<</Type/XObject/Subtype/Form/BBox[0 0 600 800]/Resources<</Font<</F1 6 0 R>>>>>>stream\nBT /F1 12 Tf 72 700 Td (Existing) Tj ET\nendstream",
		"<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>",
	)
	e := mustOpen(t, src).Edit()
	p, _ := e.Page(1)
	p.Draw(marker("MARKER", 100, 120))
	out := mustOpen(t, save(t, e))
	find(t, out, "Existing")
	find(t, out, "MARKER")
}

func TestEditOutputIsDeterministicAndCompact(t *testing.T) {
	src := onePage("", "BT /F1 12 Tf 72 700 Td (Sheet) Tj ET",
		"(ORPHAN-OBJECT-NOT-REFERENCED)")
	build := func() []byte {
		e := mustOpen(t, src).Edit()
		p, _ := e.Page(1)
		p.Draw(marker("MARKER", 100, 120))
		e.AddPage(300, 300)
		return save(t, e)
	}
	a, b := build(), build()
	if !bytes.Equal(a, b) {
		t.Fatal("two saves of the same edit differ")
	}
	r, err := pdf.NewReader(a, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.Version < "1.7" || !r.UsesXrefStream() {
		t.Errorf("version %s, xref stream %v", r.Version, r.UsesXrefStream())
	}
	for n := uint32(1); n < r.MaxObjectNumber(); n++ {
		if o, _ := r.Object(pdf.Ref{Num: n}); o == pdf.String("ORPHAN-OBJECT-NOT-REFERENCED") {
			t.Fatal("unused object was copied")
		}
	}
}

// TestEditKeepsNumbersExact guards against rounding: a page box written
// as 595.319 instead of 595.32 shifts every mark on the page.
func TestEditKeepsNumbersExact(t *testing.T) {
	src := rawPDF(
		"<</Type/Catalog/Pages 2 0 R>>",
		"<</Type/Pages/Kids[3 0 R]/Count 1>>",
		"<</Type/Page/Parent 2 0 R/MediaBox[0 0 841.92 595.32]/CropBox[0.0004 0.0007 841.9196 595.3189]/UserUnit 1.0000001/Contents 4 0 R>>",
		contentStream("0 0 1 1 re f"),
	)
	out := mustOpen(t, save(t, mustOpen(t, src).Edit()))
	pg := out.pages[0]
	if pg.MediaBox != [4]float64{0, 0, 841.92, 595.32} || pg.CropBox != [4]float64{0.0004, 0.0007, 841.9196, 595.3189} {
		t.Fatalf("boxes changed: %v %v", pg.MediaBox, pg.CropBox)
	}
	if u := out.r.Num(pg.Dict["UserUnit"], 0); u != 1.0000001 {
		t.Fatalf("UserUnit %v", u)
	}
}

func TestEditValidation(t *testing.T) {
	e := mustOpen(t, samplePDF(false)).Edit()
	if _, err := e.Page(0); err == nil {
		t.Error("page 0 accepted")
	}
	if _, err := e.AddPage(1, 1e6); err == nil {
		t.Error("huge page accepted")
	}
	p, _ := e.Page(1)
	for _, o := range []Overlay{
		{},
		{Ops: []byte("x"), Fonts: map[string]StandardFont{"F": "Arial"}},
		{Ops: []byte("x"), Fonts: map[string]StandardFont{"a b": Helvetica}},
		{Ops: []byte("x"), Opacity: map[string]Opacity{"G": {Stroke: 2}}},
		{Ops: []byte("x"), Opacity: map[string]Opacity{"G": {Fill: math.NaN()}}},
	} {
		if err := p.Draw(o); err == nil {
			t.Errorf("overlay %+v accepted", o)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.Save(ctx, &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled save: %v", err)
	}
}

func TestEditOverlayIsCopied(t *testing.T) {
	e := mustOpen(t, onePage("", "")).Edit()
	p, _ := e.Page(1)
	o := marker("MARKER", 100, 120)
	p.Draw(o)
	copy(o.Ops, "XXXXXXXXXXXXX") // the caller reusing its buffer must not change the edit
	o.Fonts["M"] = Courier
	find(t, mustOpen(t, save(t, e)), "MARKER")
}

func TestSaveBalance(t *testing.T) {
	for _, tc := range []struct {
		ops      string
		end, low int
	}{
		{"q Q", 0, 0},
		{"q q 1 0 0 1 5 5 cm", 2, 0},
		{"Q q", 0, -1},
		{"(q \\) q) Q", -1, -1},
		{"<71> /q q", 1, 0},
		{"<< /Q (Q) >> BDC q", 1, 0},
		{"% q q\nQ", -1, -1},
		{"BI /W 2 /H 1 /BPC 8 /CS /G ID \x71\x51 EI Q", -1, -1},
		{"qQq", 0, 0}, // one token "qQq", not an operator q
		{"(unterminated q", 0, 0},
	} {
		end, low := content.SaveBalance([]byte(tc.ops))
		if end != tc.end || low != tc.low {
			t.Errorf("%q: end %d low %d, want %d %d", tc.ops, end, low, tc.end, tc.low)
		}
	}
}

// FuzzEdit checks that any document sarek_pdf can open can be edited and
// saved, and that the result opens again with the same number of pages.
func FuzzEdit(f *testing.F) {
	f.Add(samplePDF(false))
	f.Add(samplePDF(true))
	f.Add(onePage("/Rotate 90/Annots[6 0 R]", "Q q", "<</Type/Annot/Subtype/Text/Rect[0 0 1 1]/T(x)>>"))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := OpenBytes(data, WithWorkers(1))
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		e := d.Edit()
		e.RemoveAnnotations(func(a Annotation) bool { return a.Subtype == "Text" })
		p, _ := e.Page(1)
		p.Draw(marker("MARKER", 10, 20))
		var buf bytes.Buffer
		if err := e.Save(ctx, &buf); err != nil {
			if ctx.Err() != nil {
				return
			}
			t.Fatalf("save: %v", err)
		}
		out, err := OpenBytes(buf.Bytes(), WithWorkers(1))
		if err != nil {
			t.Fatalf("saved file does not open: %v", err)
		}
		if out.NumPages() != d.NumPages() {
			t.Fatalf("%d pages, want %d", out.NumPages(), d.NumPages())
		}
	})
}
