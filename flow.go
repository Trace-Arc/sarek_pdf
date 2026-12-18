package sarekpdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/typeset"
	"github.com/Trace-Arc/sarek_pdf/model"
)

// Flow is document content to lay out into pages: paragraphs, styled
// text and tables. Build it with Block, Span, Text, Table, Row, HeaderRow
// and Cell, then write it as a new document with WriteFlow or append it
// to an edited one with Editor.AddFlow.
//
// Text is broken into lines and pages automatically: lines wrap between
// words, paragraphs avoid leaving single lines at the bottom or top of a
// page (orphans and widows), and table rows move to the next page or are
// split between lines when they are taller than a page. Text in any
// direction is supported: paragraphs of Arabic or Hebrew, and mixed text,
// are ordered by the Unicode Bidirectional Algorithm and shaped like
// Canvas.FillText text.
//
// Builder errors are sticky: after the first error the builder methods do
// nothing, and Err, WriteFlow and AddFlow report the error. A Flow is
// not safe for concurrent building; once built, it may be laid out by
// several goroutines at once.
type Flow struct {
	t      *typeset.Tree
	nodes  []flowNode
	faces  map[string]typeset.FaceID
	fonts  [][]*Font // by face
	images []*Image  // by reference given to the tree
	// tracked maps the tree's tracked elements to their nodes.
	tracked map[typeset.NodeID]Node
	// tags builds the structure tree while a tagged PDF is written.
	tags *tagger
	err  error
}

// Node is an element of a Flow.
type Node int32

type flowNode struct {
	id   typeset.NodeID
	kind nodeKind
	text inherited
	// What tagging needs (WithTags): the element's parent, role,
	// alternative text and language, whether it holds blocks, whether it
	// is an image or a header row.
	parent    Node
	role      Role
	alt, lang string
	blocks    bool
	image     bool
	header    bool
}

type nodeKind uint8

const (
	kindBlock nodeKind = iota
	kindSpan
	kindTable
	kindRow
	kindCell
)

// inherited holds the computed values of the inherited properties.
type inherited struct {
	face       typeset.FaceID
	size       float64
	lineHeight float64
	color      model.Color
	align      TextAlign
	dir        TextDirection
	ws         WhiteSpace
	wrap       OverflowWrap
}

// Edges holds a length for each side of a box, in points.
type Edges struct{ Top, Right, Bottom, Left float64 }

// Border is the border of a box: a width for each side, in points, and
// one colour.
type Border struct {
	Width Edges
	Color model.Color
}

// TextAlign is the horizontal alignment of lines.
type TextAlign uint8

const (
	alignInherit TextAlign = iota
	// AlignStart aligns lines to the left in left-to-right text, to the
	// right in right-to-left text.
	AlignStart
	AlignEnd
	AlignCenter
	// AlignJustify stretches every line but the last of a paragraph to
	// the full width, by widening its spaces.
	AlignJustify
	AlignLeft
	AlignRight
)

// WhiteSpace controls how spaces and line feeds in text are kept.
type WhiteSpace uint8

const (
	wsInherit WhiteSpace = iota
	// WhiteSpaceNormal collapses runs of spaces and line feeds into one
	// space and wraps lines.
	WhiteSpaceNormal
	// WhiteSpaceNoWrap collapses white space and never wraps.
	WhiteSpaceNoWrap
	// WhiteSpacePre keeps spaces and line feeds and never wraps.
	WhiteSpacePre
	// WhiteSpacePreWrap keeps spaces and line feeds and wraps.
	WhiteSpacePreWrap
)

// OverflowWrap says whether a word too long for its line may break.
type OverflowWrap uint8

const (
	wrapInherit OverflowWrap = iota
	// WrapNormal breaks lines between words only: a longer word
	// overflows its line.
	WrapNormal
	// WrapAnywhere breaks a word too long for a line between any two
	// characters, so long addresses and part numbers stay in their box.
	WrapAnywhere
)

// VerticalAlign places a cell's content within its row.
type VerticalAlign uint8

const (
	VAlignTop VerticalAlign = iota
	VAlignMiddle
	VAlignBottom
)

// Style is the style of an element of a Flow. Lengths are in points.
//
// The text properties (Fonts, Size, LineHeight, Color, Align, Direction,
// WhiteSpace) are inherited from the parent element when left at their
// zero value. The others apply to the element alone.
type Style struct {
	// Fonts set the text: each character is set in the first font that
	// has it, so later fonts are fallbacks.
	Fonts []*Font
	Size  float64
	// LineHeight is a multiple of Size; zero on the root means the
	// spacing the first font's metrics give.
	LineHeight float64
	Color      *model.Color // text colour; black on the root
	Align      TextAlign
	// Direction is the base direction of paragraphs. TextAuto, on the
	// root, takes each paragraph's direction from its first letter.
	Direction    TextDirection
	WhiteSpace   WhiteSpace
	OverflowWrap OverflowWrap

	Margin     Edges // may be negative
	Padding    Edges
	Border     Border
	Background *model.Color
	Indent     float64 // of the first line of each block's first paragraph

	PageBreakBefore bool
	PageBreakAfter  bool
	// KeepTogether keeps a paragraph on one page when it fits on one.
	KeepTogether bool
	// Orphans and Widows are the fewest lines of a paragraph left at the
	// bottom of a page and carried to the top of the next; zero means 2.
	Orphans, Widows int

	// For cells: the number of columns spanned (zero means one) and the
	// vertical alignment.
	ColSpan       int
	VerticalAlign VerticalAlign
	// For tables: the space between cells, and between the cells and
	// the table's border.
	CellSpacing float64

	// Role is what the element is in the document's structure, for a
	// tagged PDF (WithTags).
	Role Role
	// Alt is the text that stands for an image, or for an element whose
	// meaning its text does not give, in a tagged PDF.
	Alt string
	// Lang is the language of the element's text, as a BCP 47 tag such
	// as "en-GB", in a tagged PDF; empty means the document's.
	Lang string
}

// Role is the structure type of an element in a tagged PDF (ISO 32000-2
// §14.8.4).
type Role uint8

const (
	// RoleAuto tags an element by its kind: tables, rows and cells as
	// such (cells of header rows as headers), images as figures, blocks
	// as paragraphs or, when they hold blocks, divisions. Spans are not
	// tagged of their own: their text belongs to their block.
	RoleAuto Role = iota
	RoleParagraph
	RoleHeading1
	RoleHeading2
	RoleHeading3
	RoleHeading4
	RoleHeading5
	RoleHeading6
	RoleList     // a list: its items are RoleListItem
	RoleListItem // holds a RoleLabel and a RoleListBody
	RoleLabel    // a list item's bullet or number
	RoleListBody // a list item's content
	RoleQuote    // a block quotation
	RoleCaption  // a table's or figure's caption
	RoleNote     // a footnote or endnote
	RoleCode     // computer code
	RoleDivision // a group of blocks
	RoleSpan     // an inline element tagged of its own
	RoleArtifact // decoration, not part of the content: page furniture
)

var roleTypes = [...]string{RoleParagraph: "P", RoleHeading1: "H1", RoleHeading2: "H2", RoleHeading3: "H3",
	RoleHeading4: "H4", RoleHeading5: "H5", RoleHeading6: "H6", RoleList: "L", RoleListItem: "LI",
	RoleLabel: "Lbl", RoleListBody: "LBody", RoleQuote: "BlockQuote", RoleCaption: "Caption",
	RoleNote: "Note", RoleCode: "Code", RoleDivision: "Div", RoleSpan: "Span"}

// RGB returns a colour for Style.Color and Style.Background.
func RGB(r, g, b uint8) *model.Color { return &model.Color{R: r, G: g, B: b} }

// ColumnWidth is the width of a table column: Points, Percent of the
// table's width, or AutoWidth (the zero value) to size the column by its
// content.
type ColumnWidth struct {
	v       float64
	percent bool
}

// AutoWidth sizes a column by its content.
var AutoWidth = ColumnWidth{}

// Points is a column width in points.
func Points(v float64) ColumnWidth { return ColumnWidth{v: v} }

// Percent is a column width in percent of the table's width.
func Percent(v float64) ColumnWidth { return ColumnWidth{v: v, percent: true} }

// NewFlow starts a flow whose root block has style s; s must set Fonts
// and Size, which the other elements inherit.
func NewFlow(s Style) *Flow {
	f := &Flow{faces: map[string]typeset.FaceID{}}
	if len(s.Fonts) == 0 || s.Size <= 0 {
		f.err = errors.New("sarekpdf: the flow's root style needs Fonts and a Size")
		f.t = typeset.NewTree(typeset.Style{Size: 1}, nil, typeset.Limits{})
		return f
	}
	root := inherited{size: s.Size, align: AlignStart, dir: TextAuto, ws: WhiteSpaceNormal, wrap: WrapNormal}
	in, ts, err := f.compute(root, s, kindBlock)
	if err != nil {
		f.err = err
		f.t = typeset.NewTree(typeset.Style{Size: 1}, nil, typeset.Limits{})
		return f
	}
	faces := make([]typeset.Face, len(f.fonts))
	for i, fonts := range f.fonts {
		faces[i] = newFlowFace(fonts)
	}
	t := typeset.NewTree(ts, faces, typeset.Limits{})
	f.t = t
	if !f.checkTree() {
		return f
	}
	f.nodes = append(f.nodes, flowNode{id: t.Root(), kind: kindBlock, text: in})
	return f
}

// Err returns the first builder error.
func (f *Flow) Err() error { return f.err }

// Root returns the root block.
func (f *Flow) Root() Node { return 0 }

// Block adds a block to parent (a block or a cell): a box that starts on
// a new line and holds paragraphs, blocks and tables.
func (f *Flow) Block(parent Node, s Style) Node {
	return f.describe(f.add(parent, s, kindBlock, typeset.Block), parent, s)
}

// Span adds an inline element to parent, for styling part of a
// paragraph. Spans take text properties only.
func (f *Flow) Span(parent Node, s Style) Node {
	if f.err == nil && (s.Margin != (Edges{}) || s.Padding != (Edges{}) || s.Border.Width != (Edges{}) ||
		s.Background != nil || s.Indent != 0) {
		f.err = errors.New("sarekpdf: margins, padding, borders, backgrounds and indents apply to blocks, not spans")
		return -1
	}
	return f.describe(f.add(parent, s, kindSpan, typeset.Inline), parent, s)
}

// Row adds a row to table.
func (f *Flow) Row(table Node, s Style) Node {
	return f.describe(f.add(table, s, kindRow, typeset.TableRow), table, s)
}

// HeaderRow adds a header row to table: it is repeated at the top of
// every page the table continues on. Header rows come before the other
// rows.
func (f *Flow) HeaderRow(table Node, s Style) Node {
	n := f.describe(f.add(table, s, kindRow, typeset.TableHeader), table, s)
	if n >= 0 {
		f.nodes[n].header = true
	}
	return n
}

// Cell adds a cell to row. A cell holds paragraphs, blocks and tables,
// like a block.
func (f *Flow) Cell(row Node, s Style) Node {
	return f.describe(f.add(row, s, kindCell, typeset.TableCell), row, s)
}

// Table adds a table to parent (a block or a cell), with one column per
// width. A table is as wide as its parent. Columns sized in points or
// percent get that width, or more if their content cannot be narrower;
// AutoWidth columns share the rest by their content, and if no column is
// AutoWidth all of them grow in proportion to fill the table.
func (f *Flow) Table(parent Node, s Style, columns ...ColumnWidth) Node {
	p, ok := f.parent(parent)
	if !ok {
		return -1
	}
	in, ts, err := f.compute(p.text, s, kindTable)
	if err != nil {
		f.err = err
		return -1
	}
	cols := make([]typeset.Column, len(columns))
	for i, c := range columns {
		if !finite(c.v) || c.v < 0 || c.v > 1e6 {
			f.err = fmt.Errorf("sarekpdf: invalid column width %v", c.v)
			return -1
		}
		cols[i] = typeset.Column{Width: float32(c.v), Percent: c.percent}
	}
	return f.describe(f.node(f.t.Table(p.id, ts, cols), kindTable, in), parent, s)
}

// Image adds an image to parent (a block or a cell), as a block of its
// own, aligned horizontally by the Align of s. width and height are in
// points: zero for both gives the image's pixel size at 96 pixels per
// inch, zero for one keeps the image's proportions. An image wider than
// its container, or taller than a page's content area, is shrunk to fit,
// keeping its proportions; it moves to the next page rather than being
// split.
func (f *Flow) Image(parent Node, img *Image, s Style, width, height float64) Node {
	p, ok := f.parent(parent)
	if !ok {
		return -1
	}
	if img == nil || !finite(width, height) || width < 0 || height < 0 || width > 1e6 || height > 1e6 {
		f.err = errors.New("sarekpdf: Image needs an image and a valid size")
		return -1
	}
	pw, ph := img.Size()
	switch {
	case width == 0 && height == 0:
		width, height = float64(pw)*0.75, float64(ph)*0.75
	case width == 0:
		width = height * float64(pw) / float64(ph)
	case height == 0:
		height = width * float64(ph) / float64(pw)
	}
	in, ts, err := f.compute(p.text, s, kindBlock)
	if err != nil {
		f.err = err
		return -1
	}
	f.images = append(f.images, img)
	n := f.describe(f.node(f.t.Image(p.id, ts, float32(width), float32(height), len(f.images)-1), kindBlock, in), parent, s)
	if n >= 0 {
		f.nodes[n].image = true
	}
	return n
}

// Track asks for the place of element n: PageLayout.Located is called
// with its box on every page it is on.
func (f *Flow) Track(n Node) {
	if p, ok := f.parent(n); ok {
		f.t.Track(p.id)
		if f.tracked == nil {
			f.tracked = map[typeset.NodeID]Node{}
		}
		f.tracked[p.id] = n
	}
}

// Text adds text to parent. White space is handled as parent's
// WhiteSpace says. Text may not contain control characters other than
// tab, line feed, carriage return and form feed.
func (f *Flow) Text(parent Node, s string) {
	p, ok := f.parent(parent)
	if !ok || s == "" {
		return
	}
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n' || r == '\r' || r == '\f':
		case unicode.IsControl(r):
			f.err = fmt.Errorf("sarekpdf: control character %U in text", r)
			return
		case r >= 0x80:
			if script := needsShaping(r); script != "" {
				f.err = fmt.Errorf("sarekpdf: %s text (%U) needs shaping, which is not supported yet", script, r)
				return
			}
		}
	}
	if !utf8.ValidString(s) {
		f.err = errors.New("sarekpdf: text is not valid UTF-8")
		return
	}
	f.t.Text(p.id, s)
	f.checkTree()
}

func (f *Flow) parent(n Node) (flowNode, bool) {
	if f.err != nil {
		return flowNode{}, false
	}
	if n < 0 || int(n) >= len(f.nodes) {
		f.err = fmt.Errorf("sarekpdf: invalid flow node %d", n)
		return flowNode{}, false
	}
	return f.nodes[n], true
}

func (f *Flow) add(parent Node, s Style, kind nodeKind, d typeset.Display) Node {
	p, ok := f.parent(parent)
	if !ok {
		return -1
	}
	in, ts, err := f.compute(p.text, s, kind)
	if err != nil {
		f.err = err
		return -1
	}
	ts.Display = d
	return f.node(f.t.Element(p.id, ts), kind, in)
}

func (f *Flow) node(id typeset.NodeID, kind nodeKind, in inherited) Node {
	if !f.checkTree() {
		return -1
	}
	f.nodes = append(f.nodes, flowNode{id: id, kind: kind, text: in})
	return Node(len(f.nodes) - 1)
}

// describe records what tagging needs of element n, added to parent
// with style s.
func (f *Flow) describe(n, parent Node, s Style) Node {
	if n < 0 || int(n) >= len(f.nodes) {
		return n
	}
	if s.Role > RoleArtifact {
		f.err = fmt.Errorf("sarekpdf: invalid role %d", s.Role)
		return -1
	}
	fn := &f.nodes[n]
	fn.parent, fn.role, fn.alt, fn.lang = parent, s.Role, s.Alt, s.Lang
	if fn.kind != kindSpan {
		f.nodes[parent].blocks = true
	}
	return n
}

func (f *Flow) checkTree() bool {
	if err := f.t.Err(); err != nil {
		f.err = fmt.Errorf("sarekpdf: %s", strings.TrimPrefix(err.Error(), "typeset: "))
		return false
	}
	return true
}

// compute resolves s against the parent's inherited values.
func (f *Flow) compute(p inherited, s Style, kind nodeKind) (inherited, typeset.Style, error) {
	bad := func(what string, v any) (inherited, typeset.Style, error) {
		return p, typeset.Style{}, fmt.Errorf("sarekpdf: invalid %s %v", what, v)
	}
	in := p
	if len(s.Fonts) > 0 {
		for _, font := range s.Fonts {
			if font == nil {
				return bad("font", "nil")
			}
		}
		in.face = f.face(s.Fonts)
	}
	if s.Size != 0 {
		if !finite(s.Size) || s.Size <= 0 || s.Size > 10000 {
			return bad("font size", s.Size)
		}
		in.size = s.Size
	}
	if s.LineHeight != 0 {
		if !finite(s.LineHeight) || s.LineHeight < 0 || s.LineHeight > 100 {
			return bad("line height", s.LineHeight)
		}
		in.lineHeight = s.LineHeight
	}
	if s.Color != nil {
		in.color = *s.Color
	}
	if s.Align != alignInherit {
		if s.Align > AlignRight {
			return bad("alignment", s.Align)
		}
		in.align = s.Align
	}
	if s.Direction != TextAuto {
		if s.Direction > TextRTL {
			return bad("direction", s.Direction)
		}
		in.dir = s.Direction
	}
	if s.WhiteSpace != wsInherit {
		if s.WhiteSpace > WhiteSpacePreWrap {
			return bad("white space", s.WhiteSpace)
		}
		in.ws = s.WhiteSpace
	}
	if s.OverflowWrap != wrapInherit {
		if s.OverflowWrap > WrapAnywhere {
			return bad("overflow wrap", s.OverflowWrap)
		}
		in.wrap = s.OverflowWrap
	}
	if s.Orphans < 0 || s.Orphans > 255 || s.Widows < 0 || s.Widows > 255 {
		return bad("orphans or widows", [2]int{s.Orphans, s.Widows})
	}
	if s.ColSpan < 0 || s.ColSpan > 1000 || (s.ColSpan > 1 && kind != kindCell) {
		return bad("column span", s.ColSpan)
	}
	if !finite(s.Indent, s.CellSpacing) || s.CellSpacing < 0 || s.VerticalAlign > VAlignBottom {
		return bad("indent, cell spacing or vertical alignment", [2]float64{s.Indent, s.CellSpacing})
	}
	e := func(v Edges) typeset.Edges {
		return typeset.Edges{Top: float32(v.Top), Right: float32(v.Right), Bottom: float32(v.Bottom), Left: float32(v.Left)}
	}
	for _, v := range []Edges{s.Margin, s.Padding, s.Border.Width} {
		if !finite(v.Top, v.Right, v.Bottom, v.Left) {
			return bad("box length", v)
		}
	}
	ts := typeset.Style{
		Face: in.face, Size: float32(in.size), LineHeight: float32(in.lineHeight),
		Color:  rgb(in.color),
		Margin: e(s.Margin), Padding: e(s.Padding), Indent: float32(s.Indent),
		Align:      [...]typeset.TextAlign{typeset.AlignStart, typeset.AlignStart, typeset.AlignEnd, typeset.AlignCenter, typeset.AlignJustify, typeset.AlignLeft, typeset.AlignRight}[in.align],
		WhiteSpace: [...]typeset.WhiteSpace{typeset.WSNormal, typeset.WSNormal, typeset.WSNoWrap, typeset.WSPre, typeset.WSPreWrap}[in.ws],
		Direction:  typeset.Direction(in.dir),
		Border:     e(s.Border.Width), BorderColor: rgb(s.Border.Color),
		VAlign: typeset.VAlign(s.VerticalAlign), ColSpan: uint16(s.ColSpan),
		Spacing:    float32(s.CellSpacing),
		BreakWords: in.wrap == WrapAnywhere,
		Orphans:    uint8(s.Orphans), Widows: uint8(s.Widows),
	}
	if s.Background != nil {
		ts.Background, ts.HasBackground = rgb(*s.Background), true
	}
	if s.PageBreakBefore {
		ts.BreakBefore = typeset.BreakPage
	}
	if s.PageBreakAfter {
		ts.BreakAfter = typeset.BreakPage
	}
	if s.KeepTogether {
		ts.BreakInside = typeset.BreakAvoid
	}
	return in, ts, nil
}

func rgb(c model.Color) uint32 { return uint32(c.R)<<16 | uint32(c.G)<<8 | uint32(c.B) }

func toColor(v uint32) model.Color {
	return model.Color{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v)}
}

// face returns the face of a list of fonts, adding it on first use.
func (f *Flow) face(fonts []*Font) typeset.FaceID {
	var key strings.Builder
	for _, font := range fonts {
		fmt.Fprintf(&key, "%p,", font)
	}
	if id, ok := f.faces[key.String()]; ok {
		return id
	}
	id := typeset.FaceID(len(f.fonts))
	f.fonts = append(f.fonts, append([]*Font(nil), fonts...))
	f.faces[key.String()] = id
	if len(f.nodes) > 0 { // the tree exists: add the face now
		f.t.AddFace(newFlowFace(fonts))
	}
	return id
}

// flowFace measures text set in a list of fonts.
type flowFace struct {
	fonts []*Font
	m     typeset.Metrics
}

func newFlowFace(fonts []*Font) *flowFace {
	first := fonts[0].f
	em := func(v int) float32 { return float32(float64(v) * fonts[0].scale / 1000) }
	m := typeset.Metrics{Ascent: max(em(first.Ascent), 0), Descent: min(em(first.Descent), 0),
		LineGap: max(em(first.LineGap), 0), Space: 0.25}
	for _, font := range fonts {
		if g, ok := font.f.GlyphIndex(' '); ok {
			m.Space = float32(font.width(g) / 1000)
			break
		}
	}
	return &flowFace{fonts: fonts, m: m}
}

func (ff *flowFace) Metrics() typeset.Metrics { return ff.m }

func (ff *flowFace) Measure(b []byte, rtl bool) (float32, error) {
	dir := TextLTR
	if rtl {
		dir = TextRTL
	}
	runs, err := layoutText(string(b), ff.fonts, dir)
	if err != nil {
		return 0, fmt.Errorf("sarekpdf: text %q: %w", b, err)
	}
	var w float64
	for _, r := range runs {
		w += r.width
	}
	return float32(w / 1000), nil
}

// PageLayout is the geometry of the pages a Flow is laid out on, in
// points.
type PageLayout struct {
	Width, Height float64
	Margin        Edges
	// Decorate, if set, is called for every page after its content is
	// drawn, with the page's number and a canvas on which to draw
	// headers, footers, page numbers or watermarks.
	Decorate func(page int, c *Canvas)
	// Located, if set, is called with the box of each element passed to
	// Flow.Track on every page it is on, in display space; page is the
	// page's number in the written or edited document. Use it to link to
	// the element, or from it.
	Located func(n Node, page int, box model.Rect)
}

// Common page sizes in points.
const (
	A4Width, A4Height         = 595.276, 841.89
	LetterWidth, LetterHeight = 612, 792
)

func (pl *PageLayout) spec() (typeset.PageSpec, error) {
	m := pl.Margin
	if !finite(pl.Width, pl.Height, m.Top, m.Right, m.Bottom, m.Left) || pl.Width < 3 || pl.Height < 3 ||
		pl.Width > 14400 || pl.Height > 14400 {
		return typeset.PageSpec{}, fmt.Errorf("sarekpdf: invalid page size %vx%v", pl.Width, pl.Height)
	}
	f := func(v float64) float32 { return float32(v) }
	return typeset.PageSpec{Width: f(pl.Width), Height: f(pl.Height),
		Margin: typeset.Edges{Top: f(m.Top), Right: f(m.Right), Bottom: f(m.Bottom), Left: f(m.Left)}}, nil
}

// layout lays out the flow and paints each page on a canvas, after the
// operators in prefix, calling page with it. Every Save on the canvas
// is restored when page is called.
// first is the document's number for the flow's first page.
func (f *Flow) layout(ctx context.Context, pl PageLayout, first int, prefix []byte, page func(c *Canvas) error) error {
	if f.err != nil {
		return f.err
	}
	spec, err := pl.spec()
	if err != nil {
		return err
	}
	c := NewCanvas()
	err = typeset.Layout(ctx, f.t, spec, func(p *typeset.Page) error {
		c.reset()
		c.ops = append(c.ops, prefix...)
		if f.tags != nil {
			f.tags.startPage()
		}
		f.paint(p, c)
		if pl.Decorate != nil {
			if f.tags != nil {
				f.tags.artifact(c) // page furniture
			}
			c.Save()
			pl.Decorate(p.Number, c)
			for c.depth > 0 && c.err == nil {
				c.Restore()
			}
			if f.tags != nil {
				f.tags.end(c)
			}
		}
		if c.err != nil {
			return fmt.Errorf("sarekpdf: page %d: %w", p.Number, c.err)
		}
		if pl.Located != nil && f.tracked != nil {
			for _, r := range p.Rects {
				if n, ok := f.tracked[r.Node]; ok {
					pl.Located(n, first+p.Number-1, model.Rect{X0: float64(r.X), Y0: float64(r.Y),
						X1: float64(r.X + r.W), Y1: float64(r.Y + r.H)})
				}
			}
		}
		return page(c)
	})
	if err != nil && !strings.HasPrefix(err.Error(), "sarekpdf:") && ctx.Err() == nil {
		err = fmt.Errorf("sarekpdf: %w", err)
	}
	return err
}

// paint draws a laid-out page: boxes first, then images, then text.
func (f *Flow) paint(p *typeset.Page, c *Canvas) {
	tg := f.tags
	if tg != nil && len(p.Rects) > 0 {
		tg.artifact(c) // backgrounds and borders
	}
	for i := range p.Rects {
		r := &p.Rects[i]
		st := f.t.Style(r.Style)
		x, y, w, h := float64(r.X), float64(r.Y), float64(r.W), float64(r.H)
		if st.HasBackground {
			c.SetFillColor(toColor(st.Background))
			c.Rect(x, y, w, h)
			c.Fill(NonZero)
		}
		b := r.Border
		if b.Top > 0 || b.Right > 0 || b.Bottom > 0 || b.Left > 0 {
			// Each side is a filled band inside the box's edge.
			c.SetFillColor(toColor(st.BorderColor))
			band := func(x, y, w, h float32) {
				if w > 0 && h > 0 {
					c.Rect(float64(x), float64(y), float64(w), float64(h))
				}
			}
			band(r.X, r.Y, r.W, b.Top)
			band(r.X, r.Y+r.H-b.Bottom, r.W, b.Bottom)
			band(r.X, r.Y+b.Top, b.Left, r.H-b.Top-b.Bottom)
			band(r.X+r.W-b.Right, r.Y+b.Top, b.Right, r.H-b.Top-b.Bottom)
			c.Fill(NonZero)
		}
	}
	for _, im := range p.Images {
		if tg != nil {
			tg.mark(c, tg.byID[im.Node], im.Node)
		}
		c.DrawImage(f.images[im.Ref], float64(im.X), float64(im.Y), float64(im.W), float64(im.H))
	}
	face, size, col, dir := typeset.FaceID(0), float32(-1), uint32(1<<24), TextDirection(255)
	for i := range p.Frags {
		fr := &p.Frags[i]
		st := f.t.Style(fr.Style)
		if st.Face != face || st.Size != size {
			face, size = st.Face, st.Size
			c.SetFont(float64(size), f.fonts[face]...)
		}
		if st.Color != col {
			col = st.Color
			c.SetFillColor(toColor(col))
		}
		d := TextLTR
		if fr.RTL {
			d = TextRTL
		}
		if d != dir {
			dir = d
			c.SetTextDirection(d)
		}
		text := p.Text(fr)
		if len(bytes.TrimSpace(text)) == 0 {
			continue // spaces alone draw nothing
		}
		if tg != nil {
			tg.mark(c, tg.owner(fr.Node), fr.Node)
		}
		c.fillText(float64(fr.X), float64(fr.Y), string(text), float64(fr.WordSpacing))
	}
	if tg != nil {
		tg.end(c)
	}
}

// WriteFlow lays out f on pages of the given layout and writes them to w
// as a new PDF document, page by page as they are laid out, so memory
// use is bounded by one page and the fonts' glyph sets, whatever the
// length of the document. It returns the number of pages written.
// Options are those of Editor.Save, such as WithEncryption.
func WriteFlow(ctx context.Context, w io.Writer, f *Flow, pl PageLayout, opts ...SaveOption) (int, error) {
	var cfg saveConfig
	for _, o := range opts {
		o(&cfg)
	}
	var enc *pdf.Encryptor
	if cfg.enc != nil {
		var err error
		if enc, err = cfg.enc.encryptor(); err != nil {
			return 0, err
		}
	}
	c := &copier{next: 1}
	cw := pdf.NewCompactWriter(w, "1.7", c.alloc)
	if enc != nil {
		cw.Encrypt(enc)
	}
	catalog, root := c.alloc(), c.alloc()
	used, images := &fontUse{}, &imageUse{}
	var kids pdf.Array
	var parents []pdf.Ref // the structure parent tree's entries, by page
	if cfg.tags != nil {
		f.tags = newTagger(f, c.alloc)
		defer func() { f.tags = nil }()
	}
	// The canvas draws in display space (y down); each page's content
	// stream starts by flipping it to PDF space.
	flip := append([]byte("1 0 0 -1 0 "), appendNum(nil, pl.Height)...)
	flip = append(flip, " cm\n"...)
	err := f.layout(ctx, pl, 1, flip, func(cv *Canvas) error {
		// The canvas is used directly: its operators are written once,
		// with the document's character IDs patched in.
		content := cv.ops
		const hex = "0123456789ABCDEF"
		for _, r := range cv.refs {
			cid := used.online(r.font, r.gid, r.text, c.alloc)
			copy(content[r.off:], []byte{hex[cid>>12], hex[cid>>8&15], hex[cid>>4&15], hex[cid&15]})
		}
		res := pdf.Dict{}
		if len(cv.fontNames) > 0 {
			fonts := pdf.Dict{}
			for font, name := range cv.fontNames {
				fonts[pdf.Name(name)] = used.refs[font]
			}
			res["Font"] = fonts
		}
		if len(cv.imageNames) > 0 {
			byName := make(map[string]*Image, len(cv.imageNames))
			for img, name := range cv.imageNames {
				byName[name] = img
			}
			xo := pdf.Dict{}
			for _, name := range sortedImageNames(byName) { // in order: object numbers are reproducible
				xo[pdf.Name(name)] = images.ref(byName[name], c, cw)
			}
			res["XObject"] = xo
		}
		if len(cv.opacity) > 0 {
			gs := pdf.Dict{}
			for op, name := range cv.opacity {
				gs[pdf.Name(name)] = pdf.Dict{"Type": pdf.Name("ExtGState"),
					"CA": pdf.Real(op.Stroke), "ca": pdf.Real(op.Fill)}
			}
			res["ExtGState"] = gs
		}
		cref, pref := c.alloc(), c.alloc()
		cw.Write(cref, compressed(pdf.Dict{}, content))
		pd := pdf.Dict{"Type": pdf.Name("Page"), "Parent": root,
			"MediaBox": boxArray([4]float64{0, 0, pl.Width, pl.Height}), "Resources": res, "Contents": cref}
		if tg := f.tags; tg != nil {
			// The page's entry in the parent tree: the element of each of
			// its marked-content identifiers (ISO 32000-2 §14.7.5.4).
			tg.pages = append(tg.pages, pref)
			pd["StructParents"] = pdf.Integer(len(parents))
			pd["Tabs"] = pdf.Name("S")
			ar := c.alloc()
			cw.Write(ar, tg.parentArray())
			parents = append(parents, ar)
		}
		cw.Write(pref, pd)
		kids = append(kids, pref)
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := used.writeFonts(c, cw); err != nil {
		return 0, err
	}
	cw.Write(root, pdf.Dict{"Type": pdf.Name("Pages"), "Kids": kids, "Count": pdf.Integer(len(kids))})
	cat := pdf.Dict{"Type": pdf.Name("Catalog"), "Pages": root}
	if enc != nil { // the extension level that introduced AES-256 (ISO 32000-2 §7.12)
		cat["Extensions"] = pdf.Dict{"ADBE": pdf.Dict{"BaseVersion": pdf.Name("1.7"), "ExtensionLevel": pdf.Integer(8)}}
	}
	trailer := pdf.Dict{"Root": catalog}
	if t := cfg.tags; t != nil {
		cat["StructTreeRoot"] = f.tags.write(cw, parents)
		cat["MarkInfo"] = pdf.Dict{"Marked": pdf.Boolean(true)}
		if t.Lang != "" {
			cat["Lang"] = pdf.TextStringObject(t.Lang)
		}
		if t.Title != "" {
			cat["ViewerPreferences"] = pdf.Dict{"DisplayDocTitle": pdf.Boolean(true)}
			info := c.alloc()
			cw.Write(info, pdf.Dict{"Title": pdf.TextStringObject(t.Title)})
			trailer["Info"] = info
		}
	}
	cw.Write(catalog, cat)
	if err := cw.Finish(trailer); err != nil {
		return 0, err
	}
	return len(kids), nil
}

// AddFlow lays out f on new pages of the given layout, appended to the
// edited document, and returns the number of pages added.
func (e *Editor) AddFlow(ctx context.Context, f *Flow, pl PageLayout) (int, error) {
	var added []*EditPage
	err := f.layout(ctx, pl, e.PageCount()+1, nil, func(c *Canvas) error {
		p, err := e.AddPage(pl.Width, pl.Height)
		if err != nil {
			return err
		}
		added = append(added, p)
		if o, err := c.Overlay(); err == nil {
			return p.Draw(o)
		}
		return nil // an empty page
	})
	if err != nil {
		e.pages = e.pages[:len(e.pages)-len(added)]
		return 0, err
	}
	return len(added), nil
}
