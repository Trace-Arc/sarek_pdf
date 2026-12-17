package sarekpdf

import (
	"bytes"
	"context"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/Trace-Arc/sarek_pdf/internal/content"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/model"
)

// annots returns the annotation dictionaries of page n of d, in order.
func annots(d *Document, n int) []pdf.Dict {
	var out []pdf.Dict
	for _, a := range d.r.Array(d.pages[n-1].Dict["Annots"]) {
		out = append(out, d.r.Dict(a))
	}
	return out
}

func text(d *Document, o pdf.Object) string { return pdf.TextString(d.r.Resolve(o)) }

// toDisplay maps a user-space point of page n to display space.
func toDisplay(d *Document, n int, x, y float64) model.Point {
	pg := d.pages[n-1]
	m, _, _ := content.PageMatrix(pg.CropBox, pg.Rotate)
	return m.Apply(x, y)
}

func nearPt(a, b model.Point) bool { return math.Abs(a.X-b.X) < 1e-6 && math.Abs(a.Y-b.Y) < 1e-6 }

func TestNotesRoundTrip(t *testing.T) {
	zone := time.FixedZone("IST", 5*3600+1800)
	created := time.Date(2026, 12, 17, 10, 30, 0, 0, zone)
	for _, rot := range []int{0, 90, 180, 270} {
		e := mustOpen(t, onePage("/CropBox[20 30 580 770]/Rotate "+strconv.Itoa(rot), "")).Edit()
		p, _ := e.Page(1)
		first, err := p.AddNote(Note{
			At: model.Point{X: 100, Y: 120}, Author: "Zoë 张伟", Subject: "Review",
			Contents: "Line one\nسطر ثان — 第二行", Name: "note-1",
			Color: model.Color{R: 51, G: 102, B: 204}, Opacity: 0.6, Locked: true, Open: true,
			Created: created, Modified: created.Add(time.Hour), Icon: IconNote,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.AddNote(Note{At: model.Point{X: 130, Y: 120}, Author: "Ana", Contents: "Agreed.", ReplyTo: first}); err != nil {
			t.Fatal(err)
		}
		out := mustOpen(t, save(t, e))
		as := annots(out, 1)
		if len(as) != 4 { // two notes, each with its pop-up
			t.Fatalf("rotate %d: %d annotations", rot, len(as))
		}
		note, popup, reply := as[0], as[1], as[2]
		checks := map[string][2]string{
			"subtype":  {string(out.r.Name(note["Subtype"])), "Text"},
			"author":   {text(out, note["T"]), "Zoë 张伟"},
			"contents": {text(out, note["Contents"]), "Line one\nسطر ثان — 第二行"},
			"subject":  {text(out, note["Subj"]), "Review"},
			"name":     {text(out, note["NM"]), "note-1"},
			"icon":     {string(out.r.Name(note["Name"])), "Note"},
			"created":  {text(out, note["CreationDate"]), "D:20261217103000+05'30'"},
			"modified": {text(out, note["M"]), "D:20261217113000+05'30'"},
			"popup":    {string(out.r.Name(popup["Subtype"])), "Popup"},
			"reply":    {text(out, reply["Contents"]), "Agreed."},
			"reply to": {string(out.r.Name(reply["RT"])), "R"},
		}
		for what, v := range checks {
			if v[0] != v[1] {
				t.Errorf("rotate %d: %s = %q, want %q", rot, what, v[0], v[1])
			}
		}
		if f := out.r.Int(note["F"], 0); f != flagPrint|flagNoZoom|flagNoRotate|flagReadOnly|flagLocked|flagLockedContents {
			t.Errorf("flags %b", f)
		}
		if c := out.r.Numbers(note["C"]); len(c) != 3 || math.Abs(c[0]-0.2) > 1e-9 || math.Abs(c[2]-0.8) > 1e-9 {
			t.Errorf("colour %v", c)
		}
		if ca := out.r.Num(note["CA"], 1); ca != 0.6 {
			t.Errorf("opacity %v", ca)
		}
		// The note points to its pop-up, and the pop-up back to the note.
		if pr, ok := note["Popup"].(pdf.Ref); !ok || out.r.Dict(pr)["Parent"] == nil ||
			text(out, out.r.Dict(out.r.Dict(pr)["Parent"])["NM"]) != "note-1" ||
			text(out, out.r.Dict(popup["Parent"])["NM"]) != "note-1" {
			t.Error("note and pop-up are not linked both ways")
		}
		if irt, ok := reply["IRT"].(pdf.Ref); !ok || out.r.Dict(irt)["NM"] == nil {
			t.Error("reply does not point to the first note")
		}
		ap := out.r.Stream(out.r.Dict(note["AP"])["N"])
		if ap == nil || out.r.Name(ap.Dict["Subtype"]) != "Form" {
			t.Error("note has no appearance")
		}
		// The icon's top-left corner is where it was placed.
		r := out.r.Numbers(note["Rect"])
		if got := toDisplay(out, 1, r[0], r[3]); !nearPt(got, model.Point{X: 100, Y: 120}) {
			t.Errorf("rotate %d: icon corner at %v", rot, got)
		}
	}
}

func TestNoteDefaults(t *testing.T) {
	e := mustOpen(t, onePage("", "")).Edit()
	p, _ := e.Page(1)
	p.AddNote(Note{At: model.Point{X: 10, Y: 10}, Contents: "x"})
	out := mustOpen(t, save(t, e))
	note := annots(out, 1)[0]
	if c := out.r.Numbers(note["C"]); len(c) != 3 || c[0] != 1 || c[2] != 0 {
		t.Errorf("default colour %v, want yellow", c)
	}
	for _, k := range []pdf.Name{"CA", "M", "CreationDate", "T", "IRT"} {
		if _, ok := note[k]; ok {
			t.Errorf("%s set without being asked for", k)
		}
	}
	if f := out.r.Int(note["F"], 0); f != flagPrint|flagNoZoom|flagNoRotate {
		t.Errorf("flags %b", f)
	}
	if out.r.Name(note["Name"]) != "Comment" {
		t.Errorf("icon %v", note["Name"])
	}
}

func TestLinksRoundTrip(t *testing.T) {
	for _, rot := range []int{0, 90} {
		e := mustOpen(t, onePage("/Rotate "+strconv.Itoa(rot), "")).Edit()
		p, _ := e.Page(1)
		if _, err := e.AddPage(842, 595); err != nil {
			t.Fatal(err)
		}
		area := model.Rect{X0: 100, Y0: 200, X1: 180, Y1: 220}
		if err := p.AddLink(Link{Rect: area, Page: 2, At: model.Point{X: 0, Y: 50}}); err != nil {
			t.Fatal(err)
		}
		if err := p.AddLink(Link{Rect: area, URL: "https://例え.jp/パス?q=a b"}); err != nil {
			t.Fatal(err)
		}
		out := mustOpen(t, save(t, e))
		as := annots(out, 1)
		if len(as) != 2 {
			t.Fatalf("%d annotations", len(as))
		}
		dest := out.r.Array(as[0]["Dest"])
		if len(dest) != 5 || dest[0] != out.pages[1].Ref || out.r.Name(dest[1]) != "XYZ" {
			t.Fatalf("rotate %d: destination %v", rot, dest)
		}
		// The target point maps back to (0, 50) of the added page.
		if got := toDisplay(out, 2, out.r.Num(dest[2], -1), out.r.Num(dest[3], -1)); !nearPt(got, model.Point{X: 0, Y: 50}) {
			t.Errorf("target %v", got)
		}
		uri := text(out, out.r.Dict(as[1]["A"])["URI"])
		if want := "https://%E4%BE%8B%E3%81%88.jp/%E3%83%91%E3%82%B9?q=a%20b"; uri != want {
			t.Errorf("URI %q, want %q", uri, want)
		}
		// The clickable area is where it was placed, on a rotated page too.
		r := out.r.Numbers(as[1]["Rect"])
		a, b := toDisplay(out, 1, r[0], r[1]), toDisplay(out, 1, r[2], r[3])
		got := model.Rect{X0: math.Min(a.X, b.X), Y0: math.Min(a.Y, b.Y), X1: math.Max(a.X, b.X), Y1: math.Max(a.Y, b.Y)}
		if math.Abs(got.X0-area.X0)+math.Abs(got.Y0-area.Y0)+math.Abs(got.X1-area.X1)+math.Abs(got.Y1-area.Y1) > 1e-6 {
			t.Errorf("rotate %d: link area %v, want %v", rot, got, area)
		}
	}
}

func TestAnnotationValidation(t *testing.T) {
	e := mustOpen(t, onePage("", "")).Edit()
	p, _ := e.Page(1)
	other, _ := e.AddPage(100, 100)
	ref, _ := other.AddNote(Note{Contents: "elsewhere"})
	for name, n := range map[string]Note{
		"opacity":      {Opacity: 1.5},
		"NaN":          {At: model.Point{X: math.NaN()}},
		"icon":         {Icon: 9},
		"cross-page":   {ReplyTo: ref},
		"infinite pos": {At: model.Point{Y: math.Inf(-1)}},
	} {
		if _, err := p.AddNote(n); err == nil {
			t.Errorf("note %s accepted", name)
		}
	}
	area := model.Rect{X1: 10, Y1: 10}
	for name, l := range map[string]Link{
		"no target":   {Rect: area},
		"two targets": {Rect: area, URL: "https://example.com", Page: 1},
		"empty area":  {Rect: model.Rect{X0: 5, X1: 5, Y1: 10}, Page: 1},
		"NaN":         {Rect: model.Rect{X1: math.NaN(), Y1: 1}, Page: 1},
		"bad page":    {Rect: area, Page: -1},
	} {
		if err := p.AddLink(l); err == nil {
			t.Errorf("link %s accepted", name)
		}
	}
	// A target beyond the last page is found when saving.
	p.AddLink(Link{Rect: area, Page: 3})
	if err := e.Save(context.Background(), &bytes.Buffer{}); err == nil {
		t.Error("link to a missing page saved")
	}
}

// TestNotesCanBeRemovedLater checks that notes written here are found
// again by RemoveAnnotations, with their pop-ups and replies.
func TestNotesCanBeRemovedLater(t *testing.T) {
	e := mustOpen(t, onePage("", "")).Edit()
	p, _ := e.Page(1)
	a, _ := p.AddNote(Note{Author: "Alice", Contents: "Please check"})
	p.AddNote(Note{Author: "Bob", Contents: "Done", ReplyTo: a})
	p.AddNote(Note{Author: "Bob", Contents: "Separate remark", At: model.Point{X: 50, Y: 50}})
	e2 := mustOpen(t, save(t, e)).Edit()
	e2.RemoveAnnotations(func(an Annotation) bool { return an.Subtype == "Text" && an.Title == "Alice" })
	out := mustOpen(t, save(t, e2))
	as := annots(out, 1)
	if len(as) != 2 || text(out, as[0]["Contents"]) != "Separate remark" || out.r.Name(as[1]["Subtype"]) != "Popup" {
		t.Fatalf("left %d annotations", len(as))
	}
}

func TestAnnotationsAreDeterministic(t *testing.T) {
	build := func() []byte {
		e := mustOpen(t, onePage("/Rotate 90", "")).Edit()
		p, _ := e.Page(1)
		n, err := p.AddNote(Note{Author: "A", Contents: "one", Name: "x"})
		must(t, err)
		_, err = p.AddNote(Note{Author: "B", Contents: "two", ReplyTo: n})
		must(t, err)
		must(t, p.AddLink(Link{Rect: model.Rect{X1: 10, Y1: 10}, URL: "https://example.com"}))
		return save(t, e)
	}
	if !bytes.Equal(build(), build()) {
		t.Fatal("same annotations, different bytes")
	}
}

func TestEncodeURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com/a?b=c#d": "https://example.com/a?b=c#d",
		"mailto:zoë@example.com":      "mailto:zo%C3%AB@example.com",
		"https://x.org/a b\t":         "https://x.org/a%20b%09",
		"https://مثال.إختبار/":        "https://%D9%85%D8%AB%D8%A7%D9%84.%D8%A5%D8%AE%D8%AA%D8%A8%D8%A7%D8%B1/",
	} {
		if got := encodeURL(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
