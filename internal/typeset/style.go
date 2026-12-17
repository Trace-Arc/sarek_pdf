// Package typeset lays out a tree of styled content into pages.
//
// The input is a Tree: elements carrying computed styles, and text. The
// output is a stream of Pages, each a flat list of positioned text
// Fragments. Typeset knows nothing about HTML, CSS syntax or PDF: an HTML
// front end builds the Tree, and a PDF back end paints the Fragments.
//
// Pages are produced one at a time and handed to a callback as soon as
// they are full, so memory use is bounded by one page plus the tree,
// whatever the length of the document. Page breaks are decided while
// laying out (CSS Fragmentation Level 3), not by cutting a finished
// layout into pieces.
//
// A Tree is read-only during layout, so one Tree may be laid out by many
// goroutines at once.
package typeset

import (
	"fmt"
	"math"
)

// Display selects how an element takes part in layout (CSS Display 3 §2).
type Display uint8

const (
	// Block elements stack vertically and start a new line.
	Block Display = iota
	// Inline elements flow within lines; they only carry text style.
	Inline
	// None removes the element and its subtree from layout.
	None
	// Table is a block whose children are rows (CSS 2.2 §17). Its
	// columns are given to Tree.Table.
	Table
	// TableRow is a row of cells; it is the child of a Table.
	TableRow
	// TableHeader is a row repeated at the top of every page the table
	// continues on (a row of a table header group, CSS 2.2 §17.2).
	TableHeader
	// TableCell is a cell, the child of a row. Its content is laid out
	// as in a block.
	TableCell
	// Replaced is a block whose content is an image, added with
	// Tree.Image (CSS 2.2 §10.3.4 block-level replaced elements).
	Replaced
)

// TextAlign is the horizontal alignment of lines (CSS Text 3 §7.1).
type TextAlign uint8

const (
	AlignStart TextAlign = iota // left in left-to-right text, right in right-to-left
	AlignEnd
	AlignCenter
	AlignJustify
	AlignLeft
	AlignRight
)

// Direction is the base direction of the paragraphs of a block
// (CSS Writing Modes 3 §2.1).
type Direction uint8

const (
	// DirAuto takes each paragraph's direction from its first letter
	// with a strong direction (Unicode UAX #9, rules P2 and P3).
	DirAuto Direction = iota
	DirLTR
	DirRTL
)

// VAlign is the vertical alignment of a cell's content within its row.
type VAlign uint8

const (
	VAlignTop VAlign = iota
	VAlignMiddle
	VAlignBottom
)

// WhiteSpace controls white space collapsing and wrapping (CSS Text 3 §3).
type WhiteSpace uint8

const (
	// WSNormal collapses white space and wraps lines.
	WSNormal WhiteSpace = iota
	// WSNoWrap collapses white space and never wraps.
	WSNoWrap
	// WSPre preserves spaces and line feeds and never wraps.
	WSPre
	// WSPreWrap preserves spaces and line feeds and wraps.
	WSPreWrap
)

func (w WhiteSpace) collapses() bool     { return w == WSNormal || w == WSNoWrap }
func (w WhiteSpace) wraps() bool         { return w == WSNormal || w == WSPreWrap }
func (w WhiteSpace) keepsNewlines() bool { return w == WSPre || w == WSPreWrap }

// Break is a page-break control value (CSS Fragmentation 3 §3.1).
type Break uint8

const (
	BreakAuto Break = iota
	// BreakPage forces a page break (break-before / break-after).
	BreakPage
	// BreakAvoid keeps a paragraph on one page when it fits on a page
	// (break-inside). It applies to blocks that contain only inline content.
	BreakAvoid
)

// Edges holds four side lengths in points.
type Edges struct{ Top, Right, Bottom, Left float32 }

// Style holds the computed style of an element. All lengths are in
// points. The zero value of every field is the initial value, except
// Size, which must be positive.
//
// Style is a comparable value; identical styles are stored once per Tree.
type Style struct {
	Display Display
	Face    FaceID
	Size    float32 // font size
	// LineHeight is a multiple of Size. Zero means "normal": the line
	// spacing given by the font's metrics (CSS Inline 3 §4.1).
	LineHeight  float32
	Color       uint32 // 0xRRGGBB
	Margin      Edges  // may be negative
	Padding     Edges
	Indent      float32 // text-indent of the first line
	Align       TextAlign
	WhiteSpace  WhiteSpace
	BreakBefore Break
	BreakAfter  Break
	BreakInside Break
	// Orphans and Widows are the minimum numbers of lines of a paragraph
	// left at the bottom of a page and carried to the top of the next
	// one. Zero means the initial value, 2.
	Orphans uint8
	Widows  uint8

	Direction Direction
	// Background fills the box, border included, when HasBackground.
	Background    uint32 // 0xRRGGBB
	HasBackground bool
	// Border holds the width of each side of the border; BorderColor is
	// its colour.
	Border      Edges
	BorderColor uint32
	// VAlign aligns a cell's content; ColSpan is the number of columns
	// a cell spans (zero means one).
	VAlign  VAlign
	ColSpan uint16
	// Spacing is the space between the cells of a table, and between
	// the cells and the table's border (CSS 2.2 §17.6.1 border-spacing).
	Spacing float32
	// BreakWords lets a word too long for a line break between any two
	// characters (CSS Text 3 §5.5, overflow-wrap: anywhere), so a long
	// address or part number wraps rather than overflowing.
	BreakWords bool
}

func (s *Style) colSpan() int {
	if s.ColSpan == 0 {
		return 1
	}
	return int(s.ColSpan)
}

// decorated reports whether the box paints anything itself.
func (s *Style) decorated() bool {
	b := s.Border
	return s.HasBackground || b.Top > 0 || b.Right > 0 || b.Bottom > 0 || b.Left > 0
}

// StyleID identifies a Style stored in a Tree.
type StyleID uint32

const maxLength = 1e6 // points; about 350 m, far beyond any real page

func finite(v float32) bool {
	f := float64(v)
	return !math.IsNaN(f) && !math.IsInf(f, 0) && math.Abs(f) <= maxLength
}

func (e Edges) valid(allowNegative bool) bool {
	for _, v := range [4]float32{e.Top, e.Right, e.Bottom, e.Left} {
		if !finite(v) || (!allowNegative && v < 0) {
			return false
		}
	}
	return true
}

func (s *Style) validate(faces int) error {
	switch {
	case int(s.Face) >= faces:
		return fmt.Errorf("typeset: style uses face %d, tree has %d faces", s.Face, faces)
	case !finite(s.Size) || s.Size <= 0 || s.Size > 10000:
		return fmt.Errorf("typeset: invalid font size %v", s.Size)
	case !finite(s.LineHeight) || s.LineHeight < 0 || s.LineHeight > 100:
		return fmt.Errorf("typeset: invalid line height %v", s.LineHeight)
	case !s.Margin.valid(true) || !s.Padding.valid(false) || !s.Border.valid(false) || !finite(s.Indent) ||
		!finite(s.Spacing) || s.Spacing < 0:
		return fmt.Errorf("typeset: invalid box lengths")
	case s.Display > Replaced || s.Align > AlignRight || s.WhiteSpace > WSPreWrap ||
		s.BreakBefore > BreakPage || s.BreakAfter > BreakPage || s.BreakInside > BreakAvoid ||
		s.Direction > DirRTL || s.VAlign > VAlignBottom:
		return fmt.Errorf("typeset: invalid enumerated style value")
	}
	return nil
}

func (s *Style) orphans() int {
	if s.Orphans == 0 {
		return 2
	}
	return int(s.Orphans)
}

func (s *Style) widows() int {
	if s.Widows == 0 {
		return 2
	}
	return int(s.Widows)
}

// styleTable stores each distinct Style once. Most elements of a
// document share a handful of styles, so nodes carry a 4-byte ID instead
// of a ~90-byte Style.
type styleTable struct {
	list  []Style
	index map[Style]StyleID
}

func (t *styleTable) intern(s Style) StyleID {
	if id, ok := t.index[s]; ok {
		return id
	}
	id := StyleID(len(t.list))
	t.list = append(t.list, s)
	t.index[s] = id
	return id
}
