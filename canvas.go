package sarekpdf

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"unicode/utf16"

	"github.com/Trace-Arc/sarek_pdf/model"
)

// Canvas records vector drawing: paths built from lines, curves and
// shapes, then stroked, filled or used as a clipping path. It works like
// common 2D drawing interfaces: set colours and line styles, build a path,
// paint it.
//
// Coordinates are in points in display space: origin at the top-left
// corner of the page as it is shown, x to the right, y downwards. Angles
// are in radians and turn from the positive x axis towards the positive
// y axis, which is clockwise as displayed.
//
// Colours, line styles and opacity apply when a path is painted, so they
// may be set while a path is being built. Transformations and Save or
// Restore may not: paint (or clip) the current path first.
//
// Errors are sticky: after the first invalid call the canvas ignores
// further calls, and Err and Overlay report the error. Drawing code needs
// no error check per call.
//
// A Canvas is not safe for concurrent use.
type Canvas struct {
	ops     []byte // committed operators
	path    []byte // path under construction
	opacity map[Opacity]string
	depth   int // open Save calls
	cur     model.Point
	start   model.Point // start of the current subpath, for ClosePath
	hasCur  bool
	err     error

	font      fontState
	fontStack []fontState      // pushed by Save
	fontNames map[*Font]string // resource name of each font used
	refs      []glyphRef       // every glyph code written, for the CIDs set at Save
	arena     runArena         // storage for shaping, reused by every FillText
	// imageNames is the resource name of each image drawn.
	imageNames map[*Image]string
	// marked is set while a marked-content sequence of a tagged page
	// is open.
	marked bool
}

type fontState struct {
	fonts []*Font
	size  float64
	dir   TextDirection
}

// LineCap is the shape of the ends of open stroked lines
// (ISO 32000-2 §8.4.3.3).
type LineCap uint8

const (
	ButtCap   LineCap = iota // squared off at the end point
	RoundCap                 // a semicircle around the end point
	SquareCap                // squared off half the line width beyond the end point
)

// LineJoin is the shape of corners of stroked paths (§8.4.3.4).
type LineJoin uint8

const (
	MiterJoin LineJoin = iota // sharp corners, limited by the miter limit
	RoundJoin                 // rounded corners
	BevelJoin                 // cut-off corners
)

// FillRule decides which areas a path encloses (§8.5.3.3).
type FillRule uint8

const (
	NonZero FillRule = iota // the nonzero winding number rule
	EvenOdd                 // the even-odd rule
)

// NewCanvas returns an empty canvas.
func NewCanvas() *Canvas { return &Canvas{} }

// reset empties the canvas for reuse, keeping its buffers.
func (c *Canvas) reset() {
	clear(c.opacity)
	clear(c.fontNames)
	clear(c.imageNames)
	*c = Canvas{ops: c.ops[:0], path: c.path[:0], refs: c.refs[:0], opacity: c.opacity,
		fontNames: c.fontNames, fontStack: c.fontStack[:0], arena: c.arena, imageNames: c.imageNames}
}

// Err returns the first error, if any.
func (c *Canvas) Err() error { return c.err }

func (c *Canvas) fail(format string, args ...any) {
	if c.err == nil {
		c.err = fmt.Errorf("sarekpdf: canvas: "+format, args...)
	}
}

// ok reports whether drawing can continue and all values are finite.
func (c *Canvas) ok(vs ...float64) bool {
	if c.err != nil {
		return false
	}
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e9 {
			c.fail("invalid number %v", v)
			return false
		}
	}
	return true
}

func (c *Canvas) pathOpen() bool { return len(c.path) > 0 }

// ---- graphics state ----

// Save pushes the graphics state: colours, line styles, opacity,
// transformation and clipping path.
func (c *Canvas) Save() {
	if !c.ok() || c.stateChangeInPath("Save") {
		return
	}
	c.depth++
	c.fontStack = append(c.fontStack, c.font)
	c.ops = append(c.ops, "q\n"...)
}

// Restore pops the graphics state pushed by the matching Save.
func (c *Canvas) Restore() {
	if !c.ok() || c.stateChangeInPath("Restore") {
		return
	}
	if c.depth == 0 {
		c.fail("Restore without Save")
		return
	}
	c.depth--
	c.font = c.fontStack[len(c.fontStack)-1]
	c.fontStack = c.fontStack[:len(c.fontStack)-1]
	c.ops = append(c.ops, "Q\n"...)
}

func (c *Canvas) stateChangeInPath(op string) bool {
	if c.pathOpen() {
		c.fail("%s while a path is being built; paint or clip it first", op)
		return true
	}
	return false
}

// Transform multiplies the transformation by the matrix [a b c d e f]:
// a point (x, y) is drawn at (a·x + c·y + e, b·x + d·y + f).
func (c *Canvas) Transform(a, b, cc, d, e, f float64) {
	if !c.ok(a, b, cc, d, e, f) || c.stateChangeInPath("Transform") {
		return
	}
	c.ops = appendNums(c.ops, a, b, cc, d, e, f)
	c.ops = append(c.ops, " cm\n"...)
}

// Translate moves the origin to (x, y).
func (c *Canvas) Translate(x, y float64) { c.Transform(1, 0, 0, 1, x, y) }

// Scale scales by sx horizontally and sy vertically.
func (c *Canvas) Scale(sx, sy float64) { c.Transform(sx, 0, 0, sy, 0, 0) }

// Rotate turns by angle radians, clockwise as displayed.
func (c *Canvas) Rotate(angle float64) {
	if !c.ok(angle) {
		return
	}
	s, co := math.Sincos(angle)
	c.Transform(co, s, -s, co, 0, 0)
}

// SetStrokeColor sets the colour for stroking.
func (c *Canvas) SetStrokeColor(col model.Color) {
	if c.ok() {
		c.ops = appendColor(c.ops, col)
		c.ops = append(c.ops, " RG\n"...)
	}
}

// SetFillColor sets the colour for filling.
func (c *Canvas) SetFillColor(col model.Color) {
	if c.ok() {
		c.ops = appendColor(c.ops, col)
		c.ops = append(c.ops, " rg\n"...)
	}
}

// SetLineWidth sets the stroke width in points. Zero draws the thinnest
// line the output device can show.
func (c *Canvas) SetLineWidth(w float64) {
	if !c.ok(w) {
		return
	}
	if w < 0 {
		c.fail("negative line width %v", w)
		return
	}
	c.ops = appendNums(c.ops, w)
	c.ops = append(c.ops, " w\n"...)
}

// SetLineCap sets the shape of line ends.
func (c *Canvas) SetLineCap(lc LineCap) {
	if c.ok() {
		if lc > SquareCap {
			c.fail("invalid line cap %d", lc)
			return
		}
		c.ops = append(c.ops, '0'+byte(lc), ' ', 'J', '\n')
	}
}

// SetLineJoin sets the shape of corners.
func (c *Canvas) SetLineJoin(lj LineJoin) {
	if c.ok() {
		if lj > BevelJoin {
			c.fail("invalid line join %d", lj)
			return
		}
		c.ops = append(c.ops, '0'+byte(lj), ' ', 'j', '\n')
	}
}

// SetMiterLimit limits how far sharp miter joins may extend, as a
// multiple of the line width (at least 1).
func (c *Canvas) SetMiterLimit(m float64) {
	if !c.ok(m) {
		return
	}
	if m < 1 {
		c.fail("miter limit %v below 1", m)
		return
	}
	c.ops = appendNums(c.ops, m)
	c.ops = append(c.ops, " M\n"...)
}

// SetDash sets a dash pattern: alternating lengths of dashes and gaps,
// starting phase points into the pattern. An empty pattern draws solid
// lines.
func (c *Canvas) SetDash(pattern []float64, phase float64) {
	if !c.ok(append([]float64{phase}, pattern...)...) {
		return
	}
	total := 0.0
	for _, v := range pattern {
		if v < 0 {
			c.fail("negative dash length %v", v)
			return
		}
		total += v
	}
	if len(pattern) > 0 && total == 0 {
		c.fail("dash pattern of zero length")
		return
	}
	c.ops = append(c.ops, '[')
	c.ops = appendNums(c.ops, pattern...)
	c.ops = append(c.ops, "] "...)
	c.ops = appendNums(c.ops, phase)
	c.ops = append(c.ops, " d\n"...)
}

// SetOpacity sets constant opacity for stroking and for filling, from 0
// (invisible) to 1 (opaque, the initial value).
func (c *Canvas) SetOpacity(stroke, fill float64) {
	if !c.ok(stroke, fill) {
		return
	}
	if stroke < 0 || stroke > 1 || fill < 0 || fill > 1 {
		c.fail("opacity %v/%v out of range 0..1", stroke, fill)
		return
	}
	op := Opacity{Stroke: stroke, Fill: fill}
	name, ok := c.opacity[op]
	if !ok {
		if c.opacity == nil {
			c.opacity = map[Opacity]string{}
		}
		name = "GS" + strconv.Itoa(len(c.opacity)+1)
		c.opacity[op] = name
	}
	c.ops = append(c.ops, '/')
	c.ops = append(c.ops, name...)
	c.ops = append(c.ops, " gs\n"...)
}

// ---- path construction ----

// MoveTo starts a new subpath at (x, y).
func (c *Canvas) MoveTo(x, y float64) {
	if !c.ok(x, y) {
		return
	}
	c.path = appendNums(c.path, x, y)
	c.path = append(c.path, " m\n"...)
	c.cur, c.start, c.hasCur = model.Point{X: x, Y: y}, model.Point{X: x, Y: y}, true
}

// LineTo adds a straight line to (x, y). Without a current point it
// starts a subpath there instead.
func (c *Canvas) LineTo(x, y float64) {
	if !c.ok(x, y) {
		return
	}
	if !c.hasCur {
		c.MoveTo(x, y)
		return
	}
	c.path = appendNums(c.path, x, y)
	c.path = append(c.path, " l\n"...)
	c.cur = model.Point{X: x, Y: y}
}

// CurveTo adds a cubic Bézier curve to (x, y) with control points
// (x1, y1) and (x2, y2).
func (c *Canvas) CurveTo(x1, y1, x2, y2, x, y float64) {
	if !c.ok(x1, y1, x2, y2, x, y) {
		return
	}
	if !c.hasCur {
		c.MoveTo(x1, y1)
	}
	c.path = appendNums(c.path, x1, y1, x2, y2, x, y)
	c.path = append(c.path, " c\n"...)
	c.cur = model.Point{X: x, Y: y}
}

// QuadTo adds a quadratic Bézier curve to (x, y) with control point
// (cx, cy). It is drawn as the cubic curve with the same shape.
func (c *Canvas) QuadTo(cx, cy, x, y float64) {
	if !c.ok(cx, cy, x, y) {
		return
	}
	if !c.hasCur {
		c.MoveTo(cx, cy)
	}
	p := c.cur
	c.CurveTo(p.X+2.0/3*(cx-p.X), p.Y+2.0/3*(cy-p.Y), x+2.0/3*(cx-x), y+2.0/3*(cy-y), x, y)
}

// ClosePath closes the current subpath with a straight line back to its
// start.
func (c *Canvas) ClosePath() {
	if !c.ok() || !c.hasCur {
		return
	}
	c.path = append(c.path, "h\n"...)
	c.cur = c.start
}

// Rect adds a closed rectangle with its top-left corner at (x, y).
func (c *Canvas) Rect(x, y, w, h float64) {
	if !c.ok(x, y, w, h) {
		return
	}
	c.path = appendNums(c.path, x, y, w, h)
	c.path = append(c.path, " re\n"...)
	c.cur, c.start, c.hasCur = model.Point{X: x, Y: y}, model.Point{X: x, Y: y}, true
}

// kappa places the control points of a cubic Bézier curve that
// approximates a quarter circle: 4/3·(√2 − 1). The largest radial error
// is about 0.027 % of the radius.
const kappa = 0.5522847498307936

// RoundedRect adds a closed rectangle whose corners are quarter circles
// of radius r, reduced to fit when r exceeds half the width or height.
func (c *Canvas) RoundedRect(x, y, w, h, r float64) {
	if !c.ok(x, y, w, h, r) {
		return
	}
	if w < 0 {
		x, w = x+w, -w
	}
	if h < 0 {
		y, h = y+h, -h
	}
	r = math.Min(math.Max(r, 0), math.Min(w, h)/2)
	if r == 0 {
		c.Rect(x, y, w, h)
		return
	}
	k := r * (1 - kappa)
	x1, y1 := x+w, y+h
	c.MoveTo(x+r, y)
	c.LineTo(x1-r, y)
	c.CurveTo(x1-k, y, x1, y+k, x1, y+r)
	c.LineTo(x1, y1-r)
	c.CurveTo(x1, y1-k, x1-k, y1, x1-r, y1)
	c.LineTo(x+r, y1)
	c.CurveTo(x+k, y1, x, y1-k, x, y1-r)
	c.LineTo(x, y+r)
	c.CurveTo(x, y+k, x+k, y, x+r, y)
	c.ClosePath()
}

// Ellipse adds a closed ellipse centred at (cx, cy) with radii rx and ry.
func (c *Canvas) Ellipse(cx, cy, rx, ry float64) {
	if !c.ok(cx, cy, rx, ry) {
		return
	}
	kx, ky := rx*kappa, ry*kappa
	c.MoveTo(cx+rx, cy)
	c.CurveTo(cx+rx, cy+ky, cx+kx, cy+ry, cx, cy+ry)
	c.CurveTo(cx-kx, cy+ry, cx-rx, cy+ky, cx-rx, cy)
	c.CurveTo(cx-rx, cy-ky, cx-kx, cy-ry, cx, cy-ry)
	c.CurveTo(cx+kx, cy-ry, cx+rx, cy-ky, cx+rx, cy)
	c.ClosePath()
}

// Circle adds a closed circle centred at (cx, cy).
func (c *Canvas) Circle(cx, cy, r float64) { c.Ellipse(cx, cy, r, r) }

// Arc adds a circular arc centred at (cx, cy) with radius r, from angle
// start through sweep radians (negative sweeps turn anticlockwise as
// displayed; at most one full turn is drawn). With a current point, a
// straight line joins it to the start of the arc.
func (c *Canvas) Arc(cx, cy, r, start, sweep float64) {
	if !c.ok(cx, cy, r, start, sweep) {
		return
	}
	sweep = math.Max(-2*math.Pi, math.Min(2*math.Pi, sweep))
	sin, cos := math.Sincos(start)
	if c.hasCur {
		c.LineTo(cx+r*cos, cy+r*sin)
	} else {
		c.MoveTo(cx+r*cos, cy+r*sin)
	}
	// Each piece spans at most a quarter turn, where one cubic curve
	// follows the circle closely; its control points lie along the
	// tangents at a distance of 4/3·tan(θ/4) of the radius.
	n := int(math.Ceil(math.Abs(sweep) / (math.Pi / 2)))
	if n == 0 {
		return
	}
	theta := sweep / float64(n)
	k := 4.0 / 3 * math.Tan(theta/4) * r
	a0 := start
	for i := 0; i < n; i++ {
		a1 := a0 + theta
		s0, c0 := math.Sincos(a0)
		s1, c1 := math.Sincos(a1)
		c.CurveTo(cx+r*c0-k*s0, cy+r*s0+k*c0, cx+r*c1+k*s1, cy+r*s1-k*c1, cx+r*c1, cy+r*s1)
		a0 = a1
	}
}

// Polyline adds connected straight lines through pts.
func (c *Canvas) Polyline(pts ...model.Point) {
	for i, p := range pts {
		if i == 0 {
			c.MoveTo(p.X, p.Y)
		} else {
			c.LineTo(p.X, p.Y)
		}
	}
}

// Polygon adds a closed shape through pts.
func (c *Canvas) Polygon(pts ...model.Point) {
	if len(pts) < 2 {
		return
	}
	c.Polyline(pts...)
	c.ClosePath()
}

// ---- painting ----

func (c *Canvas) paint(op string) {
	if !c.ok() {
		return
	}
	if c.pathOpen() {
		c.ops = append(c.ops, c.path...)
		c.ops = append(c.ops, op...)
		c.ops = append(c.ops, '\n')
	}
	c.path, c.hasCur = c.path[:0], false
}

// Stroke draws the outline of the current path and clears it.
func (c *Canvas) Stroke() { c.paint("S") }

// Fill fills the current path and clears it.
func (c *Canvas) Fill(rule FillRule) {
	if rule == EvenOdd {
		c.paint("f*")
	} else {
		c.paint("f")
	}
}

// FillStroke fills, then strokes the current path, and clears it.
func (c *Canvas) FillStroke(rule FillRule) {
	if rule == EvenOdd {
		c.paint("B*")
	} else {
		c.paint("B")
	}
}

// Clip intersects the clipping path with the current path and clears
// it. Later drawing shows only inside the clipping path, until the
// Restore matching an earlier Save.
func (c *Canvas) Clip(rule FillRule) {
	if rule == EvenOdd {
		c.paint("W* n")
	} else {
		c.paint("W n")
	}
}

// ---- text ----

// SetFont sets the size, in points, and the fonts for text. Each
// character is drawn with the first font that has a glyph for it, so
// later fonts are fallbacks, typically for scripts the first one lacks.
// The font is part of the state Save and Restore keep.
func (c *Canvas) SetFont(size float64, fonts ...*Font) {
	if !c.ok(size) {
		return
	}
	if size <= 0 || size > 10000 {
		c.fail("invalid font size %v", size)
		return
	}
	if len(fonts) == 0 {
		c.fail("SetFont without a font")
		return
	}
	for _, f := range fonts {
		if f == nil {
			c.fail("SetFont with a nil font")
			return
		}
	}
	c.font = fontState{fonts: append([]*Font(nil), fonts...), size: size, dir: c.font.dir}
}

// SetTextDirection sets the base direction of text: TextAuto (the
// initial value) takes it from the first letter with a strong direction.
// Mixed text, such as Latin words or numbers in a Hebrew sentence, is
// ordered by the Unicode Bidirectional Algorithm within that base
// direction. The direction is part of the state Save and Restore keep.
func (c *Canvas) SetTextDirection(d TextDirection) {
	if c.ok() {
		if d > TextRTL {
			c.fail("invalid text direction %d", d)
			return
		}
		c.font.dir = d
	}
}

// MeasureText returns the width of s in points, set in the current fonts.
func (c *Canvas) MeasureText(s string) float64 {
	if !c.ok() {
		return 0
	}
	runs, err := layoutText(s, c.font.fonts, c.font.dir)
	if err != nil {
		c.fail("%v", err)
		return 0
	}
	w := 0.0
	for _, r := range runs {
		w += r.width
	}
	return w * c.font.size / 1000
}

// FillText draws s on one line, in the fill colour, with the left end of
// its baseline at (x, y).
//
// Characters are put in display order by the Unicode Bidirectional
// Algorithm, so right-to-left text such as Arabic and Hebrew, and numbers
// or Latin words inside it, read correctly; see SetTextDirection. Text is
// shaped with each font's OpenType tables: Arabic letters join; the Indic
// scripts (Devanagari, Bengali, Gurmukhi, Gujarati, Oriya, Tamil, Telugu,
// Kannada, Malayalam) form their conjuncts, half forms and rephs, with
// vowel signs drawn in their places; ligatures form, pairs are kerned and
// marks are placed by the font's anchors (Thai and Lao too). Scripts whose
// shaping is not implemented yet (Syriac, Sinhala, Tibetan, Myanmar, Khmer
// and others) are refused with an error rather than drawn wrongly; so are
// characters no font has, and control characters.
func (c *Canvas) FillText(x, y float64, s string) { c.fillText(x, y, s, 0) }

// fillText is FillText with ws points of extra advance after every
// space, for justified text.
func (c *Canvas) fillText(x, y float64, s string, ws float64) {
	if !c.ok(x, y, ws) || s == "" {
		return
	}
	c.arena.reset()
	runs, err := layoutTextIn(&c.arena, s, c.font.fonts, c.font.dir)
	if err != nil {
		c.fail("%v", err)
		return
	}
	// The text matrix flips y back up, so glyphs stand upright in display
	// space.
	c.ops = append(c.ops, "BT\n1 0 0 -1 "...)
	c.ops = appendNums(c.ops, x, y)
	c.ops = append(c.ops, " Tm\n"...)
	// Each glyph is placed exactly where shaping put it: horizontal
	// adjustments go in TJ arrays (ISO 32000-2 §9.4.3: a number moves the
	// next glyph left by that many thousandths of the font size), vertical
	// ones (marks above or below) through the text rise, Ts (§9.3.7).
	const hex = "0123456789ABCDEF"
	size := c.font.size
	pen, start, rise := 0.0, 0.0, 0.0 // in 1/1000 em from the start of the line
	wsEm := ws * 1000 / size
	for _, r := range runs {
		c.ops = append(c.ops, '/')
		c.ops = append(c.ops, c.fontName(r.font)...)
		c.ops = append(c.ops, ' ')
		c.ops = appendNums(c.ops, size)
		c.ops = append(c.ops, " Tf\n["...)
		open := false
		span := 0 // the next ActualText span of the run
		for k, g := range r.glyphs {
			if span < len(r.spans) && r.spans[span].from == k {
				// A reordered syllable: its text for readers, as marked
				// content around its glyphs (ISO 32000-2 §14.9.4).
				if open {
					c.ops = append(c.ops, '>')
					open = false
				}
				c.ops = append(c.ops, "] TJ\n/Span <</ActualText <FEFF"...)
				for _, u := range utf16.Encode([]rune(r.spans[span].text)) {
					c.ops = append(c.ops, hex[u>>12], hex[u>>8&15], hex[u>>4&15], hex[u&15])
				}
				c.ops = append(c.ops, ">>> BDC\n["...)
			}
			if y := r.ys[k]; y != rise {
				if open {
					c.ops = append(c.ops, '>')
					open = false
				}
				c.ops = append(c.ops, "] TJ\n"...)
				c.ops = appendNums(c.ops, y*size/1000)
				c.ops = append(c.ops, " Ts\n["...)
				rise = y
			}
			if d := start + r.xs[k] - pen; d > 1e-6 || d < -1e-6 {
				if open {
					c.ops = append(c.ops, '>')
					open = false
				}
				c.ops = append(c.ops, ' ')
				c.ops = appendNums(c.ops, -d)
				c.ops = append(c.ops, ' ')
				pen += d
			}
			if !open {
				c.ops = append(c.ops, '<')
				open = true
			}
			// The glyph index is written now and replaced at Save by the
			// character ID the document gives this glyph with this text.
			c.refs = append(c.refs, glyphRef{off: len(c.ops), font: r.font, gid: g, text: r.texts[k]})
			c.ops = append(c.ops, hex[g>>12], hex[g>>8&15], hex[g>>4&15], hex[g&15])
			pen += r.font.width(g)
			if wsEm != 0 && r.texts[k] == " " {
				start += wsEm
			}
			if span < len(r.spans) && r.spans[span].to == k+1 {
				if open {
					c.ops = append(c.ops, '>')
					open = false
				}
				c.ops = append(c.ops, "] TJ\nEMC\n["...)
				span++
			}
		}
		if open {
			c.ops = append(c.ops, '>')
		}
		c.ops = append(c.ops, "] TJ\n"...)
		start += r.width
	}
	if rise != 0 { // the text rise outlives the text object: reset it
		c.ops = append(c.ops, "0 Ts\n"...)
	}
	c.ops = append(c.ops, "ET\n"...)
}

// fontName returns the resource name of f, naming fonts in order of
// first use.
func (c *Canvas) fontName(f *Font) string {
	if name, ok := c.fontNames[f]; ok {
		return name
	}
	if c.fontNames == nil {
		c.fontNames = map[*Font]string{}
	}
	name := "TF" + strconv.Itoa(len(c.fontNames)+1)
	c.fontNames[f] = name
	return name
}

// Overlay returns the drawing for EditPage.Draw. A path that was built
// but never painted is left out; states still saved are restored.
func (c *Canvas) Overlay() (Overlay, error) {
	if c.err != nil {
		return Overlay{}, c.err
	}
	ops := append([]byte(nil), c.ops...)
	for i := 0; i < c.depth; i++ {
		ops = append(ops, "Q\n"...)
	}
	if len(ops) == 0 {
		return Overlay{}, errors.New("sarekpdf: canvas: nothing drawn")
	}
	o := Overlay{Ops: ops}
	if len(c.fontNames) > 0 {
		o.textFonts = make(map[string]*Font, len(c.fontNames))
		for f, name := range c.fontNames {
			o.textFonts[name] = f
		}
		o.refs = append([]glyphRef(nil), c.refs...)
	}
	if len(c.imageNames) > 0 {
		o.images = make(map[string]*Image, len(c.imageNames))
		for img, name := range c.imageNames {
			o.images[name] = img
		}
	}
	if len(c.opacity) > 0 {
		o.Opacity = make(map[string]Opacity, len(c.opacity))
		for op, name := range c.opacity {
			o.Opacity[name] = op
		}
	}
	return o, nil
}

// DrawCanvas adds the canvas's drawing on top of the page.
func (p *EditPage) DrawCanvas(c *Canvas) error {
	o, err := c.Overlay()
	if err != nil {
		return err
	}
	return p.Draw(o)
}

func appendNums(b []byte, vs ...float64) []byte {
	for i, v := range vs {
		if i > 0 {
			b = append(b, ' ')
		}
		b = appendNum(b, v)
	}
	return b
}

func appendColor(b []byte, col model.Color) []byte {
	return appendNums(b, float64(col.R)/255, float64(col.G)/255, float64(col.B)/255)
}
