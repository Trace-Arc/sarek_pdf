package typeset

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// NodeID identifies a node in a Tree.
type NodeID int32

// NoNode is returned by the builder methods after an error.
const NoNode NodeID = -1

type nodeKind uint8

const (
	elementNode nodeKind = iota
	textNode
)

// node is one element or text run. Nodes live in one slice and refer to
// each other by index: no per-node allocation, compact in memory and
// cheap for the garbage collector to scan.
type node struct {
	parent, first, last, next NodeID
	style                     StyleID // a text node has its parent's style
	off, n                    uint32  // text span in Tree.text
	// aux is, for a table, its index in Tree.tables; for a row, the
	// number of columns its cells span so far.
	aux     int32
	depth   uint16
	kind    nodeKind
	tracked bool // its boxes are reported in Page.Rects
}

// Limits bound the size of a Tree, so hostile input cannot exhaust
// memory or the stack. Zero fields take the defaults.
type Limits struct {
	MaxNodes int // default 4,000,000
	MaxDepth int // default 512
	MaxText  int // bytes of text; default 512 MiB
}

func (l Limits) withDefaults() Limits {
	if l.MaxNodes <= 0 {
		l.MaxNodes = 4_000_000
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = 512
	}
	if l.MaxDepth > 1<<15 {
		l.MaxDepth = 1 << 15
	}
	if l.MaxText <= 0 || l.MaxText > math32 {
		l.MaxText = 512 << 20
	}
	return l
}

const math32 = 1<<32 - 1

// ErrLimit is wrapped by errors from exceeding a Limits value.
var ErrLimit = errors.New("typeset: limit exceeded")

// Tree is the styled content to lay out. Build it with Element and Text,
// then pass it to Layout. Builder errors are sticky: after the first
// error the builder methods do nothing and return NoNode, and Err (and
// Layout) report the error. This keeps building code free of error
// checks on every call.
//
// A Tree must not be modified while it is being laid out; any number of
// layouts may run on it at once.
type Tree struct {
	nodes  []node
	text   []byte
	styles styleTable
	faces  []Face
	tables []tableInfo
	images []imageInfo
	lim    Limits
	err    error
}

// Column is the width of a table column: Width points, or Width percent
// of the table's content width if Percent is set. A zero Width sizes the
// column to its content.
type Column struct {
	Width   float32
	Percent bool
}

// imageInfo is the content of a Replaced element: its natural size in
// points and the caller's reference to the image.
type imageInfo struct {
	w, h float32
	ref  int
}

type tableInfo struct {
	cols []Column
	body bool // a body row was added: header rows must come first
}

// NewTree creates a Tree whose root element has the given style. The
// root is always laid out as a block. faces are the fonts styles refer
// to by index; more can be added with AddFace.
func NewTree(root Style, faces []Face, lim Limits) *Tree {
	t := &Tree{
		lim:    lim.withDefaults(),
		styles: styleTable{index: make(map[Style]StyleID)},
	}
	for _, f := range faces {
		t.AddFace(f)
	}
	if t.err != nil {
		return t
	}
	root.Display = Block
	if err := root.validate(len(t.faces)); err != nil {
		t.err = err
		return t
	}
	t.nodes = append(t.nodes, node{parent: NoNode, first: NoNode, last: NoNode, next: NoNode,
		style: t.styles.intern(root)})
	return t
}

// Root returns the root element.
func (t *Tree) Root() NodeID { return 0 }

// Err returns the first builder error.
func (t *Tree) Err() error { return t.err }

// Style returns a stored style.
func (t *Tree) Style(id StyleID) Style { return t.styles.list[id] }

// Face returns a face by ID.
func (t *Tree) Face(id FaceID) Face { return t.faces[id] }

// Track asks for element id's boxes on every page to be reported in
// Page.Rects, whether or not it paints anything.
func (t *Tree) Track(id NodeID) {
	if t.err == nil && id >= 0 && int(id) < len(t.nodes) && t.nodes[id].kind == elementNode {
		t.nodes[id].tracked = true
	}
}

// Tracked reports whether Track was called for id.
func (t *Tree) Tracked(id NodeID) bool {
	return id >= 0 && int(id) < len(t.nodes) && t.nodes[id].tracked
}

// AddFace adds a face and returns its ID.
func (t *Tree) AddFace(f Face) FaceID {
	switch {
	case t.err != nil:
		return 0
	case f == nil:
		t.err = fmt.Errorf("typeset: face %d is nil", len(t.faces))
		return 0
	case len(t.faces) > math16:
		t.err = fmt.Errorf("%w: more than %d faces", ErrLimit, math16+1)
		return 0
	case !f.Metrics().valid():
		t.err = fmt.Errorf("typeset: face %d: invalid metrics %+v", len(t.faces), f.Metrics())
		return 0
	}
	t.faces = append(t.faces, f)
	return FaceID(len(t.faces) - 1)
}

const math16 = 1<<16 - 1

// Element appends a child element with style s to parent. Tables are
// added with Table; rows go in tables, cells in rows, and header rows
// before the other rows of their table.
func (t *Tree) Element(parent NodeID, s Style) NodeID {
	if !t.canAdd(parent) {
		return NoNode
	}
	if err := s.validate(len(t.faces)); err != nil {
		t.err = err
		return NoNode
	}
	if s.Display == Table || s.Display == Replaced {
		t.err = errors.New("typeset: tables and images are added with Tree.Table and Tree.Image")
		return NoNode
	}
	if err := t.checkPlacement(parent, &s); err != nil {
		t.err = err
		return NoNode
	}
	return t.add(parent, node{kind: elementNode, style: t.styles.intern(s)})
}

// Table appends a table with style s and the given columns to parent.
func (t *Tree) Table(parent NodeID, s Style, cols []Column) NodeID {
	if !t.canAdd(parent) {
		return NoNode
	}
	s.Display = Table
	if err := s.validate(len(t.faces)); err != nil {
		t.err = err
		return NoNode
	}
	if err := t.checkPlacement(parent, &s); err != nil {
		t.err = err
		return NoNode
	}
	if len(cols) == 0 || len(cols) > 1000 {
		t.err = fmt.Errorf("typeset: a table needs 1 to 1000 columns, not %d", len(cols))
		return NoNode
	}
	for _, c := range cols {
		if !finite(c.Width) || c.Width < 0 || (c.Percent && c.Width > 100) {
			t.err = fmt.Errorf("typeset: invalid column width %+v", c)
			return NoNode
		}
	}
	t.tables = append(t.tables, tableInfo{cols: append([]Column(nil), cols...)})
	return t.add(parent, node{kind: elementNode, style: t.styles.intern(s), aux: int32(len(t.tables) - 1)})
}

// Image appends an image to parent: a block of style s whose content is
// an image w by h points (its natural size), shrunk if needed to fit its
// container's width and the page's content height, keeping its
// proportions. ref identifies the image for the caller; it is reported
// in Page.Images.
func (t *Tree) Image(parent NodeID, s Style, w, h float32, ref int) NodeID {
	if !t.canAdd(parent) {
		return NoNode
	}
	s.Display = Replaced
	if err := s.validate(len(t.faces)); err != nil {
		t.err = err
		return NoNode
	}
	if !finite(w) || !finite(h) || w <= 0 || h <= 0 {
		t.err = fmt.Errorf("typeset: invalid image size %vx%v", w, h)
		return NoNode
	}
	if err := t.checkPlacement(parent, &s); err != nil {
		t.err = err
		return NoNode
	}
	t.images = append(t.images, imageInfo{w: w, h: h, ref: ref})
	return t.add(parent, node{kind: elementNode, style: t.styles.intern(s), aux: int32(len(t.images) - 1)})
}

// checkPlacement enforces the table structure: tables in block
// containers, rows in tables, cells in rows, within the column count.
func (t *Tree) checkPlacement(parent NodeID, s *Style) error {
	pn := &t.nodes[parent]
	pd := t.styles.list[pn.style].Display
	if pd == Replaced {
		return errors.New("typeset: an image has no children")
	}
	switch s.Display {
	case Table, Replaced:
		if pd != Block && pd != TableCell {
			return errors.New("typeset: tables and images must be placed in a block or a cell")
		}
	case TableRow, TableHeader:
		if pd != Table {
			return errors.New("typeset: a row must be placed in a table")
		}
		ti := &t.tables[pn.aux]
		if s.Display == TableHeader && ti.body {
			return errors.New("typeset: header rows must come before the other rows of a table")
		}
		ti.body = ti.body || s.Display == TableRow
	case TableCell:
		if pd != TableRow && pd != TableHeader {
			return errors.New("typeset: a cell must be placed in a row")
		}
		cols := len(t.tables[t.nodes[pn.parent].aux].cols)
		if int(pn.aux)+s.colSpan() > cols {
			return fmt.Errorf("typeset: a row's cells span more than its table's %d columns", cols)
		}
		pn.aux += int32(s.colSpan())
	default:
		switch pd {
		case Table, TableRow, TableHeader:
			return errors.New("typeset: only rows go in a table and only cells in a row")
		}
	}
	return nil
}

// Text appends text to parent. The text takes parent's style. Invalid
// UTF-8 is replaced with U+FFFD.
func (t *Tree) Text(parent NodeID, s string) NodeID {
	if !t.canAdd(parent) || len(s) == 0 {
		return NoNode
	}
	switch t.styles.list[t.nodes[parent].style].Display {
	case Table, TableRow, TableHeader, Replaced:
		t.err = errors.New("typeset: text must not be placed in a table, row or image")
		return NoNode
	}
	if len(t.text)+len(s) > t.lim.MaxText {
		t.err = fmt.Errorf("%w: more than %d bytes of text", ErrLimit, t.lim.MaxText)
		return NoNode
	}
	off := len(t.text)
	if utf8.ValidString(s) {
		t.text = append(t.text, s...)
	} else {
		for _, r := range s { // ranging over a string yields U+FFFD for bad bytes
			t.text = utf8.AppendRune(t.text, r)
		}
	}
	return t.add(parent, node{kind: textNode, style: t.nodes[parent].style,
		off: uint32(off), n: uint32(len(t.text) - off)})
}

func (t *Tree) canAdd(parent NodeID) bool {
	if t.err != nil {
		return false
	}
	if parent < 0 || int(parent) >= len(t.nodes) || t.nodes[parent].kind != elementNode {
		t.err = fmt.Errorf("typeset: invalid parent node %d", parent)
		return false
	}
	if len(t.nodes) >= t.lim.MaxNodes {
		t.err = fmt.Errorf("%w: more than %d nodes", ErrLimit, t.lim.MaxNodes)
		return false
	}
	if int(t.nodes[parent].depth)+1 > t.lim.MaxDepth {
		t.err = fmt.Errorf("%w: nesting deeper than %d", ErrLimit, t.lim.MaxDepth)
		return false
	}
	return true
}

func (t *Tree) add(parent NodeID, n node) NodeID {
	id := NodeID(len(t.nodes))
	n.parent, n.first, n.last, n.next = parent, NoNode, NoNode, NoNode
	n.depth = t.nodes[parent].depth + 1
	t.nodes = append(t.nodes, n)
	p := &t.nodes[parent]
	if p.last == NoNode {
		p.first = id
	} else {
		t.nodes[p.last].next = id
	}
	p.last = id
	return id
}

func (t *Tree) display(id NodeID) Display {
	n := &t.nodes[id]
	if n.kind == textNode {
		return Inline
	}
	return t.styles.list[n.style].Display
}

// blockLevel reports whether a display value starts a block box.
func blockLevel(d Display) bool { return d == Block || d == Table || d == Replaced }

// Parent returns the element a node belongs to, NoNode for the root.
func (t *Tree) Parent(id NodeID) NodeID {
	if id <= 0 || int(id) >= len(t.nodes) {
		return NoNode
	}
	return t.nodes[id].parent
}
