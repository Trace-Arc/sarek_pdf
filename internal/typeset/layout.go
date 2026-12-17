package typeset

import (
	"context"
	"fmt"
	"math"
	"sync"
	"unicode/utf8"
)

// PageSpec is the page geometry in points.
type PageSpec struct {
	Width, Height float32
	Margin        Edges
}

// Fragment is a run of text in one style, placed on a page. Coordinates
// are in points from the top-left corner of the page, y growing
// downwards; Y is the baseline.
type Fragment struct {
	X, Y  float32
	Width float32 // advance of the run, including justification
	// WordSpacing is the extra advance added to every space character of
	// the run by justification.
	WordSpacing float32
	Style       StyleID
	off, n      uint32 // text span in the page's text buffer
}

// Page is one laid-out page. A Page passed to the Layout callback is
// reused for the next page: the callback must finish with it (or copy
// what it needs) before returning.
type Page struct {
	Number        int // 1-based
	Width, Height float32
	Frags         []Fragment
	text          []byte
}

// Text returns the text of a fragment of this page. The slice is only
// valid during the Layout callback.
func (p *Page) Text(f *Fragment) []byte { return p.text[f.off : f.off+f.n] }

// Layout lays out t on pages of the given geometry and calls emit with
// each page in order as soon as the page is complete. It returns the
// first error from the tree, the context, or emit. An empty tree yields
// one empty page.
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
	if err := e.block(t.Root(), spec.Margin.Left, e.cw); err != nil {
		return err
	}
	if e.used || e.page.Number == 1 {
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

type itemKind uint8

const (
	itWord itemKind = iota
	itSpace
	itTab
	itNewline
)

// item is one unit of inline content: a word (or the part of a word
// between break opportunities), a space run, a tab or a forced line feed.
type item struct {
	w     float32 // advance in points; tabs are resolved per line
	off   uint32  // word: start in Tree.text
	n     uint32  // word: byte length; space: number of spaces
	style StyleID
	kind  itemKind
	// glue marks a word that may start a new line with no space before
	// it: the break opportunity after a hyphen or a zero width space.
	glue bool
	// collapsible marks a space left by white space collapsing; it is
	// removed at the start and end of a line (CSS Text 3 §4.1.2).
	collapsible bool
}

type line struct {
	start, end   int32 // items
	spaces       int32 // space characters, for justification
	width        float32
	indent       float32
	above, below float32 // extent above and below the baseline
	last         bool    // ends the paragraph or a forced line: never justified
}

// engine holds the state of one layout. Engines are pooled, so the
// scratch slices are reused and a warm layout allocates almost nothing.
type engine struct {
	ctx  context.Context
	t    *Tree
	spec PageSpec
	emit func(*Page) error

	cw, ch float32 // content area size
	y      float32 // used height of the current page's content area
	used   bool    // something was placed on the current page
	// Pending adjoining vertical margins, collapsed as they arrive
	// (CSS 2.2 §8.3.1): the largest positive and the most negative.
	marginPos, marginNeg float32
	forceBreak           bool

	page      Page
	items     []item
	lines     []line
	lastSpace bool // the previous inline content ended in collapsible space
}

var enginePool = sync.Pool{New: func() any { return new(engine) }}

func (e *engine) reset(ctx context.Context, t *Tree, spec PageSpec, emit func(*Page) error) {
	e.ctx, e.t, e.spec, e.emit = ctx, t, spec, emit
	e.cw = spec.Width - spec.Margin.Left - spec.Margin.Right
	e.ch = spec.Height - spec.Margin.Top - spec.Margin.Bottom
	e.y, e.used, e.marginPos, e.marginNeg, e.forceBreak = 0, false, 0, 0, false
	e.page = Page{Number: 1, Width: spec.Width, Height: spec.Height,
		Frags: e.page.Frags[:0], text: e.page.text[:0]}
}

// release returns the engine to the pool, dropping references to the
// caller's data and any buffer grown unusually large by one document.
func (e *engine) release() {
	e.ctx, e.t, e.emit = nil, nil, nil
	const keep = 1 << 16
	if cap(e.items) > keep {
		e.items = nil
	}
	if cap(e.lines) > keep {
		e.lines = nil
	}
	if cap(e.page.Frags) > keep {
		e.page.Frags = nil
	}
	if cap(e.page.text) > keep*16 {
		e.page.text = nil
	}
	enginePool.Put(e)
}

// ---- block flow ----

func (e *engine) block(id NodeID, x, w float32) error {
	t := e.t
	n := &t.nodes[id]
	st := &t.styles.list[n.style]
	if st.BreakBefore == BreakPage {
		e.forceBreak = true
	}
	e.margin(st.Margin.Top)
	x += st.Margin.Left + st.Padding.Left
	w -= st.Margin.Left + st.Margin.Right + st.Padding.Left + st.Padding.Right
	if w < 0 {
		w = 0
	}
	if st.Padding.Top > 0 { // padding separates the margins of a box and its first child
		if err := e.begin(); err != nil {
			return err
		}
		e.advance(st.Padding.Top)
	}
	first := true
	for c := n.first; c != NoNode; {
		switch t.display(c) {
		case None:
			c = t.nodes[c].next
		case Block:
			if err := e.block(c, x, w); err != nil {
				return err
			}
			c, first = t.nodes[c].next, false
		default:
			// Consecutive inline children form one paragraph, an
			// anonymous block box (CSS 2.2 §9.2.1.1).
			end := c
			for end != NoNode && t.display(end) != Block {
				end = t.nodes[end].next
			}
			var indent float32
			if first {
				indent = st.Indent
			}
			if err := e.paragraph(n.style, c, end, x, w, indent); err != nil {
				return err
			}
			c, first = end, false
		}
	}
	if st.Padding.Bottom > 0 {
		if err := e.begin(); err != nil {
			return err
		}
		e.advance(st.Padding.Bottom)
	}
	e.margin(st.Margin.Bottom)
	if st.BreakAfter == BreakPage {
		e.forceBreak = true
	}
	return nil
}

func (e *engine) margin(m float32) {
	if m > e.marginPos {
		e.marginPos = m
	} else if m < e.marginNeg {
		e.marginNeg = m
	}
}

// begin is called before content is placed: it takes a pending forced
// page break and applies the pending collapsed margin.
func (e *engine) begin() error {
	if e.forceBreak {
		e.forceBreak = false
		if e.used {
			// Margins after a forced break are kept (CSS Fragmentation 3 §5.2).
			pos, neg := e.marginPos, e.marginNeg
			if err := e.newPage(); err != nil {
				return err
			}
			e.marginPos, e.marginNeg = pos, neg
		}
	}
	e.y += e.marginPos + e.marginNeg
	if e.y < 0 {
		e.y = 0
	}
	e.marginPos, e.marginNeg = 0, 0
	return nil
}

func (e *engine) advance(h float32) {
	e.y = min(e.y+h, e.ch)
	e.used = true
}

func (e *engine) emitPage() error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	return e.emit(&e.page)
}

// newPage emits the current page and starts the next. Pending margins
// are dropped: margins at an unforced break are truncated
// (CSS Fragmentation 3 §5.2).
func (e *engine) newPage() error {
	if err := e.emitPage(); err != nil {
		return err
	}
	e.page.Number++
	e.page.Frags = e.page.Frags[:0]
	e.page.text = e.page.text[:0]
	e.y, e.used, e.marginPos, e.marginNeg = 0, false, 0, 0
	return nil
}

// ---- inline content ----

func (e *engine) paragraph(block StyleID, first, end NodeID, x, w, indent float32) error {
	e.items = e.items[:0]
	e.lastSpace = true // white space at the start of a paragraph collapses away
	for c := first; c != end; c = e.t.nodes[c].next {
		e.collect(c)
	}
	if len(e.items) == 0 {
		return nil
	}
	e.breakLines(block, w, indent)
	if len(e.lines) == 0 { // only collapsible white space
		return nil
	}
	if err := e.begin(); err != nil {
		return err
	}
	return e.place(block, x, w)
}

// collect appends the inline content of a node to e.items. Blocks
// nested inside inline elements are flattened into the line.
func (e *engine) collect(id NodeID) {
	n := &e.t.nodes[id]
	if n.kind == textNode {
		e.addText(n.style, e.t.text[n.off:n.off+n.n], n.off)
		return
	}
	if e.t.styles.list[n.style].Display == None {
		return
	}
	for c := n.first; c != NoNode; c = e.t.nodes[c].next {
		e.collect(c)
	}
}

// isSpace reports document white space (CSS Text 3 §4).
func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

func (e *engine) addText(sid StyleID, b []byte, base uint32) {
	st := &e.t.styles.list[sid]
	face := e.t.faces[st.Face]
	ws := st.WhiteSpace
	spaceW := face.ascii[' '] * st.Size
	for i := 0; i < len(b); {
		c := b[i]
		if isSpace(c) {
			if ws.collapses() {
				// Any run of white space, line feeds included, becomes at
				// most one space, even across element boundaries.
				if !e.lastSpace {
					e.items = append(e.items, item{kind: itSpace, style: sid, w: spaceW, n: 1, collapsible: true})
					e.lastSpace = true
				}
				i++
				continue
			}
			e.lastSpace = false
			switch {
			case c == '\n' || c == '\r':
				e.items = append(e.items, item{kind: itNewline, style: sid})
				i++
				if c == '\r' && i < len(b) && b[i] == '\n' {
					i++
				}
			case c == '\t':
				e.items = append(e.items, item{kind: itTab, style: sid})
				i++
			default:
				j := i
				for j < len(b) && (b[j] == ' ' || b[j] == '\f') {
					j++
				}
				k := uint32(j - i)
				e.items = append(e.items, item{kind: itSpace, style: sid, w: float32(k) * spaceW, n: k})
				i = j
			}
			continue
		}
		e.lastSpace = false
		start, glue := i, false
		for i < len(b) && !isSpace(b[i]) {
			r, sz := rune(b[i]), 1
			if r >= utf8.RuneSelf {
				r, sz = utf8.DecodeRune(b[i:])
			}
			i += sz
			// Break opportunities inside a word (Unicode UAX #14): after
			// a hyphen between letters (not before a digit, as in "-5"
			// or "1-2"), and after a zero width space.
			if i < len(b) && !isSpace(b[i]) &&
				(r == zwsp || (r == '-' && i-sz > start && !isDigit(b[i]))) {
				e.word(sid, face, st.Size, base+uint32(start), b[start:i], glue)
				start, glue = i, true
			}
		}
		e.word(sid, face, st.Size, base+uint32(start), b[start:i], glue)
	}
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (e *engine) word(sid StyleID, f *Face, size float32, off uint32, b []byte, glue bool) {
	e.items = append(e.items, item{kind: itWord, style: sid, off: off, n: uint32(len(b)),
		w: f.width(b) * size, glue: glue})
}

// tabEnd returns the position after a tab starting at x: the next tab
// stop, every 8 spaces of the tab's font (CSS Text 3 §6.2).
func (e *engine) tabEnd(it *item, x float32) float32 {
	st := &e.t.styles.list[it.style]
	stop := 8 * e.t.faces[st.Face].ascii[' '] * st.Size
	if stop <= 0 {
		return x
	}
	return float32(math.Floor(float64(x/stop)+epsilon)+1) * stop
}

func (e *engine) step(it *item, x float32) float32 {
	if it.kind == itTab {
		return e.tabEnd(it, x)
	}
	return x + it.w
}

// breakLines splits e.items into e.lines of at most w points, breaking
// at the last opportunity before the overflowing word. A word with no
// opportunity before it overflows its line rather than being split.
func (e *engine) breakLines(block StyleID, w, indent float32) {
	e.lines = e.lines[:0]
	items := e.items
	start, bp, words := 0, -1, 0
	x, lineIndent := indent, indent
	for i := 0; i < len(items); i++ {
		it := &items[i]
		wraps := e.t.styles.list[it.style].WhiteSpace.wraps()
		switch it.kind {
		case itNewline:
			e.closeLine(block, start, i, lineIndent, true, true)
			start, bp, words, x, lineIndent = i+1, -1, 0, 0, 0
		case itSpace, itTab:
			if words == 0 && it.collapsible {
				continue
			}
			if wraps && i > start {
				bp = i
			}
			x = e.step(it, x)
		case itWord:
			if it.glue && wraps && i > start {
				bp = i
			}
			if bp > start && x+it.w > w+epsilon {
				next := bp
				if items[bp].kind != itWord {
					next = bp + 1 // the space at the break is dropped
				}
				e.closeLine(block, start, bp, lineIndent, false, false)
				start, bp, lineIndent = next, -1, 0
				// Re-measure the words carried to the new line. They lie
				// after the last break opportunity, so there are few.
				x, words = 0, 0
				for j := start; j < i; j++ {
					if items[j].collapsible && words == 0 {
						continue
					}
					x = e.step(&items[j], x)
					if items[j].kind == itWord {
						words++
					}
				}
			}
			x += it.w
			words++
		}
	}
	if start < len(items) {
		e.closeLine(block, start, len(items), lineIndent, true, false)
	}
}

// closeLine records items[start:end] as a line. feed is set when the
// line ends at a preserved line feed, which keeps even an empty line.
func (e *engine) closeLine(block StyleID, start, end int, indent float32, last, feed bool) {
	items := e.items
	for start < end && items[start].collapsible {
		start++
	}
	for end > start && items[end-1].collapsible {
		end--
	}
	if start == end && !feed {
		return
	}
	ln := line{start: int32(start), end: int32(end), indent: indent, last: last}
	// The block's own font sets the minimum line height (the strut,
	// CSS 2.2 §10.8.1); every run on the line can extend it.
	ln.above, ln.below = e.strut(block)
	x := indent
	prev := StyleID(math.MaxUint32)
	for i := start; i < end; i++ {
		it := &items[i]
		x = e.step(it, x)
		if it.kind == itSpace {
			ln.spaces += int32(it.n)
		}
		if it.style != prev {
			prev = it.style
			a, b := e.strut(it.style)
			ln.above, ln.below = max(ln.above, a), max(ln.below, b)
		}
	}
	ln.width = x - indent
	e.lines = append(e.lines, ln)
}

// strut returns the extent above and below the baseline of a line of
// text in style sid: the font's ascent and descent plus half the
// leading each (CSS 2.2 §10.8.1).
func (e *engine) strut(sid StyleID) (above, below float32) {
	st := &e.t.styles.list[sid]
	m := &e.t.faces[st.Face].m
	a, d := m.Ascent*st.Size, -m.Descent*st.Size
	lh := st.LineHeight * st.Size
	if st.LineHeight == 0 {
		lh = (m.Ascent - m.Descent + m.LineGap) * st.Size
	}
	half := (lh - a - d) / 2
	return a + half, d + half
}

// ---- pagination ----

// place puts e.lines on pages, keeping at least `orphans` lines of the
// paragraph at the bottom of a page and `widows` lines at the top of the
// next (CSS Fragmentation 3 §3.3).
func (e *engine) place(block StyleID, x, w float32) error {
	st := &e.t.styles.list[block]
	n := len(e.lines)
	orphans, widows := st.orphans(), st.widows()
	if st.BreakInside == BreakAvoid {
		orphans, widows = n, n
	}
	for i := 0; i < n; {
		fit, h := 0, e.y
		for j := i; j < n; j++ {
			h += e.lines[j].above + e.lines[j].below
			if h > e.ch+epsilon {
				break
			}
			fit++
		}
		if fit == n-i {
			e.emitLines(st, i, n, x, w)
			return nil
		}
		b := fit
		if n-(i+b) < widows {
			b = n - i - widows
		}
		if b < orphans {
			b = 0
		}
		if b <= 0 && !e.used {
			// The page is empty and the rules cannot be met: place what
			// fits, at least one line, so layout always progresses.
			b = max(fit, 1)
		}
		if b > 0 {
			e.emitLines(st, i, i+b, x, w)
			i += b
		}
		if err := e.newPage(); err != nil {
			return err
		}
	}
	return nil
}

func (e *engine) emitLines(block *Style, from, to int, x0, w float32) {
	for li := from; li < to; li++ {
		ln := &e.lines[li]
		free := w - ln.indent - ln.width
		var off, ws float32
		switch block.Align {
		case AlignEnd:
			off = free
		case AlignCenter:
			off = free / 2
		case AlignJustify:
			if !ln.last && ln.spaces > 0 && free > 0 {
				ws = free / float32(ln.spaces)
			}
		}
		if off < 0 { // an overflowing line starts at the start edge
			off = 0
		}
		baseline := e.spec.Margin.Top + e.y + ln.above
		x, extra := ln.indent, float32(0)
		cur := -1
		for i := ln.start; i < ln.end; i++ {
			it := &e.items[i]
			if it.kind == itTab {
				x = e.tabEnd(it, x)
				cur = -1 // text after a tab starts a new run at the tab stop
				continue
			}
			if cur < 0 || e.page.Frags[cur].Style != it.style {
				e.page.Frags = append(e.page.Frags, Fragment{X: x0 + off + x + extra, Y: baseline,
					Style: it.style, WordSpacing: ws, off: uint32(len(e.page.text))})
				cur = len(e.page.Frags) - 1
			}
			f := &e.page.Frags[cur]
			adv := it.w
			if it.kind == itWord {
				e.page.text = append(e.page.text, e.t.text[it.off:it.off+it.n]...)
			} else {
				for k := uint32(0); k < it.n; k++ {
					e.page.text = append(e.page.text, ' ')
				}
				extra += ws * float32(it.n)
				adv += ws * float32(it.n)
			}
			x += it.w
			f.Width += adv
			f.n = uint32(len(e.page.text)) - f.off
		}
		e.y += ln.above + ln.below
		e.used = true
	}
}
