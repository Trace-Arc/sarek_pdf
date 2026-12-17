// Package layout turns interpreted page content (glyphs, paths, images)
// into structured blocks: paragraphs, tables, drawings and images, in
// reading order.
package layout

import (
	"math"
	"unicode"
	"unicode/utf8"

	"github.com/Trace-Arc/sarek_pdf/internal/content"
	"github.com/Trace-Arc/sarek_pdf/model"
)

// unmapped marks glyphs whose Unicode value cannot be determined. We never
// guess characters (see CONSTITUTION.md, Article 3).
const unmapped = "�"

// isCombining reports whether text is non-empty and made only of
// combining marks.
//
// A glyph whose text starts with a combining mark belongs to the letter
// before it, wherever it is drawn: a mark, or a sign such as a virama and
// consonant drawn as one subjoined glyph.
func isCombining(text string) bool {
	r, _ := utf8.DecodeRuneInString(text)
	return text != "" && unicode.Is(unicode.Mn, r)
}

// frag is a horizontal run of glyphs on one baseline without large gaps.
type frag struct {
	bbox     model.Rect
	baseline float64
	size     float64 // dominant font size
	spans    []model.Span
	rotated  bool
	used     bool
	lastX1   float64
	pendSp   bool
	dir      model.Point // rotated text: unit advance direction
	lastEnd  model.Point // rotated text: end of the previous glyph
	tb       [][]byte    // span text under construction (see finalize)
	sbase    []float64   // baseline of each span's first glyph
	gidx     []int32     // indices of the glyphs that make up the fragment
	txt      string      // cached text() (reset when spans change)
	txtOK    bool
}

// finalize converts the byte buffers into span strings (one allocation
// per span instead of one per glyph).
func (f *frag) finalize() {
	f.txtOK = false
	for i := range f.spans {
		f.spans[i].Text = string(f.tb[i])
		// Smaller text raised or lowered against the fragment baseline is a
		// superscript or subscript (y grows downwards).
		if i < len(f.sbase) && !f.rotated && f.spans[i].Style.Size < 0.9*f.size {
			switch d := f.sbase[i] - f.baseline; {
			case d < -0.15*f.size:
				f.spans[i].Script = model.ScriptSuper
			case d > 0.08*f.size:
				f.spans[i].Script = model.ScriptSub
			}
		}
	}
	f.tb = nil
	f.sbase = nil
}

func (f *frag) text() string {
	if f.txtOK {
		return f.txt
	}
	f.txt, f.txtOK = f.buildText(), true
	return f.txt
}

func (f *frag) buildText() string {
	n := 0
	for _, s := range f.spans {
		n += len(s.Text)
	}
	b := make([]byte, 0, n)
	for _, s := range f.spans {
		b = append(b, s.Text...)
	}
	return string(b)
}

func styleOf(g *content.Glyph) model.Style {
	st := model.Style{Size: math.Round(g.Size*10) / 10, Color: g.Color}
	if g.Font != nil {
		st.Font, st.Bold, st.Italic = g.Font.Family, g.Font.Bold, g.Font.Italic
	}
	return st
}

func sameStyle(a, b model.Style) bool {
	return a.Font == b.Font && a.Bold == b.Bold && a.Italic == b.Italic && a.Color == b.Color &&
		math.Abs(a.Size-b.Size) < 0.6
}

// appendText adds text with per-rune edges to the last span of f, or
// starts a new span when the style changes.
func (f *frag) appendText(text string, x0, x1 float64, st model.Style, bb model.Rect, invisible bool) {
	f.appendGlyph(text, x0, x1, st, bb, invisible, false, bb.Y1)
}

// appendGlyph adds text with per-rune edges, continuing the last span when
// style, math flag and baseline class match.
func (f *frag) appendGlyph(text string, x0, x1 float64, st model.Style, bb model.Rect, invisible, math bool, base float64) {
	n := utf8.RuneCountInString(text)
	if n == 0 {
		return
	}
	var sp *model.Span
	if k := len(f.spans); k > 0 && sameStyle(f.spans[k-1].Style, st) && f.spans[k-1].Invisible == invisible &&
		(f.spans[k-1].Math == math || text == " ") {
		sp = &f.spans[k-1]
		sp.BBox = sp.BBox.Union(bb)
		sp.Edges = sp.Edges[:len(sp.Edges)-1] // replace trailing right edge
		f.tb[k-1] = append(f.tb[k-1], text...)
	} else {
		f.spans = append(f.spans, model.Span{Style: st, BBox: bb, Invisible: invisible, Confidence: 1, Math: math, Edges: make([]float64, 0, 12)})
		f.tb = append(f.tb, append(make([]byte, 0, 24), text...))
		f.sbase = append(f.sbase, base)
		sp = &f.spans[len(f.spans)-1]
	}
	step := (x1 - x0) / float64(n)
	for i := 0; i < n; i++ {
		sp.Edges = append(sp.Edges, x0+step*float64(i))
	}
	sp.Edges = append(sp.Edges, x1)
	f.bbox = f.bbox.Union(bb)
	f.lastX1 = max(f.lastX1, x1)
}

// buildFragments groups glyphs (in content-stream order) into fragments.
func buildFragments(glyphs []content.Glyph, page model.Rect) []*frag {
	var out []*frag
	var cur *frag
	// Recent glyph positions for duplicate ("fake bold") suppression: a
	// small open-addressing table keyed on the rounded origin. A glyph is
	// a duplicate when the same text was drawn at the same spot within the
	// last dupWindow glyphs.
	const dupWindow, dupSlots = 512, 1024
	type slot struct {
		x, y int32
		seq  int32 // glyph index + 1 (0 = empty)
		t    string
	}
	recent := make([]slot, dupSlots)
	for i := range glyphs {
		g := &glyphs[i]
		if g.Space {
			if cur != nil {
				cur.pendSp = true
			}
			continue
		}
		bb := g.BBox()
		// Drop glyphs entirely outside the page.
		if bb.X1 < page.X0-1 || bb.X0 > page.X1+1 || bb.Y1 < page.Y0-1 || bb.Y0 > page.Y1+1 {
			continue
		}
		if g.NoText {
			// Part of a character or syllable another glyph carries: it
			// adds no text. A spacing one (a consonant of a reordered
			// syllable) carries the word on, so the gap to the next letter
			// is measured from its end; a mark-like one (an Arabic
			// letter's dots drawn apart) does not, wherever it is drawn.
			if cur != nil && !cur.rotated && g.Horizontal() && sameLine(cur, g, bb) &&
				g.End.X-g.Origin.X > 0.01*g.Size {
				cur.lastX1 = max(cur.lastX1, g.End.X, g.Origin.X)
				cur.bbox = cur.bbox.Union(bb)
			}
			continue
		}
		text := g.Text
		if text == "" {
			text = unmapped
		}
		kx, ky := int32(math.Round(g.Origin.X*2)), int32(math.Round(g.Origin.Y*2))
		h := (uint32(kx)*73856093 ^ uint32(ky)*19349663) & (dupSlots - 1)
		dup, free := false, -1
		for p := uint32(0); p < 4; p++ {
			sl := &recent[(h+p)&(dupSlots-1)]
			live := sl.seq > 0 && i+1-int(sl.seq) < dupWindow
			if live && sl.x == kx && sl.y == ky && sl.t == text {
				dup = true
				break
			}
			if !live && free < 0 {
				free = int((h + p) & (dupSlots - 1))
			}
		}
		if dup {
			continue // same glyph drawn again at the same spot
		}
		if free < 0 {
			free = int(h) // all probed slots live: replace the first
		}
		recent[free] = slot{x: kx, y: ky, seq: int32(i + 1), t: text}
		st := styleOf(g)
		if !g.Horizontal() {
			// Rotated/vertical text: continue the run only when the glyph
			// follows on along the same writing direction.
			ul := math.Hypot(g.Up.X, g.Up.Y)
			dir := model.Point{X: -g.Up.Y / ul, Y: g.Up.X / ul}
			cont := false
			if cur != nil && cur.rotated && cur.dir.X*dir.X+cur.dir.Y*dir.Y > 0.99 {
				dx, dy := g.Origin.X-cur.lastEnd.X, g.Origin.Y-cur.lastEnd.Y
				along := dx*dir.X + dy*dir.Y
				across := math.Abs(-dx*dir.Y + dy*dir.X)
				if across < 0.3*g.Size && along > -0.3*g.Size && along < 1.0*g.Size {
					cont = true
					if along > 0.15*g.Size {
						cur.pendSp = true
					}
				}
			}
			if !cont {
				cur = &frag{rotated: true, size: g.Size, bbox: bb, dir: dir}
				out = append(out, cur)
			}
			if cur.pendSp {
				cur.appendText(" ", bb.X0, bb.X0, st, bb, g.Invisible)
				cur.pendSp = false
			}
			cur.appendText(text, bb.X0, bb.X1, st, bb, g.Invisible)
			cur.gidx = append(cur.gidx, int32(i))
			cur.lastEnd = g.End
			continue
		}
		x0, x1 := g.Origin.X, max(g.End.X, g.Origin.X)
		if cur != nil && !cur.rotated && sameLine(cur, g, bb) {
			gap := x0 - cur.lastX1
			size := max(cur.size, g.Size)
			// A combining mark belongs to a letter beside it and sits
			// over it, wherever it is drawn: it never breaks a word.
			mark := isCombining(text)
			if mark && gap < 3*size && gap > -3*size {
				gap = 0
			}
			switch {
			case gap > 1.0*size || gap < -0.6*size:
				cur = nil // column break or jump back: new fragment
			case cur.pendSp || gap > 0.15*size:
				if gap > 0 {
					cur.appendText(" ", cur.lastX1, x0, st, model.Rect{X0: cur.lastX1, Y0: bb.Y0, X1: x0, Y1: bb.Y1}, g.Invisible)
				} else {
					cur.appendText(" ", x0, x0, st, model.Rect{X0: x0, Y0: bb.Y0, X1: x0, Y1: bb.Y1}, g.Invisible)
				}
			}
			if cur != nil {
				cur.pendSp = false
				last := cur.lastX1
				cur.appendGlyph(text, x0, x1, st, bb, g.Invisible, isMathGlyph(g, text), g.Origin.Y)
				if mark {
					// Gaps are measured from letters, not marks; a sign with
					// an advance of its own (a subjoined consonant drawn
					// beside its base) ends the word further on.
					cur.lastX1 = last
					if g.End.X-g.Origin.X > 0.01*g.Size {
						cur.lastX1 = max(last, x1)
					}
				}
				cur.gidx = append(cur.gidx, int32(i))
				if g.Size > cur.size {
					cur.size = g.Size
					cur.baseline = g.Origin.Y
				}
				continue
			}
		}
		cur = &frag{baseline: g.Origin.Y, size: g.Size, bbox: bb, lastX1: x0}
		cur.appendGlyph(text, x0, x1, st, bb, g.Invisible, isMathGlyph(g, text), g.Origin.Y)
		cur.gidx = append(cur.gidx, int32(i))
		out = append(out, cur)
	}
	for _, f := range out {
		f.finalize()
	}
	return out
}

func sameLine(f *frag, g *content.Glyph, bb model.Rect) bool {
	// Vertical overlap of at least half the smaller height.
	ov := min(f.bbox.Y1, bb.Y1) - max(f.bbox.Y0, bb.Y0)
	return ov >= 0.5*min(f.bbox.H(), bb.H()) && math.Abs(g.Origin.Y-f.baseline) < 0.6*max(f.size, g.Size)
}

func dist(a, b model.Point) float64 { return math.Hypot(a.X-b.X, a.Y-b.Y) }

func near(a, b model.Rect, tol float64) bool {
	return b.X0 <= a.X1+tol && b.X1 >= a.X0-tol && b.Y0 <= a.Y1+tol && b.Y1 >= a.Y0-tol
}

// splitAt splits a fragment at x (between runes). Returns the left and
// right parts; ok is false when x does not fall inside the fragment.
func (f *frag) splitAt(x float64) (*frag, *frag, bool) {
	if x <= f.bbox.X0+0.5 || x >= f.bbox.X1-0.5 || f.rotated {
		return nil, nil, false
	}
	l := &frag{baseline: f.baseline, size: f.size}
	r := &frag{baseline: f.baseline, size: f.size}
	for _, sp := range f.spans {
		runes := []rune(sp.Text)
		cut := len(runes)
		for i := range runes {
			mid := (sp.Edges[i] + sp.Edges[i+1]) / 2
			if mid > x {
				cut = i
				break
			}
		}
		if cut > 0 {
			s := sp
			s.Text = string(runes[:cut])
			s.Edges = append([]float64(nil), sp.Edges[:cut+1]...)
			s.BBox.X1 = s.Edges[cut]
			l.spans = append(l.spans, s)
			l.bbox = l.bbox.Union(s.BBox)
		}
		if cut < len(runes) {
			s := sp
			s.Text = string(runes[cut:])
			s.Edges = append([]float64(nil), sp.Edges[cut:]...)
			s.BBox.X0 = s.Edges[0]
			r.spans = append(r.spans, s)
			r.bbox = r.bbox.Union(s.BBox)
		}
	}
	trimSpaces(l)
	trimSpaces(r)
	if len(l.spans) == 0 || len(r.spans) == 0 {
		return nil, nil, false
	}
	return l, r, true
}

// trimSpaces removes leading/trailing space runes created by splitting.
func trimSpaces(f *frag) {
	f.txtOK = false
	for len(f.spans) > 0 {
		s := &f.spans[0]
		if len(s.Text) > 0 && s.Text[0] == ' ' {
			s.Text = s.Text[1:]
			s.Edges = s.Edges[1:]
			s.BBox.X0 = s.Edges[0]
			if s.Text == "" {
				f.spans = f.spans[1:]
				continue
			}
		}
		break
	}
	for len(f.spans) > 0 {
		s := &f.spans[len(f.spans)-1]
		if n := len(s.Text); n > 0 && s.Text[n-1] == ' ' {
			s.Text = s.Text[:n-1]
			s.Edges = s.Edges[:len(s.Edges)-1]
			s.BBox.X1 = s.Edges[len(s.Edges)-1]
			if s.Text == "" {
				f.spans = f.spans[:len(f.spans)-1]
				continue
			}
		}
		break
	}
	f.bbox = model.Rect{}
	for _, s := range f.spans {
		f.bbox = f.bbox.Union(s.BBox)
	}
}
