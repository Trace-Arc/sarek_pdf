package sarekpdf

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Trace-Arc/sarek_pdf/internal/content"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/model"
)

// Note is a sticky note: an icon on the page that opens a pop-up with
// text (a text annotation, ISO 32000-2 §12.5.6.4). Readers list notes in
// their comments panel with their author and date, and show replies as a
// thread.
type Note struct {
	// At is the top-left corner of the icon, in display space.
	At       model.Point
	Contents string // the note's text; any script, line breaks kept
	Author   string // shown as the note's author (/T)
	Subject  string
	// Name is a unique identifier, kept with the note so applications can
	// recognise their own notes later (for example to replace them).
	Name string
	// Color is the colour of the icon and pop-up; the zero value is yellow.
	Color model.Color
	// Opacity of the icon, in (0, 1]; zero means opaque.
	Opacity float64
	Icon    NoteIcon
	Open    bool // show the pop-up open when the document is opened
	// Created and Modified are the note's dates; zero values are left out,
	// which keeps output that does not set them reproducible.
	Created, Modified time.Time
	// Locked stops readers that honour it from moving, editing or
	// deleting the note (flags ReadOnly, Locked and LockedContents).
	Locked bool
	// ReplyTo makes this note a reply to an earlier note on the same page.
	ReplyTo NoteRef
}

// NoteIcon is the symbol a note shows on the page.
type NoteIcon uint8

const (
	IconComment NoteIcon = iota // a speech bubble
	IconNote                    // a sheet of paper
)

// NoteRef refers to a note added with AddNote, for replies.
type NoteRef struct {
	page  *EditPage
	index int // 1-based; 0 means no note
}

// Link is a clickable area that opens a web address or goes to a place
// in the document (a link annotation, §12.5.6.5).
type Link struct {
	Rect model.Rect // the clickable area, in display space
	// URL is the address to open. Characters outside printable ASCII are
	// percent-encoded as UTF-8, so international addresses work.
	URL string
	// Page is the target page (1-based) of the edited document, added pages
	// included, when URL is empty. At is the point of the target page, in
	// its display space, to show at the top-left of the window.
	Page int
	At   model.Point
}

const noteIconSize = 20

// Annotation flags (§12.5.3).
const (
	flagPrint          = 1 << 2
	flagNoZoom         = 1 << 3
	flagNoRotate       = 1 << 4
	flagReadOnly       = 1 << 6
	flagLocked         = 1 << 7
	flagLockedContents = 1 << 9
)

// AddNote adds a sticky note to the page.
func (p *EditPage) AddNote(n Note) (NoteRef, error) {
	if !finite(n.At.X, n.At.Y, n.Opacity) {
		return NoteRef{}, errors.New("sarekpdf: note position or opacity is not a finite number")
	}
	if n.Opacity < 0 || n.Opacity > 1 {
		return NoteRef{}, fmt.Errorf("sarekpdf: note opacity %v out of range 0..1", n.Opacity)
	}
	if n.Icon > IconNote {
		return NoteRef{}, fmt.Errorf("sarekpdf: invalid note icon %d", n.Icon)
	}
	if n.ReplyTo.index != 0 && n.ReplyTo.page != p {
		return NoteRef{}, errors.New("sarekpdf: a reply must be on the same page as its note")
	}
	p.notes = append(p.notes, n)
	return NoteRef{page: p, index: len(p.notes)}, nil
}

// AddLink adds a link to the page.
func (p *EditPage) AddLink(l Link) error {
	r := l.Rect
	if !finite(r.X0, r.Y0, r.X1, r.Y1, l.At.X, l.At.Y) {
		return errors.New("sarekpdf: link area or target is not a finite number")
	}
	if r.X0 > r.X1 {
		r.X0, r.X1 = r.X1, r.X0
	}
	if r.Y0 > r.Y1 {
		r.Y0, r.Y1 = r.Y1, r.Y0
	}
	if r.Empty() {
		return errors.New("sarekpdf: link area is empty")
	}
	if (l.URL == "") == (l.Page == 0) {
		return errors.New("sarekpdf: a link needs either a URL or a target page")
	}
	if l.Page < 0 {
		return fmt.Errorf("sarekpdf: invalid link target page %d", l.Page)
	}
	l.Rect, l.URL = r, encodeURL(l.URL)
	p.links = append(p.links, l)
	return nil
}

func finite(vs ...float64) bool {
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e9 {
			return false
		}
	}
	return true
}

// encodeURL percent-encodes every byte outside printable ASCII, and the
// space, so an address written in any script becomes the 7-bit URI the
// URI action requires (§12.6.4.8).
func encodeURL(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7F {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// pdfDate formats t as a PDF date (§7.9.4).
func pdfDate(t time.Time) pdf.String {
	s := t.Format("D:20060102150405")
	_, off := t.Zone()
	switch {
	case off == 0:
		s += "Z"
	default:
		sign := byte('+')
		if off < 0 {
			sign, off = '-', -off
		}
		s += fmt.Sprintf("%c%02d'%02d'", sign, off/3600, off%3600/60)
	}
	return pdf.String(s)
}

// toUser returns the matrix from p's display space to its user space.
func (e *Editor) toUser(p *EditPage) content.Matrix {
	crop, rotate := [4]float64{0, 0, p.w, p.h}, 0
	if p.src >= 0 {
		pg := e.d.pages[p.src]
		crop, rotate = pg.CropBox, pg.Rotate
	}
	m, _, _ := content.PageMatrix(crop, rotate)
	return invert(m)
}

// checkLinks reports a link to a page the edited document does not have.
func (e *Editor) checkLinks() error {
	for _, p := range e.pages {
		for _, l := range p.links {
			if l.URL == "" && l.Page > len(e.pages) {
				return fmt.Errorf("sarekpdf: link on page %d goes to page %d of %d", p.num, l.Page, len(e.pages))
			}
		}
	}
	return nil
}

// newAnnotations writes the notes and links added to p and returns
// references to them for the page's /Annots. pageRefs are the edited
// document's pages, for link targets.
func (e *Editor) newAnnotations(c *copier, cw *pdf.CompactWriter, p *EditPage, pageRefs []pdf.Ref) pdf.Array {
	if len(p.notes) == 0 && len(p.links) == 0 {
		return nil
	}
	pageRef := pageRefs[p.num-1]
	toUser := e.toUser(p)
	var out pdf.Array

	noteRefs := make([]pdf.Ref, len(p.notes))
	for i := range noteRefs {
		noteRefs[i] = c.alloc()
	}
	for i, n := range p.notes {
		// The icon keeps its size and stays upright however the page is
		// zoomed or rotated (NoZoom, NoRotate); its top-left corner is the
		// fixed point.
		at := toUser.Apply(n.At.X, n.At.Y)
		x, y := at.X, at.Y
		rect := pdf.Array{pdf.Real(x), pdf.Real(y - noteIconSize), pdf.Real(x + noteIconSize), pdf.Real(y)}
		col := n.Color
		if col == (model.Color{}) {
			col = model.Color{R: 255, G: 209, B: 0}
		}
		flags := flagPrint | flagNoZoom | flagNoRotate
		if n.Locked {
			flags |= flagReadOnly | flagLocked | flagLockedContents
		}
		d := pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Text"), "Rect": rect, "P": pageRef,
			"F": pdf.Integer(flags), "C": colorArray(col), "Name": pdf.Name(iconName(n.Icon)),
			"Contents": pdf.TextStringObject(n.Contents), "Open": pdf.Boolean(n.Open),
		}
		for k, v := range map[pdf.Name]string{"T": n.Author, "Subj": n.Subject, "NM": n.Name} {
			if v != "" {
				d[k] = pdf.TextStringObject(v)
			}
		}
		if !n.Created.IsZero() {
			d["CreationDate"] = pdfDate(n.Created)
		}
		if !n.Modified.IsZero() {
			d["M"] = pdfDate(n.Modified)
		}
		if n.Opacity > 0 && n.Opacity < 1 {
			d["CA"] = pdf.Real(n.Opacity)
		}
		if n.ReplyTo.index > 0 {
			d["IRT"] = noteRefs[n.ReplyTo.index-1]
			d["RT"] = pdf.Name("R")
		}
		ap := c.alloc()
		cw.Write(ap, noteAppearance(n.Icon, col))
		d["AP"] = pdf.Dict{"N": ap}

		popup := c.alloc()
		d["Popup"] = popup
		cw.Write(noteRefs[i], d)
		cw.Write(popup, pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Popup"), "Parent": noteRefs[i], "P": pageRef,
			"Rect": pdf.Array{pdf.Real(x + noteIconSize), pdf.Real(y - 120), pdf.Real(x + noteIconSize + 220), pdf.Real(y)},
			"Open": pdf.Boolean(n.Open),
		})
		out = append(out, noteRefs[i], popup)
	}

	for _, l := range p.links {
		a := toUser.Apply(l.Rect.X0, l.Rect.Y0)
		b := toUser.Apply(l.Rect.X1, l.Rect.Y1)
		x0, y0, x1, y1 := a.X, a.Y, b.X, b.Y
		d := pdf.Dict{
			"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Link"), "P": pageRef, "F": pdf.Integer(flagPrint),
			"Rect":   pdf.Array{pdf.Real(math.Min(x0, x1)), pdf.Real(math.Min(y0, y1)), pdf.Real(math.Max(x0, x1)), pdf.Real(math.Max(y0, y1))},
			"Border": pdf.Array{pdf.Integer(0), pdf.Integer(0), pdf.Integer(0)}, // no visible frame
		}
		if l.URL != "" {
			d["A"] = pdf.Dict{"S": pdf.Name("URI"), "URI": pdf.String(l.URL)}
		} else {
			target := e.pages[l.Page-1]
			t := e.toUser(target).Apply(l.At.X, l.At.Y)
			// /XYZ shows (left, top) at the window's top-left and keeps
			// the reader's zoom (§12.3.2.2).
			d["Dest"] = pdf.Array{pageRefs[l.Page-1], pdf.Name("XYZ"), pdf.Real(t.X), pdf.Real(t.Y), nil}
		}
		ref := c.alloc()
		cw.Write(ref, d)
		out = append(out, ref)
	}
	return out
}

func iconName(i NoteIcon) string {
	if i == IconNote {
		return "Note"
	}
	return "Comment"
}

func colorArray(col model.Color) pdf.Array {
	return pdf.Array{pdf.Real(float64(col.R) / 255), pdf.Real(float64(col.G) / 255), pdf.Real(float64(col.B) / 255)}
}

// noteAppearance draws the note icon (§12.5.5: annotations carry their
// own appearance, so every reader shows the same icon).
func noteAppearance(icon NoteIcon, col model.Color) *pdf.Stream {
	const s = noteIconSize
	c := NewCanvas()
	c.SetFillColor(col)
	c.SetStrokeColor(model.Color{R: 60, G: 60, B: 60})
	c.SetLineWidth(1)
	c.SetLineJoin(RoundJoin)
	if icon == IconNote {
		c.Polygon(model.Point{X: 3, Y: 1}, model.Point{X: 13, Y: 1}, model.Point{X: 17, Y: 5},
			model.Point{X: 17, Y: 19}, model.Point{X: 3, Y: 19})
		c.FillStroke(NonZero)
		c.Polyline(model.Point{X: 13, Y: 1}, model.Point{X: 13, Y: 5}, model.Point{X: 17, Y: 5})
		c.Stroke()
		for _, y := range []float64{8, 11, 14} {
			c.MoveTo(6, y)
			c.LineTo(14, y)
		}
	} else {
		c.MoveTo(4, 1.5)
		c.LineTo(16, 1.5)
		c.Arc(16, 4.5, 3, -math.Pi/2, math.Pi/2)
		c.LineTo(19, 11.5)
		c.Arc(16, 11.5, 3, 0, math.Pi/2)
		c.LineTo(9, 14.5)
		c.LineTo(4.5, 18.5)
		c.LineTo(5.5, 14.5)
		c.LineTo(4, 14.5)
		c.Arc(4, 11.5, 3, math.Pi/2, math.Pi/2)
		c.LineTo(1, 4.5)
		c.Arc(4, 4.5, 3, math.Pi, math.Pi/2)
		c.ClosePath()
		c.FillStroke(NonZero)
		for _, y := range []float64{5.5, 8, 10.5} {
			c.MoveTo(5, y)
			c.LineTo(15, y)
		}
	}
	c.Stroke()
	o, _ := c.Overlay() // fixed drawing: cannot fail
	// The canvas draws with y downwards; the form's matrix turns that
	// into the annotation's y-up space.
	return compressed(pdf.Dict{
		"Type": pdf.Name("XObject"), "Subtype": pdf.Name("Form"),
		"BBox":   pdf.Array{pdf.Integer(0), pdf.Integer(0), pdf.Integer(s), pdf.Integer(s)},
		"Matrix": pdf.Array{pdf.Integer(1), pdf.Integer(0), pdf.Integer(0), pdf.Integer(-1), pdf.Integer(0), pdf.Integer(s)},
	}, o.Ops)
}
