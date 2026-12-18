package sarekpdf

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"testing"
	"time"
)

func deflated(s string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.String()
}

// attachmentsPDF has an embedded files name tree of two levels, a file
// attachment annotation on its page and a file associated with the
// document that the name tree also lists.
func attachmentsPDF() []byte {
	csv := deflated("a,b\n1,2\n")
	return rawPDF(
		"<</Type/Catalog/Pages 2 0 R/Names<</EmbeddedFiles 6 0 R/Dests<</Names[(top)[3 0 R/Fit]]>>>>/AF[10 0 R]>>",
		"<</Type/Pages/Kids[3 0 R]/Count 1>>",
		"<</Type/Page/Parent 2 0 R/MediaBox[0 0 600 800]/Contents 4 0 R/Annots[13 0 R]>>",
		contentStream("0 g 10 10 50 50 re f"),
		"<<>>",
		"<</Kids[7 0 R]>>",
		"<</Limits[(data.csv)(report.txt)]/Names[(report.txt) 8 0 R (data.csv) 10 0 R]>>",
		"<</Type/Filespec/F(old\\\\path\\\\report.txt)/UF(report.txt)/Desc(The report)/EF<</F 9 0 R>>>>",
		"<</Type/EmbeddedFile/Subtype/text#2Fplain/Params<</Size 5/ModDate(D:20240102030405Z)>>/Length 5>>\nstream\nhello\nendstream",
		"<</Type/Filespec/UF(data.csv)/AFRelationship/Data/EF<</UF 11 0 R>>>>",
		fmt.Sprintf("<</Type/EmbeddedFile/Subtype/text#2Fcsv/Filter/FlateDecode/Length %d>>\nstream\n%s\nendstream", len(csv), csv),
		"<</Type/EmbeddedFile/Length 3>>\nstream\nPNG\nendstream",
		"<</Type/Annot/Subtype/FileAttachment/Rect[10 10 30 30]/FS<</Type/Filespec/F(pic.png)/EF<</F 12 0 R>>>>>>",
	)
}

func TestAttachments(t *testing.T) {
	d := mustOpen(t, attachmentsPDF())
	as := d.Attachments()
	type want struct {
		name, desc, mime, data, rel string
		size, page                 int
	}
	wants := []want{
		{"data.csv", "", "text/csv", "a,b\n1,2\n", "Data", -1, 0},
		{"report.txt", "The report", "text/plain", "hello", "", 5, 0},
		{"pic.png", "", "", "PNG", "", -1, 1},
	}
	if len(as) != len(wants) {
		t.Fatalf("%d attachments: %+v", len(as), as)
	}
	for i, w := range wants {
		a := as[i]
		data, err := a.Data()
		if err != nil || a.Name != w.name || a.Description != w.desc || a.MIME != w.mime || string(data) != w.data ||
			a.Relationship != w.rel || a.Size != w.size || a.Page != w.page {
			t.Errorf("attachment %d: %+v data %q %v", i, a, data, err)
		}
	}
	if as[1].Modified != "D:20240102030405Z" {
		t.Errorf("modified %q", as[1].Modified)
	}
	if _, err := (Attachment{}).Data(); err != ErrNoAttachmentData {
		t.Errorf("empty attachment: %v", err)
	}
}

func TestEditAttach(t *testing.T) {
	e := mustOpen(t, attachmentsPDF()).Edit()
	must(t, e.Attach(NewAttachment{Name: "notes.md", Data: bytes.Repeat([]byte("note "), 100), MIME: "text/markdown",
		Description: "Notes", Modified: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Relationship: "Supplement"}))
	must(t, e.Attach(NewAttachment{Name: "report.txt", Data: []byte("replaced")}))
	if err := e.Attach(NewAttachment{Name: "x", Relationship: "Bogus"}); err == nil {
		t.Error("unknown relationship accepted")
	}
	if err := e.Attach(NewAttachment{}); err == nil {
		t.Error("nameless attachment accepted")
	}
	for _, enc := range []bool{false, true} {
		var out []byte
		if enc {
			out = saveWith(t, e, WithEncryption(Encryption{UserPassword: "u", OwnerPassword: "o"}))
		} else {
			out = save(t, e)
		}
		d, err := OpenBytes(out, WithPassword("u"))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]Attachment{}
		for _, a := range d.Attachments() {
			got[a.Name] = a
		}
		notes, ok := got["notes.md"]
		data, _ := notes.Data()
		if !ok || string(data) != string(bytes.Repeat([]byte("note "), 100)) || notes.MIME != "text/markdown" ||
			notes.Description != "Notes" || notes.Relationship != "Supplement" || notes.Size != 500 || notes.Modified == "" {
			t.Errorf("enc %v: notes %+v %q", enc, notes, data)
		}
		if data, _ := got["report.txt"].Data(); string(data) != "replaced" {
			t.Errorf("enc %v: report %q", enc, data)
		}
		for _, n := range []string{"data.csv", "pic.png"} {
			if _, ok := got[n]; !ok {
				t.Errorf("enc %v: %s lost", enc, n)
			}
		}
		// The document's other names are kept.
		if d.lookupNameTree(d.r.Dict(d.r.Dict(d.r.Catalog()["Names"])["Dests"]), "top", 0) == nil {
			t.Errorf("enc %v: named destination lost", enc)
		}
	}
}
