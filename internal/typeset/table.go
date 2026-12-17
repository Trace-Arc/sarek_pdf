package typeset

// Tables follow the separated borders model (CSS 2.2 §17.6.1): every
// cell is a box with its own background and border, and Spacing
// separates the cells from each other and from the table's edges.
//
// A table is as wide as its container. Columns sized in points or
// percent get that width (at least the narrowest their content allows);
// columns sized by content share the rest according to their content's
// narrowest and widest widths, in the manner of CSS 2.2 §17.5.2.2; when
// no column is sized by content, all columns grow in proportion to fill
// the table.
//
// Rows are laid out one at a time. A row that does not fit on the rest
// of a page moves to the next page; one taller than a page is split
// between lines of its cells, each cell drawn whole on every page. Header
// rows are repeated at the top of every page the table continues on.

// cellBox is one cell of a row being placed.
type cellBox struct {
	node  NodeID
	style StyleID
	x, w  float32 // border box
	s     *surface
	h     float32 // content height
	from  float32 // content already placed on earlier pages
}

// rowBox is a laid-out row.
type rowBox struct {
	cells []cellBox
}

// boxEdges returns the border plus padding of each side of a box.
func (e *engine) boxEdges(sid StyleID) (top, bottom, left, right float32) {
	st := &e.t.styles.list[sid]
	b, p := &st.Border, &st.Padding
	return b.Top + p.Top, b.Bottom + p.Bottom, b.Left + p.Left, b.Right + p.Right
}

// height returns the height of the rest of the row, from the content
// each cell has left.
func (e *engine) rowHeight(r *rowBox) float32 {
	var h float32
	for i := range r.cells {
		c := &r.cells[i]
		t, b, _, _ := e.boxEdges(c.style)
		h = max(h, t+c.h-c.from+b)
	}
	return h
}

func (e *engine) table(id NodeID, x, w float32) error {
	t := e.t
	n := &t.nodes[id]
	st := &t.styles.list[n.style]
	sp := st.Spacing
	cols := e.columns(id, w)
	// Left edge of each column, mirrored in a right-to-left table.
	colX := make([]float32, len(cols)+1)
	cx := x + sp
	for i, cw := range cols {
		colX[i] = cx
		cx += cw + sp
	}
	colX[len(cols)] = cx
	rtl := st.Direction == DirRTL

	var headers []rowBox
	defer func() {
		for _, h := range headers {
			e.freeRow(&h)
		}
	}()
	var headersH float32
	firstBody := true
	if err := e.begin(); err != nil {
		return err
	}
	// Whether the table starts at the top of the page: then moving its
	// first row to the next page gains nothing.
	atTop := e.f.y <= st.Border.Top+st.Padding.Top+epsilon
	e.advance(sp)
	for r := n.first; r != NoNode; r = t.nodes[r].next {
		d := t.display(r)
		if d == None {
			continue
		}
		row, err := e.layoutRow(r, cols, colX, sp, x, w, rtl)
		if err != nil {
			e.freeRow(&row)
			return err
		}
		if d == TableHeader {
			headers = append(headers, row)
			headersH += e.rowHeight(&row) + sp
			continue
		}
		if firstBody && e.f.paged {
			// Header rows go on the page of the first body row.
			need := headersH + e.rowHeight(&row)
			if !atTop && need > e.f.ch-e.f.y+epsilon && need <= e.f.ch-sp {
				if err := e.newPage(); err != nil {
					e.freeRow(&row)
					return err
				}
				e.advance(sp)
				atTop = true
			}
		}
		fresh := false
		if firstBody {
			firstBody, fresh = false, atTop
			for i := range headers {
				e.placeWhole(&headers[i])
				e.advance(sp)
			}
			if !e.f.paged || headersH > e.f.ch/2 {
				// Repeat headers only on pages with room for rows.
				for _, h := range headers {
					e.freeRow(&h)
				}
				headers, headersH = nil, 0
			}
		}
		err = e.placeRow(&row, headers, sp, fresh)
		e.freeRow(&row)
		if err != nil {
			return err
		}
		e.advance(sp)
	}
	if firstBody { // a table of header rows only
		for i := range headers {
			e.placeWhole(&headers[i])
			e.advance(sp)
		}
	}
	return nil
}

func (e *engine) freeRow(r *rowBox) {
	for _, c := range r.cells {
		if c.s != nil {
			e.putSurface(c.s)
		}
	}
	r.cells = nil
}

// layoutRow lays out the cells of row id.
func (e *engine) layoutRow(id NodeID, cols, colX []float32, sp, tx, tw float32, rtl bool) (rowBox, error) {
	t := e.t
	var row rowBox
	col := 0
	for c := t.nodes[id].first; c != NoNode; c = t.nodes[c].next {
		cn := &t.nodes[c]
		cst := &t.styles.list[cn.style]
		if cst.Display == None {
			continue
		}
		span := cst.colSpan()
		x := colX[col]
		w := colX[col+span] - sp - x
		if rtl { // mirror within the table's content box
			x = tx + tw - (x - tx) - w
		}
		col += span
		_, _, l, r := e.boxEdges(cn.style)
		s, h, err := e.layoutCell(c, x+l, max(w-l-r, 0))
		row.cells = append(row.cells, cellBox{node: c, style: cn.style, x: x, w: w, s: s, h: h})
		if err != nil {
			return row, err
		}
	}
	return row, nil
}

// placeWhole places the rest of a row at the current height, in one
// piece, aligning each cell's content vertically.
func (e *engine) placeWhole(r *rowBox) {
	h := e.rowHeight(r)
	e.placePiece(r, h, nil, true)
	e.advance(h)
	if !e.f.paged {
		e.f.out.cuts = append(e.f.out.cuts, e.f.y)
	}
}

// placePiece draws the cells of r, h points tall, at the current height:
// each cell's box and its content from c.from up to cuts[i] (all of it
// when cuts is nil).
func (e *engine) placePiece(r *rowBox, h float32, cuts []float32, align bool) {
	y := e.f.top + e.f.y
	for i := range r.cells {
		c := &r.cells[i]
		st := &e.t.styles.list[c.style]
		if st.decorated() || e.t.nodes[c.node].tracked {
			e.f.out.rects = append(e.f.out.rects, Rect{X: c.x, Y: y, W: c.w, H: h, Node: c.node, Style: c.style, Border: st.Border})
		}
		to := c.h
		if cuts != nil {
			to = cuts[i]
		}
		top, bottom, _, _ := e.boxEdges(c.style)
		dy := y + top - c.from
		if align {
			free := h - top - bottom - (to - c.from)
			switch st.VAlign {
			case VAlignMiddle:
				dy += free / 2
			case VAlignBottom:
				dy += free
			}
		}
		e.paste(c.s, c.from, to, dy)
		c.from = to
	}
}

// placeRow places a body row, splitting it between pages when it is
// taller than the space left and cannot move to the next page.
// fresh says that nothing but the table's top and header rows precedes
// the row on the page, so moving it to the next page gains no room.
func (e *engine) placeRow(r *rowBox, headers []rowBox, sp float32, fresh bool) error {
	if err := e.begin(); err != nil {
		return err
	}
	if !e.f.paged {
		e.placeWhole(r)
		return nil
	}
	var cuts []float32
	for {
		h := e.rowHeight(r)
		avail := e.f.ch - e.f.y
		if h <= avail+epsilon {
			e.placeWhole(r)
			return nil
		}
		if !fresh && h <= e.f.ch-e.headRoom(headers, sp)+epsilon {
			// The row fits on a page of its own: move it there.
			if err := e.breakTable(headers, sp); err != nil {
				return err
			}
			fresh = true
			continue
		}
		// Split: every cell takes the lines that fit.
		cuts = cuts[:0]
		progress := false
		var pieceH float32
		for i := range r.cells {
			c := &r.cells[i]
			top, bottom, _, _ := e.boxEdges(c.style)
			cut := e.cellCut(c, avail-top-bottom, false)
			cuts = append(cuts, cut)
			progress = progress || cut > c.from+epsilon
		}
		if !progress {
			if !fresh {
				if err := e.breakTable(headers, sp); err != nil {
					return err
				}
				fresh = true
				continue
			}
			// Not even one line fits on an empty page: place one line of
			// each cell anyway, so layout always progresses; what is left
			// of the row overflows the page if that is no line at all.
			done := true
			for i := range r.cells {
				c := &r.cells[i]
				cuts[i] = e.cellCut(c, 0, true)
				done = done && cuts[i] >= c.h
			}
			if done {
				e.placeWhole(r)
				return nil
			}
		}
		for i := range r.cells {
			c := &r.cells[i]
			top, bottom, _, _ := e.boxEdges(c.style)
			pieceH = max(pieceH, top+cuts[i]-c.from+bottom)
		}
		// The piece's cells reach down to the bottom of the page.
		pieceH = max(pieceH, avail)
		e.placePiece(r, pieceH, cuts, false)
		e.advance(pieceH)
		if err := e.breakTable(headers, sp); err != nil {
			return err
		}
		fresh = true
	}
}

// cellCut returns how far the content of c can be placed in room
// points: the end of the last line that fits, or all of it. With force,
// it returns the end of the first line at least.
func (e *engine) cellCut(c *cellBox, room float32, force bool) float32 {
	if c.h-c.from <= room+epsilon {
		return c.h
	}
	cut := c.from
	for _, y := range c.s.cuts {
		if y <= c.from+epsilon {
			continue
		}
		if y-c.from > room+epsilon {
			if force && cut == c.from {
				return y
			}
			break
		}
		cut = y
	}
	if force && cut == c.from {
		return c.h
	}
	return cut
}

// headRoom returns the height the header rows and spacing take at the
// top of a page the table continues on.
func (e *engine) headRoom(headers []rowBox, sp float32) float32 {
	h := sp
	for i := range headers {
		var rh float32
		for _, c := range headers[i].cells {
			t, b, _, _ := e.boxEdges(c.style)
			rh = max(rh, t+c.h+b)
		}
		h += rh + sp
	}
	return h
}

// breakTable starts a new page in the middle of a table and repeats its
// header rows.
func (e *engine) breakTable(headers []rowBox, sp float32) error {
	if err := e.newPage(); err != nil {
		return err
	}
	e.advance(sp)
	for i := range headers {
		r := headers[i]
		cells := append([]cellBox(nil), r.cells...) // placing consumes from
		for k := range cells {
			cells[k].from = 0
		}
		row := rowBox{cells: cells}
		e.placeWhole(&row)
		e.advance(sp)
	}
	return nil
}

// ---- column widths ----

// columns returns the width of each column of table id in a content box
// w points wide.
func (e *engine) columns(id NodeID, w float32) []float32 {
	t := e.t
	n := &t.nodes[id]
	spec := t.tables[n.aux].cols
	sp := t.styles.list[n.style].Spacing
	k := len(spec)
	mins, maxs := e.columnRanges(id)
	avail := max(w-sp*float32(k+1), 0)

	widths := make([]float32, k)
	var fixed, sumMin, sumMax float32
	autos := 0
	for i, c := range spec {
		switch {
		case c.Width == 0:
			autos++
			sumMin += mins[i]
			sumMax += maxs[i]
			continue
		case c.Percent:
			widths[i] = avail * c.Width / 100
		default:
			widths[i] = c.Width
		}
		widths[i] = max(widths[i], mins[i])
		fixed += widths[i]
	}
	rest := avail - fixed
	switch {
	case autos == 0:
		if rest > 0 && fixed > 0 {
			for i := range widths {
				widths[i] += rest * widths[i] / fixed
			}
		}
	case rest >= sumMax:
		for i, c := range spec {
			if c.Width != 0 {
				continue
			}
			if sumMax > 0 {
				widths[i] = maxs[i] + (rest-sumMax)*maxs[i]/sumMax
			} else {
				widths[i] = rest / float32(autos)
			}
		}
	case rest > sumMin:
		for i, c := range spec {
			if c.Width == 0 {
				widths[i] = mins[i] + (maxs[i]-mins[i])*(rest-sumMin)/(sumMax-sumMin)
			}
		}
	default: // too narrow: the table overflows its container
		for i, c := range spec {
			if c.Width == 0 {
				widths[i] = mins[i]
			}
		}
	}
	return widths
}

// columnRanges returns the narrowest and widest width of each column's
// content, cell border and padding included.
func (e *engine) columnRanges(id NodeID) (mins, maxs []float32) {
	t := e.t
	n := &t.nodes[id]
	k := len(t.tables[n.aux].cols)
	sp := t.styles.list[n.style].Spacing
	mins, maxs = make([]float32, k), make([]float32, k)
	type spanned struct {
		col, span int
		lo, hi    float32
	}
	var spans []spanned
	for r := n.first; r != NoNode; r = t.nodes[r].next {
		if t.display(r) == None {
			continue
		}
		col := 0
		for c := t.nodes[r].first; c != NoNode; c = t.nodes[c].next {
			cn := &t.nodes[c]
			cst := &t.styles.list[cn.style]
			if cst.Display == None {
				continue
			}
			lo, hi := e.intrinsic(c)
			_, _, l, rr := e.boxEdges(cn.style)
			lo, hi = lo+l+rr, hi+l+rr
			if s := cst.colSpan(); s > 1 {
				spans = append(spans, spanned{col, s, lo, hi})
				col += s
				continue
			}
			mins[col], maxs[col] = max(mins[col], lo), max(maxs[col], hi)
			col++
		}
	}
	// A cell spanning columns widens them evenly if they are too narrow
	// for it.
	for _, s := range spans {
		var lo, hi float32
		for i := s.col; i < s.col+s.span; i++ {
			lo, hi = lo+mins[i], hi+maxs[i]
		}
		gaps := sp * float32(s.span-1)
		if d := s.lo - gaps - lo; d > 0 {
			for i := s.col; i < s.col+s.span; i++ {
				mins[i] += d / float32(s.span)
			}
		}
		if d := s.hi - gaps - hi; d > 0 {
			for i := s.col; i < s.col+s.span; i++ {
				maxs[i] += d / float32(s.span)
			}
		}
	}
	for i := range maxs {
		maxs[i] = max(maxs[i], mins[i])
	}
	return mins, maxs
}

// intrinsic returns the narrowest width the content of block container
// id can take without overflowing (its longest unbreakable piece) and
// its widest (every paragraph on one line) (CSS Sizing 3 §5).
func (e *engine) intrinsic(id NodeID) (lo, hi float32) {
	t := e.t
	n := &t.nodes[id]
	if t.styles.list[n.style].Display == Replaced {
		w := t.images[n.aux].w
		return min(w, minImageWidth), w
	}
	if t.styles.list[n.style].Display == Table {
		mins, maxs := e.columnRanges(id)
		st := &t.styles.list[n.style]
		gaps := st.Spacing * float32(len(mins)+1)
		for i, c := range t.tables[n.aux].cols {
			if c.Width > 0 && !c.Percent {
				mins[i], maxs[i] = max(mins[i], c.Width), max(maxs[i], c.Width)
			}
			lo, hi = lo+mins[i], hi+maxs[i]
		}
		return lo + gaps, hi + gaps
	}
	first := true
	for c := n.first; c != NoNode; {
		switch d := t.display(c); {
		case d == None:
			c = t.nodes[c].next
		case blockLevel(d):
			cs := &t.styles.list[t.nodes[c].style]
			l, h := e.intrinsic(c)
			extra := max(cs.Margin.Left, 0) + max(cs.Margin.Right, 0) +
				cs.Border.Left + cs.Border.Right + cs.Padding.Left + cs.Padding.Right
			lo, hi = max(lo, l+extra), max(hi, h+extra)
			c, first = t.nodes[c].next, false
		default:
			end := c
			for end != NoNode && !blockLevel(t.display(end)) {
				end = t.nodes[end].next
			}
			var indent float32
			if first {
				indent = t.styles.list[n.style].Indent
			}
			if e.collectParagraph(n.style, c, end) {
				l, h := e.paragraphRange(indent)
				lo, hi = max(lo, l), max(hi, h)
			}
			c, first = end, false
		}
	}
	return lo, hi
}

// paragraphRange returns the longest unbreakable piece and the longest
// forced line of the paragraph in e.items.
func (e *engine) paragraphRange(indent float32) (lo, hi float32) {
	piece, line := indent, indent
	for i := range e.items {
		it := &e.items[i]
		wraps := e.t.styles.list[it.style].WhiteSpace.wraps()
		switch it.kind {
		case itNewline:
			lo, hi = max(lo, piece), max(hi, line)
			piece, line = 0, 0
		case itSpace, itTab:
			prev := line
			line = e.step(it, line)
			if wraps {
				lo = max(lo, piece)
				piece = 0
			} else {
				piece += line - prev // a space that cannot break extends the piece
			}
		case itWord:
			if it.glue && wraps {
				lo = max(lo, piece)
				piece = 0
			}
			if e.t.styles.list[it.style].BreakWords && wraps {
				// A word that may break anywhere sets no narrowest width.
				lo = max(lo, piece)
				piece = 0
				line += it.w
				continue
			}
			piece += it.w
			line += it.w
		}
	}
	return max(lo, piece), max(hi, line)
}
