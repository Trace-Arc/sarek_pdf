package sarekpdf

import (
	"sort"
	"strconv"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/typeset"
)

// Tags describes a tagged PDF (ISO 32000-2 §14.8): one whose logical
// structure (headings, paragraphs, lists, tables, figures with their
// alternative text) is recorded for assistive technology, reflow and
// reuse.
type Tags struct {
	// Title is the document's title, shown by readers in place of the
	// file name.
	Title string
	// Lang is the document's language, as a BCP 47 tag such as "en".
	Lang string
}

// WithTags writes a tagged PDF: every element of the flow becomes a
// structure element by its Style.Role or its kind, its text and images
// are marked as its content, and backgrounds, borders and what
// PageLayout.Decorate draws are marked as page furniture. It applies to
// WriteFlow.
func WithTags(t Tags) SaveOption {
	return func(c *saveConfig) { c.tags = &t }
}

// structElem is a structure element being built.
type structElem struct {
	typ    string
	ref    pdf.Ref
	parent *structElem
	kids   []structKid
	page   int // the page of its first marked content, -1 for none
	attrs  pdf.Object
	alt    string
	lang   string
	// header marks an element of a table's header row, which is drawn
	// again on every page the table continues on.
	header bool
}

// structKid is a child of an element: an element or a sequence of its
// marked content, in the order of the flow's nodes (key), then of
// painting (seq).
type structKid struct {
	key  typeset.NodeID
	seq  int
	elem *structElem
	page int
	mcid int
}

// tagger builds the structure tree as pages are written.
type tagger struct {
	f     *Flow
	alloc func() pdf.Ref
	byID  map[typeset.NodeID]Node
	elems map[Node]*structElem
	all   []*structElem
	seq   int
	// The pages written; the page being painted (an index in pages), the
	// element of each of its marked-content identifiers, the open
	// sequence.
	pages   []pdf.Ref
	page    int
	mcids   []*structElem
	open    *structElem
	openKey typeset.NodeID
}

func newTagger(f *Flow, alloc func() pdf.Ref) *tagger {
	t := &tagger{f: f, alloc: alloc, byID: map[typeset.NodeID]Node{}, elems: map[Node]*structElem{}, page: -1}
	for i, n := range f.nodes {
		t.byID[n.id] = Node(i)
	}
	return t
}

// elem returns the structure element of flow node n, made on first use:
// nil when n is an artifact. An element that is not tagged of its own
// stands for its parent.
func (t *tagger) elem(n Node) *structElem {
	if e, ok := t.elems[n]; ok {
		return e
	}
	fn := t.f.nodes[n]
	var e *structElem
	typ := ""
	switch {
	case n == 0:
		typ = "Document"
	case fn.role == RoleArtifact:
	case fn.role != RoleAuto:
		typ = roleTypes[fn.role]
	case fn.image:
		typ = "Figure"
	case fn.kind == kindTable:
		typ = "Table"
	case fn.kind == kindRow:
		typ = "TR"
	case fn.kind == kindCell:
		typ = "TD"
		if t.f.nodes[fn.parent].header {
			typ = "TH"
		}
	case fn.kind == kindBlock && fn.blocks:
		typ = "Div"
	case fn.kind == kindBlock:
		typ = "P"
	}
	switch {
	case n != 0 && fn.role == RoleArtifact:
		e = nil
	case typ == "":
		e = t.elem(fn.parent) // a span: its text is its block's
	default:
		var parent *structElem
		if n != 0 {
			if parent = t.elem(fn.parent); parent == nil {
				t.elems[n] = nil // inside an artifact
				return nil
			}
		}
		e = &structElem{typ: typ, ref: t.alloc(), parent: parent, alt: fn.alt, lang: fn.lang, page: -1,
			header: fn.kind == kindRow && fn.header || parent != nil && parent.header}
		if typ == "TH" {
			e.attrs = pdf.Dict{"O": pdf.Name("Table"), "Scope": pdf.Name("Column")}
		}
		if parent != nil {
			parent.kids = append(parent.kids, structKid{key: fn.id, elem: e})
		}
		t.all = append(t.all, e)
	}
	t.elems[n] = e
	return e
}

// startPage begins tagging the next page.
func (t *tagger) startPage() {
	t.page++
	t.mcids, t.open = t.mcids[:0], nil
}

// mark ends the open sequence, if it is not for the content of flow node
// n from key, and opens one: n's marked content (key orders it among the
// element's children), or page furniture when n is an artifact.
func (t *tagger) mark(c *Canvas, n Node, key typeset.NodeID) {
	e := t.elem(n)
	if e != nil && e.header && e.page >= 0 && e.page != t.page {
		e = nil // a header row repeated on a later page is page furniture
	}
	if e != nil && e == t.open && key == t.openKey {
		return
	}
	t.end(c)
	if e == nil {
		c.ops = append(c.ops, "/Artifact BMC\n"...)
		t.open = nil
		t.openKey = -1
		c.marked = true
		return
	}
	mcid := len(t.mcids)
	t.mcids = append(t.mcids, e)
	if e.page < 0 {
		e.page = t.page
	}
	t.seq++
	e.kids = append(e.kids, structKid{key: key, seq: t.seq, page: t.page, mcid: mcid})
	c.ops = append(c.ops, '/')
	c.ops = append(c.ops, e.typ...)
	c.ops = append(c.ops, " <</MCID "...)
	c.ops = strconv.AppendInt(c.ops, int64(mcid), 10)
	c.ops = append(c.ops, ">> BDC\n"...)
	t.open, t.openKey, c.marked = e, key, true
}

// artifact opens a sequence of page furniture.
func (t *tagger) artifact(c *Canvas) {
	if c.marked && t.open == nil {
		return
	}
	t.end(c)
	c.ops = append(c.ops, "/Artifact BMC\n"...)
	t.open, c.marked = nil, true
}

// end closes the open sequence.
func (t *tagger) end(c *Canvas) {
	if c.marked {
		c.ops = append(c.ops, "EMC\n"...)
		c.marked = false
	}
	t.open = nil
}

// owner is the flow node a text fragment's text belongs to.
func (t *tagger) owner(text typeset.NodeID) Node {
	if n, ok := t.byID[t.f.t.Parent(text)]; ok {
		return n
	}
	return 0
}

// parentArray returns the page's parent tree entry: the element of each
// marked-content identifier.
func (t *tagger) parentArray() pdf.Array {
	a := make(pdf.Array, len(t.mcids))
	for i, e := range t.mcids {
		a[i] = e.ref
	}
	return a
}

// write writes the structure elements and returns the structure tree
// root, given the parent tree's entries.
func (t *tagger) write(cw *pdf.CompactWriter, parents []pdf.Ref) pdf.Ref {
	doc := t.elem(0)
	for _, e := range t.all {
		sort.SliceStable(e.kids, func(i, j int) bool {
			a, b := e.kids[i], e.kids[j]
			if a.key != b.key {
				return a.key < b.key
			}
			return a.seq < b.seq
		})
	}
	root := t.alloc()
	for _, e := range t.all {
		d := pdf.Dict{"Type": pdf.Name("StructElem"), "S": pdf.Name(e.typ), "P": root}
		if e.parent != nil {
			d["P"] = e.parent.ref
		}
		if e.page >= 0 {
			d["Pg"] = t.pages[e.page]
		}
		k := pdf.Array{}
		for _, kid := range e.kids {
			switch {
			case kid.elem != nil:
				k = append(k, kid.elem.ref)
			case kid.page == e.page:
				k = append(k, pdf.Integer(kid.mcid))
			default:
				k = append(k, pdf.Dict{"Type": pdf.Name("MCR"), "Pg": t.pages[kid.page], "MCID": pdf.Integer(kid.mcid)})
			}
		}
		d["K"] = k
		if e.alt != "" {
			d["Alt"] = pdf.TextStringObject(e.alt)
		}
		if e.lang != "" {
			d["Lang"] = pdf.TextStringObject(e.lang)
		}
		if e.attrs != nil {
			d["A"] = e.attrs
		}
		cw.Write(e.ref, d)
	}
	nums := pdf.Array{}
	for i, p := range parents {
		nums = append(nums, pdf.Integer(i), p)
	}
	cw.Write(root, pdf.Dict{"Type": pdf.Name("StructTreeRoot"), "K": doc.ref,
		"ParentTree": pdf.Dict{"Nums": nums}, "ParentTreeNextKey": pdf.Integer(len(parents))})
	return root
}
