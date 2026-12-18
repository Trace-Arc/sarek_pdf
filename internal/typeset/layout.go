package typeset

import (
	"context"
	"fmt"
	"sync"
)

// PageSpec is the page geometry in points.
type PageSpec struct {
	Width, Height float32
	Margin        Edges
}

// Fragment is a run of text in one style and one direction, placed on a
// page. Coordinates are in points from the top-left corner of the page,
// y growing downwards; Y is the baseline and X the left end of the run.
// The text of a right-to-left run is in reading (logical) order; it is
// drawn from its right end.
type Fragment struct {
	X, Y  float32
	Width float32 // advance of the run, including justification
	// WordSpacing is the extra advance added to every space character of
	// the run by justification.
	WordSpacing float32
	Style       StyleID
	Node        NodeID // the text node the run comes from
	RTL         bool
	off, n      uint32  // text span in the page's text buffer
	top         float32 // top of the run's line, for splitting cells
}

// Rect is the box of a decorated element (one with a background or a
// border) or a tracked one (Tree.Track), or the part of it on one page.
// Rects are listed in painting order: a page's rects are painted before
// its text. A tracked element that paints nothing still has its Rect.
type Rect struct {
	X, Y, W, H float32
	Node       NodeID
	Style      StyleID // the element's style: background and border colour
	// Border is the border width of each side to draw. A side where the
	// box is split by a page break is not drawn (CSS Fragmentation 3 §5.4,
	// box-decoration-break: slice); table cells are drawn whole on every
	// page (clone).
	Border Edges
}

// PlacedImage is an image placed on a page, in points from the top-left
// corner. Images are painted after the rects and before the text.
type PlacedImage struct {
	X, Y, W, H float32
	Ref        int    // as given to Tree.Image
	Node       NodeID // the image element
}

// Page is one laid-out page. A Page passed to the Layout callback is
// reused for the next page: the callback must finish with it (or copy
// what it needs) before returning.
type Page struct {
	Number        int // 1-based
	Width, Height float32
	Frags         []Fragment
	Rects         []Rect
	Images        []PlacedImage
	text          []byte
}

// Text returns the text of a fragment of this page. The slice is only
// valid during the Layout callback.
func (p *Page) Text(f *Fragment) []byte { return p.text[f.off : f.off+f.n] }

// Layout lays out t on pages of the given geometry and calls emit with
// each page in order as soon as the page is complete. It returns the
// first error from the tree, the faces, the context, or emit. An empty
// tree yields one empty page.
func Layout(ctx context.Context, t *Tree, spec PageSpec, emit func(*Page) error) error {
	if t.err != nil {
		return t.err
	}
	if err := spec.validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e := enginePool.Get().(*engine)
	defer e.release()
	e.reset(ctx, t, spec, emit)
	if err := e.block(t.Root(), spec.Margin.Left, e.f.cw); err != nil {
		return err
	}
	if e.f.used || e.page.Number == 1 {
		return e.emitPage()
	}
	return nil
}

const maxPageSide = 14400 // points (200 in), the largest page PDF allows

func (s *PageSpec) validate() error {
	ok := finite(s.Width) && finite(s.Height) && s.Width > 0 && s.Height > 0 &&
		s.Width <= maxPageSide && s.Height <= maxPageSide && s.Margin.valid(false) &&
		s.Width-s.Margin.Left-s.Margin.Right > 0 && s.Height-s.Margin.Top-s.Margin.Bottom > 0
	if !ok {
		return fmt.Errorf("typeset: invalid page geometry %vx%v with margins %+v", s.Width, s.Height, s.Margin)
	}
	return nil
}

// epsilon absorbs float32 rounding when comparing lengths, so content
// that fits exactly is not pushed to the next line or page.
const epsilon = 1e-3

// unbounded is the height of a flow that never breaks: a table cell is
// laid out in one piece and split afterwards if it must be.
const unbounded = 1e9

// surface is laid-out content: the page, or a table cell laid out on its
// own. Fragment and Rect coordinates are relative to the surface.
type surface struct {
	frags  []Fragment
	rects  []Rect
	images []PlacedImage
	text   []byte
	// cuts are the heights at which a cell's content may be split
	// between pages: the ends of its lines and rows.
	cuts []float32
}

func (s *surface) reset() {
	s.frags, s.rects, s.images, s.text, s.cuts = s.frags[:0], s.rects[:0], s.images[:0], s.text[:0], s.cuts[:0]
}

// flow is the state of one block formatting context being filled: the
// page's content area, or a table cell.
type flow struct {
	out   *surface
	paged bool    // breaks into pages; otherwise grows without limit
	top   float32 // y of the content area's top on out
	ch    float32 // height of the content area
	cw    float32 // for the page flow: the content width
	y     float32 // used height
	used  bool    // something was placed on the current page
	// Pending adjoining vertical margins, collapsed as they arrive
	// (CSS 2.2 §8.3.1): the largest positive and the most negative.
	marginPos, marginNeg float32
	forceBreak           bool
	open                 []openBox
}

// openBox is a decorated element being laid out. rect is the index of
// its Rect on the current surface, or -1 until its top is known (the
// margins above it can still collapse with its first child's).
type openBox struct {
	node  NodeID
	style StyleID
	x, w  float32
	rect  int
}

// engine holds the state of one layout. Engines are pooled, so the
// scratch slices are reused and a warm layout allocates almost nothing.
type engine struct {
	ctx  context.Context
	t    *Tree
	spec PageSpec
	emit func(*Page) error
	err  error // first error from a face

	f     flow
	page  Page
	pageS surface

	// Inline content of the paragraph being laid out.
	items     []item
	lines     []line
	lastSpace bool      // the previous inline content ended in collapsible space
	levels    bool      // the paragraph has right-to-left text: items carry levels
	paraLevel uint8     // the paragraph's bidi embedding level
	runes     []rune    // the paragraph's text, for the bidi algorithm
	split     []item    // scratch for splitting words at direction changes
	runs      []lineRun // scratch for reordering a line
	widths    []cache   // measured words, by face and direction
	faces     []Face    // the face each pair of widths was measured with

	free []*surface // cell surfaces for reuse
}

type cache map[string]float32

var enginePool = sync.Pool{New: func() any { return new(engine) }}

func (e *engine) reset(ctx context.Context, t *Tree, spec PageSpec, emit func(*Page) error) {
	e.ctx, e.t, e.spec, e.emit, e.err = ctx, t, spec, emit, nil
	e.pageS.reset()
	e.f = flow{out: &e.pageS, paged: true, top: spec.Margin.Top,
		ch:   spec.Height - spec.Margin.Top - spec.Margin.Bottom,
		cw:   spec.Width - spec.Margin.Left - spec.Margin.Right,
		open: e.f.open[:0]}
	e.page = Page{Number: 1, Width: spec.Width, Height: spec.Height}
	// Measurements stay valid as long as the face is the same: faces are
	// immutable.
	if n := 2 * len(t.faces); len(e.widths) < n {
		e.widths = append(e.widths, make([]cache, n-len(e.widths))...)
		e.faces = append(e.faces, make([]Face, len(t.faces)-len(e.faces))...)
	}
	for i, f := range t.faces {
		if e.faces[i] != f {
			e.faces[i] = f
			clear(e.widths[2*i])
			clear(e.widths[2*i+1])
		}
	}
}

// release returns the engine to the pool, dropping references to the
// caller's data and any buffer grown unusually large by one document.
func (e *engine) release() {
	e.ctx, e.t, e.emit, e.page = nil, nil, nil, Page{}
	const keep = 1 << 16
	if cap(e.items) > keep {
		e.items = nil
	}
	if cap(e.lines) > keep {
		e.lines = nil
	}
	if cap(e.runes) > keep {
		e.runes = nil
	}
	if cap(e.pageS.frags) > keep || cap(e.pageS.text) > keep*16 {
		e.pageS = surface{}
	}
	if len(e.widths) > 64 {
		e.widths, e.faces = nil, nil
	}
	for i, m := range e.widths {
		if len(m) > keep {
			e.widths[i] = nil
		}
	}
	enginePool.Put(e)
}

// ---- block flow ----

func (e *engine) block(id NodeID, x, w float32) error {
	t := e.t
	n := &t.nodes[id]
	st := &t.styles.list[n.style]
	if st.BreakBefore == BreakPage {
		e.f.forceBreak = true
	}
	e.margin(st.Margin.Top)
	x += st.Margin.Left
	w -= st.Margin.Left + st.Margin.Right
	deco := st.decorated() || n.tracked
	if deco {
		e.f.open = append(e.f.open, openBox{node: id, style: n.style, x: x, w: max(w, 0), rect: -1})
	}
	b, p := &st.Border, &st.Padding
	// Padding and borders separate the margins of a box and its first
	// child.
	if h := b.Top + p.Top; h > 0 {
		if err := e.begin(); err != nil {
			return err
		}
		e.advance(h)
	}
	cx := x + b.Left + p.Left
	cw := max(w-b.Left-p.Left-p.Right-b.Right, 0)
	var err error
	switch st.Display {
	case Table:
		err = e.table(id, cx, cw)
	case Replaced:
		err = e.image(id, st, cx, cw)
	default:
		err = e.children(id, cx, cw)
	}
	if err != nil {
		return err
	}
	if h := b.Bottom + p.Bottom; h > 0 {
		if err := e.begin(); err != nil {
			return err
		}
		e.advance(h)
	}
	if deco {
		k := len(e.f.open) - 1
		if r := e.f.open[k].rect; r >= 0 {
			rc := &e.f.out.rects[r]
			rc.H = e.f.top + e.f.y - rc.Y
		}
		e.f.open = e.f.open[:k]
	}
	e.margin(st.Margin.Bottom)
	if st.BreakAfter == BreakPage {
		e.f.forceBreak = true
	}
	return nil
}

// children lays out the content of a block container: block children in
// turn, and each run of consecutive inline children as a paragraph.
func (e *engine) children(id NodeID, x, w float32) error {
	t := e.t
	n := &t.nodes[id]
	first := true
	for c := n.first; c != NoNode; {
		switch d := t.display(c); {
		case d == None:
			c = t.nodes[c].next
		case blockLevel(d):
			if err := e.block(c, x, w); err != nil {
				return err
			}
			c, first = t.nodes[c].next, false
		default:
			// Consecutive inline children form one paragraph, an
			// anonymous block box (CSS 2.2 §9.2.1.1).
			end := c
			for end != NoNode && !blockLevel(t.display(end)) {
				end = t.nodes[end].next
			}
			var indent float32
			if first {
				indent = t.styles.list[n.style].Indent
			}
			if err := e.paragraph(n.style, c, end, x, w, indent); err != nil {
				return err
			}
			c, first = end, false
		}
	}
	return nil
}

func (e *engine) margin(m float32) {
	if m > e.f.marginPos {
		e.f.marginPos = m
	} else if m < e.f.marginNeg {
		e.f.marginNeg = m
	}
}

// begin is called before content is placed: it takes a pending forced
// page break, applies the pending collapsed margin and fixes the top of
// boxes opened since the last content.
func (e *engine) begin() error {
	if e.f.forceBreak {
		e.f.forceBreak = false
		if e.f.used && e.f.paged {
			// Margins after a forced break are kept (CSS Fragmentation 3 §5.2).
			pos, neg := e.f.marginPos, e.f.marginNeg
			if err := e.newPage(); err != nil {
				return err
			}
			e.f.marginPos, e.f.marginNeg = pos, neg
		}
	}
	e.f.y += e.f.marginPos + e.f.marginNeg
	if e.f.y < 0 {
		e.f.y = 0
	}
	e.f.marginPos, e.f.marginNeg = 0, 0
	for i := range e.f.open {
		if e.f.open[i].rect < 0 {
			e.openRect(i, e.f.y, false)
		}
	}
	return nil
}

// openRect starts the rect of open box i at height y of the flow;
// cont marks a continuation on a new page, which has no top border.
func (e *engine) openRect(i int, y float32, cont bool) {
	b := &e.f.open[i]
	st := &e.t.styles.list[b.style]
	r := Rect{X: b.x, Y: e.f.top + y, W: b.w, Node: b.node, Style: b.style, Border: st.Border}
	if cont {
		r.Border.Top = 0
	}
	b.rect = len(e.f.out.rects)
	e.f.out.rects = append(e.f.out.rects, r)
}

func (e *engine) advance(h float32) {
	e.f.y = min(e.f.y+h, e.f.ch)
	e.f.used = true
}

func (e *engine) emitPage() error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	s := &e.pageS
	e.page.Frags, e.page.Rects, e.page.Images, e.page.text = s.frags, s.rects, s.images, s.text
	return e.emit(&e.page)
}

// newPage emits the current page and starts the next. Pending margins
// are dropped: margins at an unforced break are truncated
// (CSS Fragmentation 3 §5.2). Boxes still open end at the bottom of the
// page, without their bottom border, and continue on the next page.
func (e *engine) newPage() error {
	for _, b := range e.f.open {
		if b.rect >= 0 {
			rc := &e.f.out.rects[b.rect]
			rc.H = e.f.top + e.f.ch - rc.Y
			rc.Border.Bottom = 0
		}
	}
	if err := e.emitPage(); err != nil {
		return err
	}
	e.page.Number++
	e.pageS.reset()
	e.f.y, e.f.used, e.f.marginPos, e.f.marginNeg = 0, false, 0, 0
	for i := range e.f.open {
		if e.f.open[i].rect >= 0 {
			e.openRect(i, 0, true)
		}
	}
	return nil
}

// ---- cell surfaces ----

func (e *engine) getSurface() *surface {
	if n := len(e.free); n > 0 {
		s := e.free[n-1]
		e.free = e.free[:n-1]
		s.reset()
		return s
	}
	return new(surface)
}

func (e *engine) putSurface(s *surface) { e.free = append(e.free, s) }

// layoutCell lays out the content of cell id, w points wide with its
// left edge at x, on a surface of its own, and returns the surface and
// the content's height.
func (e *engine) layoutCell(id NodeID, x, w float32) (*surface, float32, error) {
	s := e.getSurface()
	saved := e.f
	e.f = flow{out: s, ch: unbounded, open: saved.open[len(saved.open):]}
	err := e.children(id, x, w)
	// Margins inside a cell stay inside it: a cell is a block formatting
	// context (CSS 2.2 §9.4.1).
	h := max(e.f.y+e.f.marginPos+e.f.marginNeg, e.f.y)
	e.f = saved
	return s, h, err
}

// paste copies the part of src between heights from and to onto the
// current surface, moved down by dy. Rects crossing the part's edges are
// cut, and lose their border on the cut side.
func (e *engine) paste(src *surface, from, to, dy float32) {
	out := e.f.out
	for i := range src.rects {
		r := src.rects[i]
		top, bot := r.Y, r.Y+r.H
		if bot <= from+epsilon || top >= to-epsilon {
			continue
		}
		if top < from {
			top, r.Border.Top = from, 0
		}
		if bot > to {
			bot, r.Border.Bottom = to, 0
		}
		r.Y, r.H = top+dy, bot-top
		out.rects = append(out.rects, r)
	}
	for _, im := range src.images {
		if im.Y < from-epsilon || im.Y >= to-epsilon {
			continue
		}
		im.Y += dy
		out.images = append(out.images, im)
	}
	for i := range src.frags {
		f := src.frags[i]
		if f.top < from-epsilon || f.top >= to-epsilon {
			continue
		}
		text := src.text[f.off : f.off+f.n]
		f.off = uint32(len(out.text))
		out.text = append(out.text, text...)
		f.Y += dy
		f.top += dy
		out.frags = append(out.frags, f)
	}
}

// minImageWidth is the narrowest an image becomes when a table's
// columns are sized: narrower columns shrink it, wider ones let it
// grow to its natural width.
const minImageWidth = 36

// image places the image of element id, w points wide at most, with its
// left edge at x. It is shrunk, keeping its proportions, to fit the
// width and the page's content height, and it moves to the next page
// rather than being split.
func (e *engine) image(id NodeID, st *Style, x, w float32) error {
	info := &e.t.images[e.t.nodes[id].aux]
	iw, ih := info.w, info.h
	maxH := e.spec.Height - e.spec.Margin.Top - e.spec.Margin.Bottom
	if scale := min(1, w/iw, maxH/ih); scale < 1 {
		iw, ih = iw*scale, ih*scale
	}
	if err := e.begin(); err != nil {
		return err
	}
	if e.f.paged && e.f.used && e.f.y+ih > e.f.ch+epsilon {
		if err := e.newPage(); err != nil {
			return err
		}
	}
	// Horizontal position: by the text alignment, like a line holding
	// only the image.
	free := w - iw
	var off float32
	rtl := st.Direction == DirRTL
	switch st.Align {
	case AlignCenter:
		off = free / 2
	case AlignRight:
		off = free
	case AlignEnd:
		if !rtl {
			off = free
		}
	case AlignStart, AlignJustify:
		if rtl {
			off = free
		}
	}
	e.f.out.images = append(e.f.out.images, PlacedImage{X: x + off, Y: e.f.top + e.f.y, W: iw, H: ih, Ref: info.ref, Node: id})
	e.advance(ih)
	if !e.f.paged {
		e.f.out.cuts = append(e.f.out.cuts, e.f.y)
	}
	return nil
}
