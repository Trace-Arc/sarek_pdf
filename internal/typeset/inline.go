package typeset

import (
	"math"
	"unicode"
	"unicode/utf8"

	"github.com/Trace-Arc/sarek_pdf/internal/bidi"
)

type itemKind uint8

const (
	itWord itemKind = iota
	itSpace
	itTab
	itNewline
)

// item is one unit of inline content: a word (or the part of a word
// between break opportunities or direction changes), a space run, a tab
// or a forced line feed.
type item struct {
	w     float32 // advance in points; tabs are resolved per line
	off   uint32  // word: start in Tree.text
	n     uint32  // word: byte length; space: number of spaces
	style StyleID
	node  NodeID // the text node the item comes from
	kind  itemKind
	level uint8 // bidi embedding level, when the paragraph has levels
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

// lineRun is a part of a line in one style and one direction, for
// reordering a line with right-to-left text.
type lineRun struct {
	start, end int32 // items
	level      uint8
}

// ---- collecting and measuring ----

func (e *engine) paragraph(block StyleID, first, end NodeID, x, w, indent float32) error {
	if !e.collectParagraph(block, first, end) {
		return e.err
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

// collectParagraph fills e.items with the measured inline content of
// the nodes first up to end, resolving the direction of its text. It
// reports whether there is anything to lay out.
func (e *engine) collectParagraph(block StyleID, first, end NodeID) bool {
	e.items = e.items[:0]
	e.lastSpace = true // white space at the start of a paragraph collapses away
	for c := first; c != end; c = e.t.nodes[c].next {
		e.collect(c)
	}
	if len(e.items) == 0 || e.err != nil {
		return false
	}
	e.resolveLevels(e.t.styles.list[block].Direction)
	e.measure()
	return e.err == nil
}

// collect appends the inline content of a node to e.items. Blocks
// nested inside inline elements are flattened into the line.
func (e *engine) collect(id NodeID) {
	n := &e.t.nodes[id]
	if n.kind == textNode {
		from := len(e.items)
		e.addText(n.style, e.t.text[n.off:n.off+n.n], n.off)
		for i := from; i < len(e.items); i++ {
			e.items[i].node = id
		}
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
	ws := st.WhiteSpace
	for i := 0; i < len(b); {
		c := b[i]
		if isSpace(c) {
			if ws.collapses() {
				// Any run of white space, line feeds included, becomes at
				// most one space, even across element boundaries.
				if !e.lastSpace {
					e.items = append(e.items, item{kind: itSpace, style: sid, n: 1, collapsible: true})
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
				e.items = append(e.items, item{kind: itSpace, style: sid, n: uint32(j - i)})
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
			// or "1-2"), after a zero width space, and in Thai and Lao,
			// which write no spaces between words, before a leading vowel
			// (it always starts a syllable).
			if i < len(b) && !isSpace(b[i]) &&
				(r == zwsp || (r == '-' && i-sz > start && !isDigit(b[i])) ||
					(isSEAsian(r) && leadingVowel(b[i:]))) {
				e.items = append(e.items, item{kind: itWord, style: sid, off: base + uint32(start),
					n: uint32(i - start), glue: glue})
				start, glue = i, true
			}
		}
		e.items = append(e.items, item{kind: itWord, style: sid, off: base + uint32(start),
			n: uint32(i - start), glue: glue})
	}
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isSEAsian reports Thai and Lao letters: scripts written without spaces
// between words.
func isSEAsian(r rune) bool { return r >= 0x0E01 && r <= 0x0EFF }

// leadingVowel reports whether b starts with a Thai or Lao vowel written
// before its consonant.
func leadingVowel(b []byte) bool {
	r, _ := utf8.DecodeRune(b)
	return (r >= 0x0E40 && r <= 0x0E44) || (r >= 0x0EC0 && r <= 0x0EC4)
}

// attaches reports characters a line never starts with: marks, variation
// selectors, joiners, and the Thai and Lao vowels written after their
// consonant.
func attaches(r rune) bool {
	return unicode.In(r, unicode.Mn, unicode.Me) || (r >= 0xFE00 && r <= 0xFE0F) || r == 0x200D ||
		r == 0x0E30 || r == 0x0E32 || r == 0x0E33 || r == 0x0E45 ||
		r == 0x0EB0 || r == 0x0EB2 || r == 0x0EB3
}

// breaksAnywhere reports a word that may break between characters when
// it is too long for a line: by its style, or because it is Thai or Lao,
// whose words are not separated.
func (e *engine) breaksAnywhere(it *item) bool {
	st := &e.t.styles.list[it.style]
	if !st.WhiteSpace.wraps() {
		return false
	}
	if st.BreakWords {
		return true
	}
	b := e.t.text[it.off : it.off+it.n]
	for i := 0; i < len(b); {
		r, sz := utf8.DecodeRune(b[i:])
		if isSEAsian(r) {
			return true
		}
		i += sz
	}
	return false
}

// resolveLevels runs the Unicode Bidirectional Algorithm (UAX #9) over
// the paragraph when it has right-to-left text or a right-to-left base
// direction, gives every item its embedding level, and splits words
// whose characters have different levels. Text of the left-to-right
// scripts alone skips all of this.
func (e *engine) resolveLevels(dir Direction) {
	e.levels, e.paraLevel = false, 0
	if dir != DirRTL && e.plain() {
		return
	}
	text := e.t.text
	rs := e.runes[:0]
	for i := range e.items {
		it := &e.items[i]
		switch it.kind {
		case itWord:
			for _, r := range string(text[it.off : it.off+it.n]) {
				rs = append(rs, r)
			}
		case itSpace:
			for k := uint32(0); k < it.n; k++ {
				rs = append(rs, ' ')
			}
		case itTab:
			rs = append(rs, '\t')
		case itNewline:
			rs = append(rs, '\n')
		}
	}
	e.runes = rs
	p := bidi.Resolve(rs, bidi.Direction(dir))
	e.levels, e.paraLevel = true, p.Level
	out := e.split[:0]
	k := 0 // rune index
	for _, it := range e.items {
		switch it.kind {
		case itWord:
			b := text[it.off : it.off+it.n]
			start, lv := 0, p.Levels[k]
			for i := 0; i < len(b); {
				_, sz := utf8.DecodeRune(b[i:])
				if l := p.Levels[k]; l != lv {
					part := it
					part.n, part.level = uint32(i-start), lv
					out = append(out, part)
					it.off += uint32(i - start)
					it.glue = false // no break opportunity at a direction change
					start, lv = i, l
				}
				i += sz
				k++
			}
			it.n, it.level = uint32(len(b)-start), lv
		case itSpace:
			it.level = p.Levels[k]
			k += int(it.n)
		default:
			it.level = p.Level // segment and paragraph separators (L1)
			k++
		}
		out = append(out, it)
	}
	e.split = e.items[:0]
	e.items = out
}

// plain reports whether all the words of the paragraph are in scripts
// laid out left to right with no bidi processing.
func (e *engine) plain() bool {
	text := e.t.text
	for i := range e.items {
		it := &e.items[i]
		if it.kind != itWord {
			continue
		}
		b := text[it.off : it.off+it.n]
		for j := 0; j < len(b); {
			if b[j] < 0xD6 { // a byte below the encoding of U+0590
				j++
				continue
			}
			r, sz := utf8.DecodeRune(b[j:])
			if !bidi.PlainRune(r) {
				return false
			}
			j += sz
		}
	}
	return true
}

// measure sets the advance of every word and space item. Words are
// measured once per layout for each face and direction.
func (e *engine) measure() {
	text := e.t.text
	for i := range e.items {
		it := &e.items[i]
		st := &e.t.styles.list[it.style]
		switch it.kind {
		case itSpace:
			it.w = float32(it.n) * e.t.faces[st.Face].Metrics().Space * st.Size
		case itWord:
			k := 2*int(st.Face) + int(it.level&1)
			m := e.widths[k]
			b := text[it.off : it.off+it.n]
			w, ok := m[string(b)]
			if !ok {
				var err error
				w, err = e.t.faces[st.Face].Measure(b, it.level&1 == 1)
				if err != nil {
					if e.err == nil {
						e.err = err
					}
					return
				}
				if !finite(w) || w < 0 {
					w = 0
				}
				if m == nil {
					m = make(cache)
					e.widths[k] = m
				}
				m[string(b)] = w
			}
			it.w = w * st.Size
		}
	}
}

// tabEnd returns the position after a tab starting at x: the next tab
// stop, every 8 spaces of the tab's font (CSS Text 3 §6.2).
func (e *engine) tabEnd(it *item, x float32) float32 {
	st := &e.t.styles.list[it.style]
	stop := 8 * e.t.faces[st.Face].Metrics().Space * st.Size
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

// ---- line breaking ----

// breakLines splits e.items into e.lines of at most w points, breaking
// at the last opportunity before the overflowing word. A word with no
// opportunity before it overflows its line rather than being split.
func (e *engine) breakLines(block StyleID, w, indent float32) {
	e.lines = e.lines[:0]
	e.breakLongWords(w)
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

// breakLongWords splits every word wider than w whose style allows it
// into pieces that fit, with a break opportunity between them. Marks
// stay with the character before them.
func (e *engine) breakLongWords(w float32) {
	long := false
	for i := range e.items {
		it := &e.items[i]
		if it.kind == itWord && it.w > w+epsilon && e.breaksAnywhere(it) {
			long = true
			break
		}
	}
	if !long || w <= 0 {
		return
	}
	text := e.t.text
	out := e.split[:0]
	for _, it := range e.items {
		st := &e.t.styles.list[it.style]
		if it.kind != itWord || it.w <= w+epsilon || !e.breaksAnywhere(&it) {
			out = append(out, it)
			continue
		}
		b := text[it.off : it.off+it.n]
		rtl := it.level&1 == 1
		face, size := e.t.faces[st.Face], st.Size
		start, ok := 0, 0 // where the current piece starts; the last place it may end
		for i := 0; i < len(b); {
			r, sz := utf8.DecodeRune(b[i:])
			// Never break before a character that attaches to the one
			// before it.
			if i > start && !attaches(r) {
				ok = i
			}
			if ok > start {
				if pw, err := face.Measure(b[start:i+sz], rtl); err == nil && pw*size > w+epsilon {
					piece := it
					piece.off, piece.n = it.off+uint32(start), uint32(ok-start)
					piece.w = e.measureWord(it.style, b[start:ok], rtl)
					piece.glue = it.glue || start > 0
					out = append(out, piece)
					start = ok
				}
			}
			i += sz
		}
		piece := it
		piece.off, piece.n = it.off+uint32(start), uint32(len(b)-start)
		piece.w = e.measureWord(it.style, b[start:], rtl)
		piece.glue = it.glue || start > 0
		out = append(out, piece)
	}
	e.split = e.items[:0]
	e.items = out
}

// measureWord returns the advance of text in style sid, through the
// word cache.
func (e *engine) measureWord(sid StyleID, b []byte, rtl bool) float32 {
	st := &e.t.styles.list[sid]
	k := 2 * int(st.Face)
	if rtl {
		k++
	}
	m := e.widths[k]
	if w, ok := m[string(b)]; ok {
		return w * st.Size
	}
	w, err := e.t.faces[st.Face].Measure(b, rtl)
	if err != nil {
		if e.err == nil {
			e.err = err
		}
		return 0
	}
	if !finite(w) || w < 0 {
		w = 0
	}
	if m == nil {
		m = make(cache)
		e.widths[k] = m
	}
	m[string(b)] = w
	return w * st.Size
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
	m := e.t.faces[st.Face].Metrics()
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
		fit, h := 0, e.f.y
		for j := i; j < n; j++ {
			h += e.lines[j].above + e.lines[j].below
			if h > e.f.ch+epsilon {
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
		if b <= 0 && !e.f.used {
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

// lineStart returns the offset of a line's content from the left edge
// of the block, and the extra advance of each space when it is
// justified.
func (e *engine) lineStart(block *Style, ln *line, w float32) (off, ws float32) {
	rtl := e.paraLevel&1 == 1
	free := w - ln.indent - ln.width
	switch block.Align {
	case AlignLeft:
	case AlignRight:
		off = free
	case AlignCenter:
		off = free / 2
	case AlignEnd:
		if !rtl {
			off = free
		}
	case AlignJustify:
		if !ln.last && ln.spaces > 0 && free > 0 {
			ws = free / float32(ln.spaces)
			free = 0
		}
		if rtl {
			off = free
		}
	default: // start
		if rtl {
			off = free
		}
	}
	if free < 0 { // an overflowing line overflows at its end side
		off = 0
		if rtl {
			off = free
		}
	}
	if !rtl {
		off += ln.indent // the indent is on the start side
	}
	return off, ws
}

func (e *engine) emitLines(block *Style, from, to int, x0, w float32) {
	out := e.f.out
	for li := from; li < to; li++ {
		ln := &e.lines[li]
		off, ws := e.lineStart(block, ln, w)
		top := e.f.top + e.f.y
		baseline := top + ln.above
		if e.levels {
			e.emitBidiLine(ln, x0+off, ln.indent, baseline, top, ws)
		} else {
			x, extra := ln.indent, float32(0)
			left := x0 + off - ln.indent
			cur := -1
			for i := ln.start; i < ln.end; i++ {
				it := &e.items[i]
				if it.kind == itTab {
					x = e.tabEnd(it, x)
					cur = -1 // text after a tab starts a new run at the tab stop
					continue
				}
				if cur < 0 || out.frags[cur].Style != it.style || out.frags[cur].Node != it.node {
					out.frags = append(out.frags, Fragment{X: left + x + extra, Y: baseline, top: top,
						Style: it.style, Node: it.node, WordSpacing: ws, off: uint32(len(out.text))})
					cur = len(out.frags) - 1
				}
				f := &out.frags[cur]
				adv := e.appendItem(it, ws)
				if it.kind == itSpace {
					extra += ws * float32(it.n)
				}
				x += it.w
				f.Width += adv
				f.n = uint32(len(out.text)) - f.off
			}
		}
		e.f.y += ln.above + ln.below
		e.f.used = true
		if !e.f.paged {
			out.cuts = append(out.cuts, e.f.y)
		}
	}
}

// appendItem appends the text of a word or space item to the surface
// and returns its advance with justification.
func (e *engine) appendItem(it *item, ws float32) float32 {
	out := e.f.out
	if it.kind == itWord {
		out.text = append(out.text, e.t.text[it.off:it.off+it.n]...)
		return it.w
	}
	for k := uint32(0); k < it.n; k++ {
		out.text = append(out.text, ' ')
	}
	return it.w + ws*float32(it.n)
}

// emitBidiLine places a line of a paragraph with right-to-left text. The
// line is cut into runs of one style and level, which are put in visual
// order (UAX #9 rules L1 and L2); each run's text stays in logical order
// for the shaper. left is the page x of the line's content; tab stops
// are measured from x0 before it, as when the line was broken.
func (e *engine) emitBidiLine(ln *line, left, x0, baseline, top, ws float32) {
	items := e.items
	// L1: white space at the end of the line takes the paragraph level.
	for i := ln.end - 1; i >= ln.start && items[i].kind != itWord; i-- {
		items[i].level = e.paraLevel
	}
	runs := e.runs[:0]
	hi, lowOdd := uint8(0), uint8(255)
	for i := ln.start; i < ln.end; i++ {
		it := &items[i]
		lv := it.level
		if n := len(runs); n > 0 && it.kind != itTab && items[i-1].kind != itTab &&
			runs[n-1].level == lv && items[runs[n-1].start].style == it.style && items[runs[n-1].start].node == it.node {
			runs[n-1].end = i + 1
			continue
		}
		runs = append(runs, lineRun{start: i, end: i + 1, level: lv})
		hi = max(hi, lv)
		if lv&1 == 1 {
			lowOdd = min(lowOdd, lv)
		}
	}
	// L2: from the highest level down to the lowest odd level, reverse
	// every sequence of runs at that level or higher.
	for l := hi; l >= lowOdd && l > 0; l-- {
		for k := 0; k < len(runs); {
			if runs[k].level < l {
				k++
				continue
			}
			end := k
			for end < len(runs) && runs[end].level >= l {
				end++
			}
			for a, b := k, end-1; a < b; a, b = a+1, b-1 {
				runs[a], runs[b] = runs[b], runs[a]
			}
			k = end
		}
	}
	e.runs = runs
	out := e.f.out
	x := float32(0)
	for _, r := range runs {
		if items[r.start].kind == itTab {
			x = e.tabEnd(&items[r.start], x0+x) - x0
			continue
		}
		f := Fragment{X: left + x, Y: baseline, top: top, Style: items[r.start].style, Node: items[r.start].node,
			WordSpacing: ws, RTL: r.level&1 == 1, off: uint32(len(out.text))}
		for i := r.start; i < r.end; i++ {
			f.Width += e.appendItem(&items[i], ws)
		}
		f.n = uint32(len(out.text)) - f.off
		out.frags = append(out.frags, f)
		x += f.Width
	}
}
