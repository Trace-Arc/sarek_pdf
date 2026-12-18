package sarekpdf

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/Trace-Arc/sarek_pdf/internal/content"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// Editor builds a changed copy of a Document: annotations removed, drawing
// added on top of existing pages, new pages appended. The Document and the
// bytes it was opened from are never modified; Save writes a complete new
// file.
//
// Save writes the file compactly: only objects the new file still uses are
// kept, small objects are packed into compressed object streams, and
// uncompressed streams are compressed. The same edits of the same input
// always produce the same bytes.
//
// An Editor is not safe for concurrent use. The Document it came from stays
// safe for concurrent use while it is being edited and saved.
type Editor struct {
	d      *Document
	pages  []*EditPage
	remove func(Annotation) bool
	attach []NewAttachment
	fonts  *fontUse // during Save: the embedded fonts and their glyphs
	images *imageUse
}

// EditPage is one page of the edited document.
type EditPage struct {
	src   int // index of the source page; -1 for an added page
	num   int // 1-based page number in the edited document
	w, h  float64
	draws []Overlay
	notes []Note
	links []Link
}

// Annotation describes an existing annotation, for RemoveAnnotations.
type Annotation struct {
	Page     int    // 1-based
	Subtype  string // e.g. "Text", "FreeText", "Highlight", "Link", "Popup"
	Title    string // /T: by convention the author
	Subject  string // /Subj
	Name     string // /NM: the annotation's unique name
	Contents string
}

// StandardFont names one of the 14 fonts every PDF reader provides
// (ISO 32000-2 §9.6.2.2). They need no embedding. Text drawn with the
// text fonts uses WinAnsiEncoding (Windows-1252).
type StandardFont string

const (
	Helvetica            StandardFont = "Helvetica"
	HelveticaBold        StandardFont = "Helvetica-Bold"
	HelveticaOblique     StandardFont = "Helvetica-Oblique"
	HelveticaBoldOblique StandardFont = "Helvetica-BoldOblique"
	TimesRoman           StandardFont = "Times-Roman"
	TimesBold            StandardFont = "Times-Bold"
	TimesItalic          StandardFont = "Times-Italic"
	TimesBoldItalic      StandardFont = "Times-BoldItalic"
	Courier              StandardFont = "Courier"
	CourierBold          StandardFont = "Courier-Bold"
	CourierOblique       StandardFont = "Courier-Oblique"
	CourierBoldOblique   StandardFont = "Courier-BoldOblique"
	Symbol               StandardFont = "Symbol"
	ZapfDingbats         StandardFont = "ZapfDingbats"
)

func (f StandardFont) valid() bool {
	switch f {
	case Helvetica, HelveticaBold, HelveticaOblique, HelveticaBoldOblique,
		TimesRoman, TimesBold, TimesItalic, TimesBoldItalic,
		Courier, CourierBold, CourierOblique, CourierBoldOblique, Symbol, ZapfDingbats:
		return true
	}
	return false
}

// Opacity is a constant opacity for stroking and for filling, from 0
// (invisible) to 1 (opaque) (ISO 32000-2 §11.6.4.4).
type Opacity struct{ Stroke, Fill float64 }

// Overlay is drawing to add on top of a page, as PDF content stream
// operators (ISO 32000-2 §8 and §9).
//
// The operators work in display space: the page as a reader shows it,
// rotation and crop box applied, with the origin at the top-left corner,
// x to the right and y downwards, in points. Because y points down, text
// needs a text matrix that flips it back, for example
// "BT /F1 12 Tf 1 0 0 -1 72 100 Tm (Hello) Tj ET" draws "Hello" with its
// baseline 100pt below the top of the page.
//
// Each overlay is painted as its own form XObject (§8.10), so its
// resource names and graphics state cannot clash with or leak into the
// page's own content, and the page's content cannot disturb it.
type Overlay struct {
	Ops []byte
	// Fonts maps resource names used with Tf to standard fonts.
	Fonts map[string]StandardFont
	// Opacity maps resource names used with gs to opacities.
	Opacity map[string]Opacity

	// Embedded fonts used by text a Canvas drew, by resource name, and
	// the glyphs each needs.
	textFonts map[string]*Font
	refs      []glyphRef
	images    map[string]*Image
}

// glyphRef is a glyph code in an overlay's operators: four hex digits at
// off, standing for glyph gid of font, which shows text.
type glyphRef struct {
	off  int
	font *Font
	gid  uint16
	text string
}

// maxOverlayNesting caps the q operators added to rebalance a page whose
// content restores more graphics states than it saves; readers may limit
// the depth of the graphics state stack.
const maxOverlayNesting = 28

// Edit starts an edit of the document.
func (d *Document) Edit() *Editor {
	e := &Editor{d: d, pages: make([]*EditPage, len(d.pages))}
	for i, pg := range d.pages {
		_, w, h := content.PageMatrix(pg.CropBox, pg.Rotate)
		e.pages[i] = &EditPage{src: i, num: i + 1, w: w, h: h}
	}
	return e
}

// PageCount returns the number of pages, added pages included.
func (e *Editor) PageCount() int { return len(e.pages) }

// Page returns page n (1-based).
func (e *Editor) Page(n int) (*EditPage, error) {
	if n < 1 || n > len(e.pages) {
		return nil, fmt.Errorf("sarekpdf: page %d out of range 1..%d", n, len(e.pages))
	}
	return e.pages[n-1], nil
}

// AddPage appends an empty page of the given size in points.
func (e *Editor) AddPage(width, height float64) (*EditPage, error) {
	ok := func(v float64) bool { return v >= 3 && v <= 14400 } // ISO 32000-2 Annex C
	if !ok(width) || !ok(height) {
		return nil, fmt.Errorf("sarekpdf: invalid page size %vx%v", width, height)
	}
	p := &EditPage{src: -1, num: len(e.pages) + 1, w: width, h: height}
	e.pages = append(e.pages, p)
	return p, nil
}

// RemoveAnnotations removes every annotation for which match returns true.
// Pop-ups and replies of a removed annotation are removed with it. Form
// fields (Widget annotations) are never offered to match and are kept.
// A later call replaces an earlier one.
func (e *Editor) RemoveAnnotations(match func(Annotation) bool) { e.remove = match }

// Number returns the page's 1-based number in the edited document.
func (p *EditPage) Number() int { return p.num }

// Size returns the page's display size in points: its crop box, with
// width and height swapped when the page is rotated by 90 or 270 degrees.
func (p *EditPage) Size() (width, height float64) { return p.w, p.h }

// Draw adds o on top of the page. Overlays are painted in the order they
// are added.
func (p *EditPage) Draw(o Overlay) error {
	if len(o.Ops) == 0 {
		return errors.New("sarekpdf: empty overlay")
	}
	// Canvas output is already a private copy, and its embedded fonts and
	// images immutable, so those are shared.
	c := Overlay{Ops: append([]byte(nil), o.Ops...), textFonts: o.textFonts, refs: o.refs, images: o.images}
	for name := range o.textFonts {
		if _, clash := o.Fonts[name]; clash {
			return fmt.Errorf("sarekpdf: resource name %q used twice", name)
		}
	}
	if len(o.Fonts) > 0 {
		c.Fonts = make(map[string]StandardFont, len(o.Fonts))
		for name, f := range o.Fonts {
			if !validName(name) {
				return fmt.Errorf("sarekpdf: invalid resource name %q", name)
			}
			if !f.valid() {
				return fmt.Errorf("sarekpdf: %q is not a standard font", f)
			}
			c.Fonts[name] = f
		}
	}
	if len(o.Opacity) > 0 {
		c.Opacity = make(map[string]Opacity, len(o.Opacity))
		for name, op := range o.Opacity {
			if !validName(name) {
				return fmt.Errorf("sarekpdf: invalid resource name %q", name)
			}
			if !(op.Stroke >= 0 && op.Stroke <= 1 && op.Fill >= 0 && op.Fill <= 1) {
				return fmt.Errorf("sarekpdf: opacity %v out of range 0..1", op)
			}
			c.Opacity[name] = op
		}
	}
	p.draws = append(p.draws, c)
	return nil
}

// validName reports whether s can be written as a PDF name without
// escapes, so the operators can refer to it as typed.
func validName(s string) bool {
	if s == "" || len(s) > 127 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7E || !pdf.IsRegular(s[i]) || s[i] == '#' {
			return false
		}
	}
	return true
}

// Save writes the edited document to w. The output is not encrypted
// unless WithEncryption is given, whether or not the source was.
func (e *Editor) Save(ctx context.Context, w io.Writer, opts ...SaveOption) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var cfg saveConfig
	for _, o := range opts {
		o(&cfg)
	}
	var enc *pdf.Encryptor
	if cfg.enc != nil {
		var err error
		if enc, err = cfg.enc.encryptor(); err != nil {
			return err
		}
	}
	r := e.d.r
	c := &copier{r: r, mapping: map[pdf.Ref]pdf.Ref{}, pages: map[pdf.Ref]pdf.Ref{}, next: 1,
		drop: e.removedAnnotations(), deflate: true}
	version := "1.7"
	if r.Version > version {
		version = r.Version
	}
	cw := pdf.NewCompactWriter(w, version, c.alloc)
	if enc != nil {
		cw.Encrypt(enc)
	}
	catalog, root := c.alloc(), c.alloc()

	if err := e.checkLinks(); err != nil {
		return err
	}
	refs := make([]pdf.Ref, len(e.pages))
	for i, p := range e.pages {
		refs[i] = c.alloc()
		if p.src >= 0 {
			if pr := e.d.pages[p.src].Ref; pr != (pdf.Ref{}) {
				c.pages[pr] = refs[i]
			}
		}
	}
	// Every embedded font is written once, with the glyphs of all pages.
	e.fonts, e.images = &fontUse{}, &imageUse{}
	defer func() { e.fonts, e.images = nil, nil }()
	for _, p := range e.pages {
		for _, o := range p.draws {
			for _, r := range o.refs {
				e.fonts.add(r.font, r.gid, r.text, c.alloc)
			}
		}
	}
	e.fonts.assign()
	for i, p := range e.pages {
		if i&63 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		var pd pdf.Dict
		if p.src >= 0 {
			pd = e.sourcePage(c, cw, p)
		} else {
			pd = e.addedPage(c, cw, p)
		}
		if added := e.newAnnotations(c, cw, p, refs); len(added) > 0 {
			annots, _ := pd["Annots"].(pdf.Array)
			pd["Annots"] = append(annots, added...)
		}
		pd["Parent"] = root
		cw.Write(refs[i], pd)
	}
	if err := e.fonts.writeFonts(c, cw); err != nil {
		return err
	}

	cat := pdf.Dict{"Type": pdf.Name("Catalog"), "Pages": root}
	src := r.Catalog()
	for _, k := range sortedKeys(src) {
		switch k {
		case "Type", "Pages", "Perms": // Perms guards signatures, which a rewrite invalidates
			continue
		}
		if v := c.copy(src[k]); v != nil {
			cat[k] = v
		}
	}
	e.writeAttachments(c, cw, cat)
	if enc != nil && version < "2.0" {
		declareAES256(r, cat)
	}
	cw.Write(catalog, cat)
	trailer := pdf.Dict{"Root": catalog}
	if info := r.Info(); info != nil {
		ref := c.alloc()
		cw.Write(ref, c.copy(info))
		trailer["Info"] = ref
	}
	for i := 0; i < len(c.queue); i++ {
		if i&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		old := c.queue[i]
		o, err := r.Object(old)
		if err != nil {
			o = nil
		}
		cw.Write(c.mapping[old], c.copy(o))
	}
	kids := make(pdf.Array, len(refs))
	for i, ref := range refs {
		kids[i] = ref
	}
	cw.Write(root, pdf.Dict{"Type": pdf.Name("Pages"), "Kids": kids, "Count": pdf.Integer(len(kids))})
	// The first part of the file identifier is permanent; the second
	// identifies this version of the file (ISO 32000-2 §14.4).
	if id := r.Array(r.Trailer["ID"]); len(id) == 2 {
		if first, ok := r.Resolve(id[0]).(pdf.String); ok {
			trailer["ID"] = pdf.Array{first, pdf.String(cw.Sum())}
		}
	}
	return cw.Finish(trailer)
}

// declareAES256 declares, in a PDF 1.7 file's extensions dictionary
// (ISO 32000-2 §7.12), the extension level that introduced AES-256 with
// revision 6, so 1.7 readers recognise the security handler.
func declareAES256(r *pdf.Reader, cat pdf.Dict) {
	ext, _ := cat["Extensions"].(pdf.Dict)
	if ext == nil {
		ext = pdf.Dict{}
	}
	if adbe := r.Dict(ext["ADBE"]); adbe != nil && r.Int(adbe["ExtensionLevel"], 0) >= 8 {
		return
	}
	ext["ADBE"] = pdf.Dict{"BaseVersion": pdf.Name("1.7"), "ExtensionLevel": pdf.Integer(8)}
	cat["Extensions"] = ext
}

// removedAnnotations returns the annotations RemoveAnnotations selects,
// with the pop-ups and replies that belong to them.
func (e *Editor) removedAnnotations() map[pdf.Ref]bool {
	drop := map[pdf.Ref]bool{}
	if e.remove == nil {
		return drop
	}
	r := e.d.r
	type annot struct {
		ref pdf.Ref
		d   pdf.Dict
	}
	var all []annot
	for _, p := range e.pages {
		if p.src < 0 {
			continue
		}
		for _, a := range r.Array(e.d.pages[p.src].Dict["Annots"]) {
			ref, ok := a.(pdf.Ref)
			if !ok {
				continue
			}
			d := r.Dict(ref)
			if d == nil {
				continue
			}
			all = append(all, annot{ref, d})
			if r.Name(d["Subtype"]) != "Widget" && e.remove(annotationInfo(r, d, p.num)) {
				drop[ref] = true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, a := range all {
			if drop[a.ref] {
				continue
			}
			for _, k := range []pdf.Name{"Parent", "IRT"} {
				if pr, ok := a.d[k].(pdf.Ref); ok && drop[pr] && r.Name(a.d["Subtype"]) != "Widget" {
					drop[a.ref], changed = true, true
					break
				}
			}
		}
	}
	return drop
}

func annotationInfo(r *pdf.Reader, d pdf.Dict, page int) Annotation {
	text := func(k pdf.Name) string { return pdf.TextString(r.Resolve(d[k])) }
	return Annotation{Page: page, Subtype: string(r.Name(d["Subtype"])), Title: text("T"),
		Subject: text("Subj"), Name: text("NM"), Contents: text("Contents")}
}

// sourcePage builds the dictionary of an existing page.
func (e *Editor) sourcePage(c *copier, cw *pdf.CompactWriter, p *EditPage) pdf.Dict {
	r := e.d.r
	pg := e.d.pages[p.src]
	pd := pdf.Dict{}
	for _, k := range sortedKeys(pg.Dict) {
		switch k {
		case "Parent", "Annots", "Resources", "Contents", "MediaBox", "CropBox", "Rotate":
			continue
		}
		if v := c.copy(pg.Dict[k]); v != nil {
			pd[k] = v
		}
	}
	pd["Type"] = pdf.Name("Page")
	pd["MediaBox"] = boxArray(pg.MediaBox)
	if pg.CropBox != pg.MediaBox {
		pd["CropBox"] = boxArray(pg.CropBox)
	}
	if pg.Rotate != 0 {
		pd["Rotate"] = pdf.Integer(pg.Rotate)
	}

	// Resources may be inherited from the page tree, which is rebuilt flat,
	// so they are always set on the page itself.
	resObj, hasRes := pg.Dict["Resources"]
	if !hasRes && pg.Resources != nil {
		resObj = pdf.Dict(pg.Resources)
	}
	if len(p.draws) == 0 {
		if resObj != nil {
			pd["Resources"] = c.copy(resObj)
		}
		if v, ok := pg.Dict["Contents"]; ok {
			if cv := c.copy(v); cv != nil {
				pd["Contents"] = cv
			}
		}
	} else {
		pd["Resources"], pd["Contents"] = e.overlaidPage(c, cw, p, r.Dict(resObj))
	}

	var annots pdf.Array
	for _, a := range r.Array(pg.Dict["Annots"]) {
		if ref, ok := a.(pdf.Ref); ok && c.drop[ref] {
			continue
		}
		if d, ok := a.(pdf.Dict); ok && e.remove != nil && r.Name(d["Subtype"]) != "Widget" &&
			e.remove(annotationInfo(r, d, p.num)) {
			continue
		}
		if na := c.copy(a); na != nil {
			annots = append(annots, na)
		}
	}
	if len(annots) > 0 {
		pd["Annots"] = annots
	}
	return pd
}

// overlaidPage returns the resources and contents of an existing page
// with its overlays painted on top.
//
// The page's own content is enclosed in q ... Q, so whatever graphics
// state it leaves behind (a changed matrix, a clipping path, a colour) is
// undone before the overlays are painted. Content that leaves states
// saved, or restores more than it saved, is measured and balanced.
func (e *Editor) overlaidPage(c *copier, cw *pdf.CompactWriter, p *EditPage, res pdf.Dict) (pdf.Object, pdf.Object) {
	r := e.d.r
	pg := e.d.pages[p.src]
	var end, low int
	if data, err := r.Contents(pg); err == nil {
		end, low = content.SaveBalance(data)
	}
	open := min(1-low, maxOverlayNesting)

	newRes := pdf.Dict{}
	for _, k := range sortedKeys(res) {
		if k == "XObject" {
			continue
		}
		if v := c.copy(res[k]); v != nil {
			newRes[k] = v
		}
	}
	xo := pdf.Dict{}
	old := r.Dict(res["XObject"])
	for _, k := range sortedKeys(old) {
		if v := c.copy(old[k]); v != nil {
			xo[k] = v
		}
	}

	m, _, _ := content.PageMatrix(pg.CropBox, pg.Rotate)
	tail := []byte(strings.Repeat("Q ", max(open+end, 0)) + "\n")
	tail = e.paintOverlays(c, cw, p, invert(m), xo, tail)
	newRes["XObject"] = xo

	contents := pdf.Array{e.stream(c, cw, []byte(strings.Repeat("q ", open)+"\n"))}
	switch v := r.Resolve(pg.Dict["Contents"]).(type) {
	case *pdf.Stream:
		if cv := c.copy(pg.Dict["Contents"]); cv != nil {
			contents = append(contents, cv)
		}
	case pdf.Array:
		for _, s := range v {
			if cv := c.copy(s); cv != nil {
				contents = append(contents, cv)
			}
		}
	}
	contents = append(contents, e.stream(c, cw, tail))
	return newRes, contents
}

// addedPage builds the dictionary of a page added with AddPage.
func (e *Editor) addedPage(c *copier, cw *pdf.CompactWriter, p *EditPage) pdf.Dict {
	pd := pdf.Dict{"Type": pdf.Name("Page"), "MediaBox": boxArray([4]float64{0, 0, p.w, p.h})}
	res := pdf.Dict{}
	if len(p.draws) > 0 {
		xo := pdf.Dict{}
		m, _, _ := content.PageMatrix([4]float64{0, 0, p.w, p.h}, 0)
		ops := e.paintOverlays(c, cw, p, invert(m), xo, nil)
		res["XObject"] = xo
		pd["Contents"] = e.stream(c, cw, ops)
	}
	pd["Resources"] = res
	return pd
}

// paintOverlays writes each overlay of p as a form XObject, registers it
// in xo under a name the page does not use yet, and appends the operators
// that paint it in display space to ops.
func (e *Editor) paintOverlays(c *copier, cw *pdf.CompactWriter, p *EditPage, toUser content.Matrix,
	xo pdf.Dict, ops []byte) []byte {
	cm := matrixOps(toUser)
	n := 1
	for _, o := range p.draws {
		var name pdf.Name
		for {
			name = pdf.Name("SkOv" + strconv.Itoa(n))
			n++
			if _, taken := xo[name]; !taken {
				break
			}
		}
		ref := c.alloc()
		xobjects := pdf.Dict{}
		for _, name := range sortedImageNames(o.images) { // in order: object numbers are reproducible
			xobjects[pdf.Name(name)] = e.images.ref(o.images[name], c, cw)
		}
		cw.Write(ref, formXObject(o, p.w, p.h, e.fonts, xobjects))
		xo[name] = ref
		ops = append(ops, "q "...)
		ops = append(ops, cm...)
		ops = append(ops, " cm /"...)
		ops = append(ops, name...)
		ops = append(ops, " Do Q\n"...)
	}
	return ops
}

func formXObject(o Overlay, w, h float64, used *fontUse, xobjects pdf.Dict) *pdf.Stream {
	ops := o.Ops
	if len(o.refs) > 0 { // glyph indices become the document's character IDs
		const hex = "0123456789ABCDEF"
		ops = append([]byte(nil), ops...)
		for _, r := range o.refs {
			cid := used.cid(r.font, r.gid, r.text)
			copy(ops[r.off:], []byte{hex[cid>>12], hex[cid>>8&15], hex[cid>>4&15], hex[cid&15]})
		}
	}
	res := pdf.Dict{}
	if len(o.Fonts) > 0 || len(o.textFonts) > 0 {
		fonts := pdf.Dict{}
		for name, f := range o.textFonts {
			fonts[pdf.Name(name)] = used.refs[f]
		}
		for name, f := range o.Fonts {
			fd := pdf.Dict{"Type": pdf.Name("Font"), "Subtype": pdf.Name("Type1"), "BaseFont": pdf.Name(f)}
			if f != Symbol && f != ZapfDingbats {
				fd["Encoding"] = pdf.Name("WinAnsiEncoding")
			}
			fonts[pdf.Name(name)] = fd
		}
		res["Font"] = fonts
	}
	if len(o.Opacity) > 0 {
		gs := pdf.Dict{}
		for name, op := range o.Opacity {
			gs[pdf.Name(name)] = pdf.Dict{"Type": pdf.Name("ExtGState"),
				"CA": pdf.Real(op.Stroke), "ca": pdf.Real(op.Fill)}
		}
		res["ExtGState"] = gs
	}
	if len(xobjects) > 0 {
		res["XObject"] = xobjects
	}
	d := pdf.Dict{"Type": pdf.Name("XObject"), "Subtype": pdf.Name("Form"),
		"BBox": pdf.Array{pdf.Integer(0), pdf.Integer(0), pdf.Real(w), pdf.Real(h)}, "Resources": res}
	return compressed(d, ops)
}

// stream writes a content stream and returns its reference.
func (e *Editor) stream(c *copier, cw *pdf.CompactWriter, data []byte) pdf.Ref {
	ref := c.alloc()
	cw.Write(ref, compressed(pdf.Dict{}, data))
	return ref
}

// compressed returns a stream of data, compressed unless it is too short
// for compression to pay off.
func compressed(d pdf.Dict, data []byte) *pdf.Stream {
	if len(data) < 128 {
		return &pdf.Stream{Dict: d, Raw: data}
	}
	d["Filter"] = pdf.Name("FlateDecode")
	return &pdf.Stream{Dict: d, Raw: pdf.Deflate(data)}
}

func matrixOps(m content.Matrix) []byte {
	var b []byte
	for i, v := range m {
		if i > 0 {
			b = append(b, ' ')
		}
		b = appendNum(b, v)
	}
	return b
}

// appendNum writes v rounded to six decimals, trailing zeros dropped, no
// exponent. Drawing writes one number per coordinate, so this works in
// integers instead of general float formatting.
func appendNum(b []byte, v float64) []byte {
	n := math.Round(v * 1e6)
	if math.Abs(n) >= 1<<53 { // beyond exact integers; callers limit inputs well below this
		return strconv.AppendFloat(b, n/1e6, 'f', -1, 64)
	}
	i := int64(n)
	if i < 0 {
		b = append(b, '-')
		i = -i
	}
	b = strconv.AppendInt(b, i/1e6, 10)
	frac := i % 1e6
	if frac == 0 {
		return b
	}
	var d [7]byte
	d[0] = '.'
	for k := 6; k >= 1; k-- {
		d[k] = '0' + byte(frac%10)
		frac /= 10
	}
	end := 7
	for d[end-1] == '0' {
		end--
	}
	return append(b, d[:end]...)
}

func sortedKeys(d pdf.Dict) []pdf.Name {
	keys := make([]pdf.Name, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}
