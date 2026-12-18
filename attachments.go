package sarekpdf

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// Attachment is a file embedded in a PDF (ISO 32000-2 §7.11.4): listed in
// the document's embedded files, attached to a page by a file attachment
// annotation (§12.5.6.15), or associated with the document or a page
// (§14.13). A portfolio's files are its embedded files.
type Attachment struct {
	// Name is the file's name.
	Name string
	// Description is the text the file is described by, if any.
	Description string
	// MIME is the file's media type, such as "application/pdf", if the
	// PDF gives one.
	MIME string
	// Size is the file's size in bytes as the PDF declares it, or -1.
	Size int
	// Created and Modified are the dates the PDF gives, as PDF date
	// strings (§7.9.4), or empty.
	Created, Modified string
	// Page is the 1-based page the file is attached to, 0 for a file of
	// the document.
	Page int
	// Relationship is how an associated file relates to what it is
	// associated with (AFRelationship: Source, Data, Alternative,
	// Supplement, EncryptedPayload, FormData, Schema, Unspecified), or
	// empty.
	Relationship string

	d *Document
	s *pdf.Stream
}

// ErrNoAttachmentData is returned for an attachment whose file data the
// PDF does not hold.
var ErrNoAttachmentData = errors.New("sarekpdf: the attachment holds no file data")

// Data returns the file's contents.
func (a Attachment) Data() ([]byte, error) {
	if a.d == nil || a.s == nil {
		return nil, ErrNoAttachmentData
	}
	return a.d.r.Decode(a.s)
}

// Attachments lists the files embedded in the document, each once: the
// document's own first, in name order, then those of each page.
func (d *Document) Attachments() []Attachment {
	r := d.r
	var out []Attachment
	seen := map[*pdf.Stream]bool{}
	add := func(spec pdf.Object, page int, key string) {
		if a, ok := d.attachment(spec, page, key); ok && !seen[a.s] {
			seen[a.s] = true
			out = append(out, a)
		}
	}
	cat := r.Catalog()
	type entry struct {
		key  string
		spec pdf.Object
	}
	var named []entry
	d.walkNameTree(r.Dict(r.Dict(cat["Names"])["EmbeddedFiles"]), func(k string, v pdf.Object) {
		named = append(named, entry{k, v})
	}, 0)
	sort.SliceStable(named, func(i, j int) bool { return named[i].key < named[j].key })
	for _, e := range named {
		add(e.spec, 0, e.key)
	}
	for _, f := range r.Array(cat["AF"]) {
		add(f, 0, "")
	}
	for i, pg := range d.pages {
		for _, f := range r.Array(pg.Dict["AF"]) {
			add(f, i+1, "")
		}
		for _, a := range r.Array(pg.Dict["Annots"]) {
			ad := r.Dict(a)
			if r.Name(ad["Subtype"]) == "FileAttachment" {
				add(ad["FS"], i+1, "")
			}
		}
	}
	return out
}

// attachment reads a file specification (§7.11.3) that embeds a file.
func (d *Document) attachment(o pdf.Object, page int, key string) (Attachment, bool) {
	r := d.r
	fs := r.Dict(o)
	if fs == nil {
		return Attachment{}, false
	}
	ef := r.Dict(fs["EF"])
	var s *pdf.Stream
	for _, k := range []pdf.Name{"UF", "F", "Unix", "Mac", "DOS"} {
		if s = r.Stream(ef[k]); s != nil {
			break
		}
	}
	if s == nil {
		return Attachment{}, false
	}
	a := Attachment{d: d, s: s, Page: page, Size: -1,
		Description:  pdf.TextString(r.Resolve(fs["Desc"])),
		Relationship: string(r.Name(fs["AFRelationship"]))}
	for _, k := range []pdf.Name{"UF", "F", "Unix", "Mac", "DOS"} {
		if a.Name = pdf.TextString(r.Resolve(fs[k])); a.Name != "" {
			break
		}
	}
	if a.Name == "" {
		a.Name = key
	}
	// A name given as a path names the file at its end.
	if i := strings.LastIndexAny(a.Name, `/\:`); i >= 0 && i < len(a.Name)-1 {
		a.Name = a.Name[i+1:]
	}
	a.MIME = string(r.Name(s.Dict["Subtype"]))
	params := r.Dict(s.Dict["Params"])
	if v, ok := pdf.Num(r.Resolve(params["Size"])); ok && v >= 0 {
		a.Size = int(v)
	}
	a.Created = pdf.TextString(r.Resolve(params["CreationDate"]))
	a.Modified = pdf.TextString(r.Resolve(params["ModDate"]))
	return a, true
}

// walkNameTree calls fn for every entry of a name tree (§7.9.6).
func (d *Document) walkNameTree(node pdf.Dict, fn func(string, pdf.Object), depth int) {
	if node == nil || depth > 32 {
		return
	}
	names := d.r.Array(node["Names"])
	for i := 0; i+1 < len(names); i += 2 {
		fn(pdf.TextString(d.r.Resolve(names[i])), names[i+1])
	}
	for _, kid := range d.r.Array(node["Kids"]) {
		d.walkNameTree(d.r.Dict(kid), fn, depth+1)
	}
}

// NewAttachment describes a file for Editor.Attach.
type NewAttachment struct {
	Name        string
	Data        []byte
	Description string
	// MIME is the file's media type, such as "text/csv"; optional.
	MIME string
	// Modified is the file's modification date; zero for none.
	Modified time.Time
	// Relationship, if set, also associates the file with the document
	// (§14.13): "Source", "Data", "Alternative", "Supplement" or
	// "Unspecified".
	Relationship string
}

// Attach embeds a file in the document, beside those it has. A file of
// the same name replaces the one there.
func (e *Editor) Attach(a NewAttachment) error {
	if a.Name == "" {
		return errors.New("sarekpdf: an attachment needs a name")
	}
	switch a.Relationship {
	case "", "Source", "Data", "Alternative", "Supplement", "Unspecified":
	default:
		return errors.New("sarekpdf: unknown attachment relationship " + a.Relationship)
	}
	for i, x := range e.attach {
		if x.Name == a.Name {
			e.attach[i] = a
			return nil
		}
	}
	e.attach = append(e.attach, a)
	return nil
}

// writeAttachments adds the attached files to the catalog cat being
// written: the embedded files name tree, with the source's entries, and
// the associated files.
func (e *Editor) writeAttachments(c *copier, cw *pdf.CompactWriter, cat pdf.Dict) {
	if len(e.attach) == 0 {
		return
	}
	r := e.d.r
	entries := map[string]pdf.Object{}
	srcNames := r.Dict(r.Catalog()["Names"])
	e.d.walkNameTree(r.Dict(srcNames["EmbeddedFiles"]), func(k string, v pdf.Object) {
		if _, ok := entries[k]; !ok {
			entries[k] = c.copy(v)
		}
	}, 0)
	var af pdf.Array
	for _, f := range r.Array(r.Catalog()["AF"]) {
		af = append(af, c.copy(f))
	}
	for _, a := range e.attach {
		params := pdf.Dict{"Size": pdf.Integer(len(a.Data))}
		if !a.Modified.IsZero() {
			params["ModDate"] = pdfDate(a.Modified)
		}
		sd := pdf.Dict{"Type": pdf.Name("EmbeddedFile"), "Params": params}
		if a.MIME != "" {
			sd["Subtype"] = pdf.Name(a.MIME)
		}
		file := c.alloc()
		cw.Write(file, compressed(sd, a.Data))
		spec := pdf.Dict{"Type": pdf.Name("Filespec"), "F": pdf.TextStringObject(a.Name),
			"UF": pdf.TextStringObject(a.Name), "EF": pdf.Dict{"F": file, "UF": file}}
		if a.Description != "" {
			spec["Desc"] = pdf.TextStringObject(a.Description)
		}
		if a.Relationship != "" {
			spec["AFRelationship"] = pdf.Name(a.Relationship)
		}
		ref := c.alloc()
		cw.Write(ref, spec)
		entries[a.Name] = ref
		if a.Relationship != "" {
			af = append(af, ref)
		}
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	names := make(pdf.Array, 0, 2*len(keys))
	for _, k := range keys {
		names = append(names, pdf.TextStringObject(k), entries[k])
	}
	// The names dictionary anew: the source's other trees, copied, and
	// the embedded files.
	nd := pdf.Dict{}
	for k, v := range srcNames {
		if k != "EmbeddedFiles" {
			nd[k] = c.copy(v)
		}
	}
	nd["EmbeddedFiles"] = pdf.Dict{"Names": names}
	cat["Names"] = nd
	if len(af) > 0 {
		cat["AF"] = af
	}
}
