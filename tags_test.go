package sarekpdf

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"regexp"
	"strings"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// taggedFlow is a flow of each kind of element, long enough for several
// pages.
func taggedFlow(t *testing.T) *Flow {
	font := latinFont(t)
	f := NewFlow(Style{Fonts: []*Font{font}, Size: 10})
	h := f.Block(f.Root(), Style{Role: RoleHeading1, Size: 16})
	f.Text(h, "Heading")
	p := f.Block(f.Root(), Style{})
	f.Text(p, "Before ")
	f.Text(f.Span(p, Style{}), "plain span ")
	f.Text(f.Span(p, Style{Role: RoleCode}), "code")
	f.Text(p, " after.")
	tbl := f.Table(f.Root(), Style{Border: Border{Width: Edges{1, 1, 1, 1}}}, AutoWidth, AutoWidth)
	hr := f.HeaderRow(tbl, Style{})
	f.Text(f.Cell(hr, Style{}), "Item")
	f.Text(f.Cell(hr, Style{}), "Qty")
	for i := 0; i < 40; i++ {
		r := f.Row(tbl, Style{})
		f.Text(f.Cell(r, Style{}), fmt.Sprintf("Row%d", i))
		f.Text(f.Cell(r, Style{}), fmt.Sprint(i))
	}
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(1, 1, color.RGBA{255, 0, 0, 255})
	im, err := NewImage(img)
	if err != nil {
		t.Fatal(err)
	}
	f.Image(f.Root(), im, Style{Alt: "A red dot"}, 20, 20)
	l := f.Block(f.Root(), Style{Role: RoleList})
	for i := 1; i <= 2; i++ {
		li := f.Block(l, Style{Role: RoleListItem})
		f.Text(f.Block(li, Style{Role: RoleLabel}), fmt.Sprintf("%d.", i))
		f.Text(f.Block(li, Style{Role: RoleListBody, Lang: "fr"}), "Bonjour")
	}
	deco := f.Block(f.Root(), Style{Role: RoleArtifact})
	f.Text(deco, "decoration")
	return f
}

func TestWriteFlowTagged(t *testing.T) {
	f := taggedFlow(t)
	pl := testPage
	pl.Decorate = func(n int, c *Canvas) {
		c.SetFont(8, latinFont(t))
		c.FillText(10, 190, fmt.Sprintf("Page %d", n))
	}
	data, pages := writeFlow(t, f, pl, WithTags(Tags{Title: "Tagged sample", Lang: "en"}))
	if pages < 2 {
		t.Fatalf("%d pages", pages)
	}
	d := mustOpen(t, data)
	r := d.r
	cat := r.Catalog()
	if b, _ := r.Resolve(r.Dict(cat["MarkInfo"])["Marked"]).(pdf.Boolean); !bool(b) {
		t.Error("not marked")
	}
	if pdf.TextString(r.Resolve(cat["Lang"])) != "en" || d.Metadata().Title != "Tagged sample" {
		t.Errorf("lang %v title %q", cat["Lang"], d.Metadata().Title)
	}
	root := r.Dict(cat["StructTreeRoot"])
	doc := r.Dict(root["K"])
	if r.Name(doc["S"]) != "Document" {
		t.Fatalf("root element %v", doc["S"])
	}
	// The elements in reading order, as type, with their own marked
	// content counted.
	var outline []string
	mcrs := map[string]bool{} // page:mcid of every reference
	var walk func(e pdf.Dict, depth int)
	walk = func(e pdf.Dict, depth int) {
		s := string(r.Name(e["S"]))
		if alt := pdf.TextString(r.Resolve(e["Alt"])); alt != "" {
			s += "[" + alt + "]"
		}
		if lang := pdf.TextString(r.Resolve(e["Lang"])); lang != "" {
			s += "@" + lang
		}
		outline = append(outline, strings.Repeat(" ", depth)+s)
		pg, _ := e["Pg"].(pdf.Ref)
		for _, k := range r.Array(e["K"]) {
			switch v := r.Resolve(k).(type) {
			case pdf.Integer:
				mcrs[fmt.Sprintf("%v:%d", pg, v)] = true
			case pdf.Dict:
				if r.Name(v["Type"]) == "MCR" {
					p, _ := v["Pg"].(pdf.Ref)
					mcrs[fmt.Sprintf("%v:%d", p, r.Int(v["MCID"], -1))] = true
					continue
				}
				if pr, _ := v["P"].(pdf.Ref); pr == (pdf.Ref{}) {
					t.Errorf("%s has no parent", v["S"])
				}
				walk(v, depth+1)
			}
		}
	}
	walk(doc, 0)
	got := strings.Join(outline, "\n")
	for _, want := range []string{
		"Document\n H1\n P\n  Code\n Table\n  TR\n   TH\n   TH\n  TR\n   TD\n   TD\n",
		"\n Figure[A red dot]\n L\n  LI\n   Lbl\n   LBody@fr\n  LI\n   Lbl\n   LBody@fr",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("structure lacks %q:\n%s", want, got)
		}
	}
	// Every marked-content sequence on every page is referenced by its
	// element and by the page's parent tree entry; sequences are
	// balanced and outside text objects; decoration is an artifact.
	nums := r.Array(r.Dict(root["ParentTree"])["Nums"])
	bdc := regexp.MustCompile(`/(\w+) <</MCID (\d+)>> BDC`)
	for i, pg := range d.pages {
		raw, err := r.Decode(r.Stream(pg.Dict["Contents"]))
		if err != nil {
			t.Fatal(err)
		}
		content := string(raw)
		sp := r.Int(pg.Dict["StructParents"], -1)
		if sp < 0 || 2*sp+1 >= len(nums) {
			t.Fatalf("page %d: StructParents %d", i+1, sp)
		}
		parents := r.Array(nums[2*sp+1])
		ms := bdc.FindAllStringSubmatch(content, -1)
		if len(ms) != len(parents) {
			t.Errorf("page %d: %d sequences, parent tree has %d", i+1, len(ms), len(parents))
		}
		for _, m := range ms {
			if !mcrs[fmt.Sprintf("%v:%s", pg.Ref, m[2])] {
				t.Errorf("page %d: MCID %s not in the structure", i+1, m[2])
			}
		}
		depth, inText := 0, false
		for _, line := range strings.Split(content, "\n") {
			switch {
			case strings.HasSuffix(line, "BDC") || strings.HasSuffix(line, "BMC"):
				if inText && !strings.HasPrefix(line, "/Span") {
					t.Errorf("page %d: marked content opened in a text object", i+1)
				}
				depth++
			case line == "EMC" || strings.HasPrefix(line, "] TJ\nEMC"):
				depth--
			case line == "BT":
				inText = true
			case line == "ET":
				inText = false
			}
			if depth < 0 {
				t.Fatalf("page %d: unbalanced EMC", i+1)
			}
		}
		if depth != 0 {
			t.Errorf("page %d: %d sequences left open", i+1, depth)
		}
		if !strings.Contains(content, "/Artifact BMC") {
			t.Errorf("page %d: no artifacts", i+1)
		}
	}
	// The header row is in the structure once: its repeats on later
	// pages are artifacts.
	if n := strings.Count(got, "TH"); n != 2 {
		t.Errorf("%d header cells", n)
	}
	thRefs := 0
	var count func(e pdf.Dict)
	count = func(e pdf.Dict) {
		if r.Name(e["S"]) == "TH" {
			thRefs += len(r.Array(e["K"]))
		}
		for _, k := range r.Array(e["K"]) {
			if v, ok := r.Resolve(k).(pdf.Dict); ok && r.Name(v["Type"]) != "MCR" {
				count(v)
			}
		}
	}
	count(doc)
	if thRefs != 2 {
		t.Errorf("header cells hold %d sequences, want one each", thRefs)
	}
	// The text is unchanged by tagging.
	plain, _ := writeFlow(t, taggedFlow(t), pl)
	a, _ := mustOpen(t, plain).Text(t.Context())
	b, _ := d.Text(t.Context())
	if a != b {
		t.Errorf("tagging changed the text\n%q\n%q", a, b)
	}
	if !strings.Contains(got, "Code") || strings.Contains(got, "Span") {
		t.Errorf("spans: %s", got)
	}
}

func FuzzWriteFlowTagged(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	f.Add([]byte{3, 3, 3, 3, 3, 1, 1, 1, 19, 2, 7, 7, 7, 7})
	font := latinFont(f)
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 400 {
			return
		}
		fl := NewFlow(Style{Fonts: []*Font{font}, Size: 10})
		open := []Node{fl.Root()}
		var tables, rows []Node
		for i, op := range ops {
			top := open[len(open)-1]
			role := Role(op % 20)
			switch op % 8 {
			case 0:
				open = append(open, fl.Block(top, Style{Role: role}))
			case 1:
				fl.Text(top, fmt.Sprintf("word%d ", i))
			case 2:
				if len(open) > 1 {
					open = open[:len(open)-1]
				}
			case 3:
				fl.Text(fl.Span(top, Style{Role: role}), "span ")
			case 4:
				tables = append(tables, fl.Table(top, Style{}, AutoWidth))
			case 5:
				if len(tables) > 0 {
					if op&16 != 0 {
						rows = append(rows, fl.HeaderRow(tables[len(tables)-1], Style{}))
					} else {
						rows = append(rows, fl.Row(tables[len(tables)-1], Style{}))
					}
				}
			case 6:
				if len(rows) > 0 {
					open = append(open, fl.Cell(rows[len(rows)-1], Style{Role: role}))
				}
			case 7:
				open = append(open, fl.Block(top, Style{Role: RoleArtifact}))
			}
			if fl.Err() != nil {
				return
			}
		}
		var buf bytes.Buffer
		if _, err := WriteFlow(t.Context(), &buf, fl, testPage, WithTags(Tags{Title: "t", Lang: "en"})); err != nil {
			return
		}
		if _, err := OpenBytes(buf.Bytes()); err != nil {
			t.Fatal(err)
		}
	})
}
