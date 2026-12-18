// Package render paints PDF pages into images: it interprets a page's
// content (ISO 32000-2 §8 and §9) and draws it with internal/raster.
package render

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"math"

	"github.com/Trace-Arc/sarek_pdf/internal/content"
	"github.com/Trace-Arc/sarek_pdf/internal/font"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/raster"
	"github.com/Trace-Arc/sarek_pdf/internal/sfnt"
)

// Options control a render.
type Options struct {
	// Scale is the number of device pixels per PDF point (72 per inch):
	// 4 renders at 288 dots per inch.
	Scale float64
	// MinLineWidth is the narrowest a stroked line is drawn, in pixels.
	MinLineWidth float64
	// Fallback fonts draw text in fonts the PDF does not embed, or whose
	// program cannot be read.
	Fallback Fallback
	// Annotations draws the annotations' appearances, as readers show
	// them.
	Annotations bool
	// Overprint chooses whether overprinting is shown (§8.6.7).
	Overprint Overprint
}

// Overprint is when overprinting is simulated.
type Overprint uint8

const (
	// OverprintAuto shows overprinting in PDF/X documents, which are
	// made for print and assume it, as readers do by default.
	OverprintAuto Overprint = iota
	// OverprintOn always shows it.
	OverprintOn
	// OverprintOff never shows it: every colour paints over what is
	// beneath.
	OverprintOff
)

// Fallback holds the fonts used in place of fonts a PDF does not embed:
// for sans-serif, serif and monospaced text, each regular, bold, italic
// and bold italic (indices 0 to 3; missing styles take the regular).
type Fallback struct {
	Sans, Serif, Mono [4]*sfnt.Font
}

// MaxOperators bounds the work of one page, against hostile content.
const MaxOperators = 50_000_000

// Page renders page pg of r. omitted lists, once each and in the order
// met, what the page has that could not be drawn.
func Page(ctx context.Context, r *pdf.Reader, fonts *font.Loader, pg pdf.Page, opts Options) (c *raster.Canvas, omitted []string, err error) {
	if opts.Scale <= 0 || math.IsNaN(opts.Scale) || math.IsInf(opts.Scale, 0) {
		return nil, nil, errors.New("render: invalid scale")
	}
	m, w, h := content.PageMatrix(pg.CropBox, pg.Rotate)
	cw, ch := int(math.Ceil(w*opts.Scale-0.001)), int(math.Ceil(h*opts.Scale-0.001))
	if cw <= 0 || ch <= 0 || cw > 40000 || ch > 40000 || int64(cw)*int64(ch) > 400_000_000 {
		return nil, nil, fmt.Errorf("render: page of %dx%d pixels is too large", cw, ch)
	}
	defer func() {
		if p := recover(); p != nil {
			c, omitted, err = nil, nil, fmt.Errorf("render: internal error: %v", p)
		}
	}()
	rd := &renderer{ctx: ctx, r: r, fonts: fonts, opts: opts, glyphs: map[*font.Font]*glyphFont{},
		active: map[pdf.Ref]bool{}}
	rd.canvas = raster.NewCanvas(cw, ch, color.RGBA{255, 255, 255, 255})
	base := raster.Matrix{m[0], m[1], m[2], m[3], m[4], m[5]}.Mul(raster.Matrix{opts.Scale, 0, 0, opts.Scale, 0, 0})
	rd.base, rd.patBase = base, base
	rd.ocOff = rd.hiddenGroups()
	rd.showOverprint = opts.Overprint == OverprintOn || opts.Overprint == OverprintAuto && isPDFX(r)
	rd.gs = newGState(base, rd.canvas.Bounds())
	rd.runPage(pg)
	if opts.Annotations {
		rd.annotations(pg)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return rd.canvas, rd.omitted, nil
}

// runPage runs the page's content streams one after another, as one
// stream (ISO 32000-2 §7.8.2): operands may precede a break between
// streams and their operator follow it. Only one stream is held decoded
// at a time.
func (rd *renderer) runPage(pg pdf.Page) {
	r := rd.r
	decode := func(o pdf.Object) []byte {
		if s := r.Stream(o); s != nil {
			if res, err := r.DecodeStream(s); err == nil || len(res.Data) > 0 {
				return res.Data
			}
		}
		return nil
	}
	a, ok := r.Resolve(pg.Dict["Contents"]).(pdf.Array)
	if !ok {
		a = pdf.Array{pg.Dict["Contents"]}
	}
	rd.ops = rd.ops[:0]
	for _, e := range a {
		if data := decode(e); len(data) > 0 {
			rd.interpret(data, pg.Resources)
		}
	}
}

type gstate struct {
	ctm                  raster.Matrix
	clip                 raster.Clip
	fillCS, strokeCS     *colorSpace
	fillC, strokeC       []float64
	fillPat, strokePat   pdf.Object
	fillRes, strokeRes   pdf.Dict // resources the patterns were set with
	lineWidth            float64
	cap                  raster.Cap
	join                 raster.Join
	miter                float64
	dash                 []float64
	dashPhase            float64
	fillAlpha, strokeAlp float64
	blend                raster.BlendMode
	smask                *raster.Mask // the soft mask, in device pixels
	strokeOP, fillOP     bool         // overprint (OP, op)
	opm                  int          // overprint mode (OPM)
	// Text state.
	font                         *font.Font
	size                         float64
	charSp, wordSp, hscale, lead float64
	rise                         float64
	mode                         int
}

func newGState(ctm raster.Matrix, bounds raster.Rect) gstate {
	return gstate{ctm: ctm, clip: raster.Clip{Rect: bounds}, fillCS: deviceGray, strokeCS: deviceGray,
		fillC: []float64{0}, strokeC: []float64{0}, lineWidth: 1, miter: 10, fillAlpha: 1, strokeAlp: 1,
		hscale: 1}
}

type renderer struct {
	ctx   context.Context
	r     *pdf.Reader
	fonts *font.Loader
	opts  Options
	// showOverprint is whether overprinting is simulated.
	showOverprint bool
	canvas        *raster.Canvas
	rast          raster.Rasterizer
	base          raster.Matrix // the page's default space
	// patBase is the space patterns are defined in: the page's, or that
	// of the form or glyph being drawn (§8.7.2).
	patBase raster.Matrix

	gs    gstate
	stack []gstate

	path    raster.Path // the current path, user space
	dev     raster.Path // scratch: a path in device space
	cur     raster.Point
	clipOp  int // pending W (1) or W* (2)
	tm, tlm raster.Matrix
	// Text clipping (modes 4-7): glyph outlines in device space until ET.
	textClip    raster.Path
	textClipped bool

	ops     []operand
	steps   int
	depth   int
	active  map[pdf.Ref]bool
	glyphs  map[*font.Font]*glyphFont
	ocOff   map[pdf.Ref]bool
	marked  []bool // marked content: whether each open sequence hides
	hidden  int
	omitted []string
	omits   map[string]bool
	// The clip last combined with a soft mask, and the result.
	masked struct {
		in   raster.Clip
		mask *raster.Mask
		out  raster.Clip
	}
	// The soft mask last made, by the dictionary, CTM and area it was
	// made for.
	lastMask struct {
		ref  pdf.Ref
		ctm  raster.Matrix
		area raster.Rect
		m    *raster.Mask
	}
}

type operand struct {
	num   float64
	isNum bool
	obj   pdf.Object
}

func (rd *renderer) num(i int) float64 {
	if i < len(rd.ops) {
		if rd.ops[i].isNum {
			return rd.ops[i].num
		}
		if v, ok := pdf.Num(rd.ops[i].obj); ok {
			return v
		}
	}
	return 0
}

func (rd *renderer) nums() []float64 {
	out := make([]float64, 0, len(rd.ops))
	for _, o := range rd.ops {
		if o.isNum {
			out = append(out, o.num)
		} else if v, ok := pdf.Num(o.obj); ok {
			out = append(out, v)
		}
	}
	return out
}

func (rd *renderer) obj(i int) pdf.Object {
	if i < len(rd.ops) && !rd.ops[i].isNum {
		return rd.ops[i].obj
	}
	return nil
}

func (rd *renderer) last() pdf.Object {
	if n := len(rd.ops); n > 0 && !rd.ops[n-1].isNum {
		return rd.ops[n-1].obj
	}
	return nil
}

// run interprets a content stream (a form, a glyph, a pattern cell) with
// its resources, with operands of its own.
func (rd *renderer) run(data []byte, res pdf.Dict) {
	saved := rd.ops
	rd.ops = nil
	rd.interpret(data, res)
	rd.ops = saved
}

// interpret runs the operators of data, continuing the current operands.
func (rd *renderer) interpret(data []byte, res pdf.Dict) {
	p := pdf.NewParser(data, 0)
	for {
		if rd.steps++; rd.steps > MaxOperators {
			return
		}
		if rd.steps&0xFFF == 0 && rd.ctx.Err() != nil {
			return
		}
		p.SkipWS()
		if p.Pos >= len(data) {
			return
		}
		c := data[p.Pos]
		if c == '-' || c == '+' || c == '.' || (c >= '0' && c <= '9') {
			rd.ops = append(rd.ops, operand{num: scanFloat(p), isNum: true})
			continue
		}
		// Operators, read without allocating.
		if isLetter(c) || c == '\'' || c == '"' {
			end := p.Pos
			for end < len(data) && pdf.IsRegular(data[end]) {
				end++
			}
			if kw, ok := operators[string(data[p.Pos:end])]; ok {
				p.Pos = end
				if kw == "BI" {
					rd.inlineImage(p, res)
				} else {
					rd.exec(kw, res)
				}
				rd.ops = rd.ops[:0]
				continue
			}
		}
		o, err := p.ParseObject()
		if err != nil {
			p.Pos++
			rd.ops = rd.ops[:0]
			continue
		}
		if _, ok := o.(pdf.Keyword); ok {
			// An operator this renderer does not know: ignored with its
			// operands.
			rd.ops = rd.ops[:0]
			continue
		}
		if len(rd.ops) < 1024 {
			rd.ops = append(rd.ops, operand{obj: o})
		}
	}
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// operators are the operators interpret runs.
var operators = func() map[string]pdf.Keyword {
	m := map[string]pdf.Keyword{}
	for _, op := range []string{
		"q", "Q", "cm", "w", "J", "j", "M", "d", "gs", "ri", "i",
		"m", "l", "c", "v", "y", "h", "re",
		"S", "s", "f", "F", "f*", "B", "B*", "b", "b*", "n", "W", "W*",
		"CS", "cs", "SC", "SCN", "sc", "scn", "G", "g", "RG", "rg", "K", "k",
		"sh", "Do", "BMC", "BDC", "EMC", "MP", "DP", "BX", "EX", "BI",
		"BT", "ET", "Tc", "Tw", "Tz", "TL", "Tf", "Tr", "Ts", "Td", "TD", "Tm", "T*",
		"Tj", "TJ", "'", "\"", "d0", "d1",
	} {
		m[op] = pdf.Keyword(op)
	}
	return m
}()

func scanFloat(p *pdf.Parser) float64 {
	b := p.B
	neg := false
	for p.Pos < len(b) && (b[p.Pos] == '-' || b[p.Pos] == '+') {
		if b[p.Pos] == '-' {
			neg = !neg
		}
		p.Pos++
	}
	var v float64
	for p.Pos < len(b) && b[p.Pos] >= '0' && b[p.Pos] <= '9' {
		v = v*10 + float64(b[p.Pos]-'0')
		p.Pos++
	}
	if p.Pos < len(b) && b[p.Pos] == '.' {
		p.Pos++
		scale := 0.1
		for p.Pos < len(b) && b[p.Pos] >= '0' && b[p.Pos] <= '9' {
			v += float64(b[p.Pos]-'0') * scale
			scale *= 0.1
			p.Pos++
		}
	}
	for p.Pos < len(b) && pdf.IsRegular(b[p.Pos]) {
		p.Pos++
	}
	if neg {
		return -v
	}
	return v
}

func (rd *renderer) exec(op pdf.Keyword, res pdf.Dict) {
	gs := &rd.gs
	switch op {
	// Graphics state.
	case "q":
		if len(rd.stack) < 256 {
			rd.stack = append(rd.stack, rd.gs)
		}
	case "Q":
		if n := len(rd.stack); n > 0 {
			rd.gs = rd.stack[n-1]
			rd.stack = rd.stack[:n-1]
		}
	case "cm":
		if v := rd.nums(); len(v) == 6 {
			gs.ctm = raster.Matrix{v[0], v[1], v[2], v[3], v[4], v[5]}.Mul(gs.ctm)
		}
	case "w":
		gs.lineWidth = rd.num(0)
	case "J":
		gs.cap = raster.Cap(max(0, min(2, int(rd.num(0)))))
	case "j":
		gs.join = raster.Join(max(0, min(2, int(rd.num(0)))))
	case "M":
		gs.miter = rd.num(0)
	case "d":
		if a, ok := rd.obj(0).(pdf.Array); ok {
			gs.dash = gs.dash[:0:0]
			for _, e := range a {
				if v, ok := pdf.Num(e); ok {
					gs.dash = append(gs.dash, v)
				}
			}
			gs.dashPhase = rd.num(1)
		}
	case "gs":
		rd.extGState(res)
	// Path construction.
	case "m":
		rd.cur = raster.Point{X: rd.num(0), Y: rd.num(1)}
		rd.path.MoveTo(rd.cur.X, rd.cur.Y)
	case "l":
		rd.cur = raster.Point{X: rd.num(0), Y: rd.num(1)}
		rd.path.LineTo(rd.cur.X, rd.cur.Y)
	case "c":
		v := rd.nums()
		if len(v) == 6 {
			rd.path.CubeTo(v[0], v[1], v[2], v[3], v[4], v[5])
			rd.cur = raster.Point{X: v[4], Y: v[5]}
		}
	case "v":
		v := rd.nums()
		if len(v) == 4 {
			rd.path.CubeTo(rd.cur.X, rd.cur.Y, v[0], v[1], v[2], v[3])
			rd.cur = raster.Point{X: v[2], Y: v[3]}
		}
	case "y":
		v := rd.nums()
		if len(v) == 4 {
			rd.path.CubeTo(v[0], v[1], v[2], v[3], v[2], v[3])
			rd.cur = raster.Point{X: v[2], Y: v[3]}
		}
	case "h":
		rd.path.Close()
	case "re":
		v := rd.nums()
		if len(v) == 4 {
			x, y, w, h := v[0], v[1], v[2], v[3]
			rd.path.MoveTo(x, y)
			rd.path.LineTo(x+w, y)
			rd.path.LineTo(x+w, y+h)
			rd.path.LineTo(x, y+h)
			rd.path.Close()
			rd.cur = raster.Point{X: x, Y: y}
		}
	// Painting.
	case "S":
		rd.paint(false, true, false, false)
	case "s":
		rd.path.Close()
		rd.paint(false, true, false, false)
	case "f", "F":
		rd.paint(true, false, false, false)
	case "f*":
		rd.paint(true, false, true, false)
	case "B":
		rd.paint(true, true, false, false)
	case "B*":
		rd.paint(true, true, true, false)
	case "b":
		rd.path.Close()
		rd.paint(true, true, false, false)
	case "b*":
		rd.path.Close()
		rd.paint(true, true, true, false)
	case "n":
		rd.paint(false, false, false, true)
	case "W":
		rd.clipOp = 1
	case "W*":
		rd.clipOp = 2
	// Colour.
	case "CS":
		gs.strokeCS = rd.colorSpaceOf(rd.last(), res, 0)
		gs.strokeC, gs.strokePat = gs.strokeCS.initial(), nil
	case "cs":
		gs.fillCS = rd.colorSpaceOf(rd.last(), res, 0)
		gs.fillC, gs.fillPat = gs.fillCS.initial(), nil
	case "SC", "SCN":
		gs.strokeC, gs.strokePat = rd.nums(), nil
		if n, ok := rd.last().(pdf.Name); ok && gs.strokeCS.pattern {
			gs.strokePat, gs.strokeRes = patternOf(rd.r, res, n), res
		}
	case "sc", "scn":
		gs.fillC, gs.fillPat = rd.nums(), nil
		if n, ok := rd.last().(pdf.Name); ok && gs.fillCS.pattern {
			gs.fillPat, gs.fillRes = patternOf(rd.r, res, n), res
		}
	case "G":
		gs.strokeCS, gs.strokeC, gs.strokePat = deviceGray, rd.nums(), nil
	case "g":
		gs.fillCS, gs.fillC, gs.fillPat = deviceGray, rd.nums(), nil
	case "RG":
		gs.strokeCS, gs.strokeC, gs.strokePat = deviceRGB, rd.nums(), nil
	case "rg":
		gs.fillCS, gs.fillC, gs.fillPat = deviceRGB, rd.nums(), nil
	case "K":
		gs.strokeCS, gs.strokeC, gs.strokePat = deviceCMYK, rd.nums(), nil
	case "k":
		gs.fillCS, gs.fillC, gs.fillPat = deviceCMYK, rd.nums(), nil
	case "sh":
		if n, ok := rd.last().(pdf.Name); ok && rd.hidden == 0 {
			rd.shade(rd.r.Dict(res["Shading"])[n], res)
		}
	// XObjects and marked content.
	case "Do":
		if n, ok := rd.last().(pdf.Name); ok {
			rd.doXObject(n, res)
		}
	case "BMC":
		rd.marked = append(rd.marked, false)
	case "BDC":
		hide := false
		if tag, _ := rd.obj(0).(pdf.Name); tag == "OC" {
			var props pdf.Object = rd.obj(1)
			if n, ok := props.(pdf.Name); ok {
				props = rd.r.Dict(res["Properties"])[n]
			}
			hide = !rd.visible(props)
		}
		rd.marked = append(rd.marked, hide)
		if hide {
			rd.hidden++
		}
	case "EMC":
		if n := len(rd.marked); n > 0 {
			if rd.marked[n-1] {
				rd.hidden--
			}
			rd.marked = rd.marked[:n-1]
		}
	default:
		rd.textOp(op, res)
	}
}

// patternOf looks a pattern up by name in res.
func patternOf(r *pdf.Reader, res pdf.Dict, n pdf.Name) pdf.Object {
	return r.Dict(res["Pattern"])[n]
}

// paint fills and/or strokes the current path, then applies a pending
// clip and starts a new path.
func (rd *renderer) paint(fill, stroke, evenOdd, none bool) {
	gs := &rd.gs
	if rd.hidden == 0 && !rd.path.Empty() {
		if fill {
			rd.fillPath(&rd.path, gs.ctm, evenOdd)
		}
		if stroke {
			rd.strokePath(&rd.path, gs.ctm)
		}
	}
	if rd.clipOp != 0 && !rd.path.Empty() {
		rd.dev.Reset()
		rd.dev.AppendTransformed(&rd.path, gs.ctm)
		rule := raster.NonZero
		if rd.clipOp == 2 {
			rule = raster.EvenOdd
		}
		gs.clip = raster.ClipMask(&rd.rast, &rd.dev, rule, gs.clip)
	}
	rd.clipOp = 0
	rd.path.Reset()
}

// fillPath fills path (user space, transformed by m) with the fill paint.
func (rd *renderer) fillPath(p *raster.Path, m raster.Matrix, evenOdd bool) {
	rd.dev.Reset()
	rd.dev.AppendTransformed(p, m)
	rule := raster.NonZero
	if evenOdd {
		rule = raster.EvenOdd
	}
	gs := &rd.gs
	if gs.fillCS.pattern {
		rd.fillPattern(&rd.dev, rule, gs.fillPat, gs.fillRes, gs.fillC, gs.fillCS, gs.fillAlpha)
		return
	}
	if gs.fillCS.none {
		return
	}
	cr, cg, cb := gs.fillCS.rgb(gs.fillC)
	rd.fill(&rd.dev, rule, gs.clip, raster.Paint{R: cr, G: cg, B: cb, Alpha: gs.fillAlpha,
		Over: rd.overprint(gs.fillOP, gs.fillCS, gs.fillC)})
}

// strokePath strokes path (user space, transformed by m) with the
// stroke paint.
func (rd *renderer) strokePath(p *raster.Path, m raster.Matrix) {
	gs := &rd.gs
	rd.dev.Reset()
	visible := gs.clip.Rect.Intersect(rd.canvas.Bounds())
	if visible.Empty() {
		return // clipped away
	}
	raster.StrokeOutline(p, raster.Stroke{Width: gs.lineWidth, Cap: gs.cap, Join: gs.join, MiterLimit: gs.miter,
		Dash: gs.dash, DashPhase: gs.dashPhase, MinWidth: rd.opts.MinLineWidth,
		Visible: visible}, m, &rd.dev)
	if gs.strokeCS.pattern {
		rd.fillPattern(&rd.dev, raster.NonZero, gs.strokePat, gs.strokeRes, gs.strokeC, gs.strokeCS, gs.strokeAlp)
		return
	}
	if gs.strokeCS.none {
		return
	}
	cr, cg, cb := gs.strokeCS.rgb(gs.strokeC)
	rd.fill(&rd.dev, raster.NonZero, gs.clip, raster.Paint{R: cr, G: cg, B: cb, Alpha: gs.strokeAlp,
		Over: rd.overprint(gs.strokeOP, gs.strokeCS, gs.strokeC)})
}

func (rd *renderer) extGState(res pdf.Dict) {
	name, ok := rd.last().(pdf.Name)
	if !ok {
		return
	}
	r := rd.r
	d := r.Dict(r.Dict(res["ExtGState"])[name])
	if d == nil {
		return
	}
	gs := &rd.gs
	if v, ok := pdf.Num(r.Resolve(d["LW"])); ok {
		gs.lineWidth = v
	}
	if v, ok := pdf.Num(r.Resolve(d["LC"])); ok {
		gs.cap = raster.Cap(max(0, min(2, int(v))))
	}
	if v, ok := pdf.Num(r.Resolve(d["LJ"])); ok {
		gs.join = raster.Join(max(0, min(2, int(v))))
	}
	if v, ok := pdf.Num(r.Resolve(d["ML"])); ok {
		gs.miter = v
	}
	if a := r.Array(d["D"]); len(a) == 2 {
		gs.dash = gs.dash[:0:0]
		for _, e := range r.Array(a[0]) {
			if v, ok := pdf.Num(r.Resolve(e)); ok {
				gs.dash = append(gs.dash, v)
			}
		}
		gs.dashPhase = r.Num(a[1], 0)
	}
	if v, ok := pdf.Num(r.Resolve(d["CA"])); ok {
		gs.strokeAlp = clamp01(v)
	}
	if v, ok := pdf.Num(r.Resolve(d["ca"])); ok {
		gs.fillAlpha = clamp01(v)
	}
	switch v := r.Resolve(d["BM"]).(type) {
	case pdf.Name:
		if m, ok := raster.BlendModeNamed(string(v)); ok {
			gs.blend = m
		}
	case pdf.Array:
		// The first mode the reader knows.
		for _, e := range v {
			if m, ok := raster.BlendModeNamed(string(r.Name(e))); ok {
				gs.blend = m
				break
			}
		}
	}
	if b, ok := r.Resolve(d["OP"]).(pdf.Boolean); ok {
		gs.strokeOP = bool(b)
		if _, set := d["op"]; !set {
			gs.fillOP = bool(b)
		}
	}
	if b, ok := r.Resolve(d["op"]).(pdf.Boolean); ok {
		gs.fillOP = bool(b)
	}
	if v, ok := pdf.Num(r.Resolve(d["OPM"])); ok {
		gs.opm = int(v)
	}
	if o, ok := d["SMask"]; ok {
		if sd := r.Dict(o); sd != nil {
			gs.smask = rd.softMask(o, sd, res)
		} else {
			gs.smask = nil // None
		}
	}
	if fa := r.Array(d["Font"]); len(fa) == 2 {
		gs.font = rd.fonts.Get(fa[0])
		gs.size = r.Num(fa[1], gs.size)
	}
}

// omit records that something on the page could not be drawn.
func (rd *renderer) omit(what string) {
	if rd.omits[what] || len(rd.omitted) >= 64 {
		return
	}
	if rd.omits == nil {
		rd.omits = map[string]bool{}
	}
	rd.omits[what] = true
	rd.omitted = append(rd.omitted, what)
}

// fill paints p through the graphics state's blend mode and soft mask.
func (rd *renderer) fill(p *raster.Path, rule raster.FillRule, clip raster.Clip, paint raster.Paint) {
	paint.Blend = rd.gs.blend
	if m := rd.gs.smask; m != nil {
		c := &rd.masked
		if c.mask != m || c.in.Rect != clip.Rect || c.in.Mask != clip.Mask {
			c.in, c.mask, c.out = clip, m, raster.WithMask(clip, m)
		}
		clip = c.out
	}
	rd.canvas.Fill(&rd.rast, p, rule, clip, paint)
}

// maxMaskPixels bounds the canvas a soft mask's group is drawn on; a
// larger mask is drawn at a lower resolution and scaled up.
const maxMaskPixels = 16 << 20

// softMask makes the soft mask a graphics state's SMask dictionary d
// sets (ISO 32000-2 §11.6.5.2): its group drawn in the current CTM, then
// the luminosity or the opacity of every pixel.
func (rd *renderer) softMask(o pdf.Object, d, res pdf.Dict) *raster.Mask {
	r := rd.r
	g := r.Stream(d["G"])
	if g == nil || rd.depth >= 32 {
		return nil
	}
	alpha := r.Name(d["S"]) == "Alpha"
	area := rd.gs.clip.Rect.Intersect(rd.canvas.Bounds())
	if m := rd.gs.clip.Mask; m != nil {
		area = area.Intersect(m.R)
	}
	// Outside the group nothing is drawn: the mask there is the
	// backdrop's, which is fully masking unless a luminosity mask has a
	// backdrop other than black.
	var bg [3]uint8
	if !alpha {
		if bc := r.Numbers(d["BC"]); len(bc) > 0 {
			if cs := rd.colorSpaceOf(r.Dict(g.Dict["Group"])["CS"], res, 0); cs != nil && cs.n == len(bc) {
				bg[0], bg[1], bg[2] = cs.rgb(bc)
			}
		}
	}
	gm := rd.gs.ctm
	if v := r.Numbers(g.Dict["Matrix"]); len(v) == 6 {
		gm = raster.Matrix{v[0], v[1], v[2], v[3], v[4], v[5]}.Mul(gm)
	}
	if bb := r.Numbers(g.Dict["BBox"]); len(bb) == 4 && bg == [3]uint8{} {
		lo := raster.Point{X: math.Inf(1), Y: math.Inf(1)}
		hi := raster.Point{X: math.Inf(-1), Y: math.Inf(-1)}
		for _, p := range []raster.Point{{X: bb[0], Y: bb[1]}, {X: bb[2], Y: bb[1]}, {X: bb[2], Y: bb[3]}, {X: bb[0], Y: bb[3]}} {
			q := gm.Apply(p)
			lo.X, lo.Y = math.Min(lo.X, q.X), math.Min(lo.Y, q.Y)
			hi.X, hi.Y = math.Max(hi.X, q.X), math.Max(hi.Y, q.Y)
		}
		if lo.X > -1e9 && hi.X < 1e9 && lo.Y > -1e9 && hi.Y < 1e9 {
			area = area.Intersect(raster.Rect{X0: int(math.Floor(lo.X)), Y0: int(math.Floor(lo.Y)),
				X1: int(math.Ceil(hi.X)), Y1: int(math.Ceil(hi.Y))})
		}
	}
	if area.Empty() {
		return &raster.Mask{}
	}
	// Pages often set the same soft mask again and again.
	lm := &rd.lastMask
	ref, isRef := o.(pdf.Ref)
	if isRef && lm.m != nil && lm.ref == ref && lm.ctm == rd.gs.ctm && lm.area == area {
		return lm.m
	}
	w, h := area.X1-area.X0, area.Y1-area.Y0
	k := 1
	for (w/k+1)*(h/k+1) > maxMaskPixels {
		k++
	}
	sw, sh := (w+k-1)/k, (h+k-1)/k
	sub := raster.NewCanvas(sw, sh, color.RGBA{bg[0], bg[1], bg[2], 255})
	sub.Shape = alpha

	savedCanvas, savedGS, savedStack := rd.canvas, rd.gs, len(rd.stack)
	shift := raster.Matrix{1 / float64(k), 0, 0, 1 / float64(k), -float64(area.X0) / float64(k), -float64(area.Y0) / float64(k)}
	rd.canvas = sub
	rd.gs = newGState(savedGS.ctm.Mul(shift), sub.Bounds())
	gref, _ := d["G"].(pdf.Ref)
	rd.drawForm(g, gref, res, raster.Matrix{})
	rd.canvas, rd.gs = savedCanvas, savedGS
	rd.stack = rd.stack[:min(savedStack, len(rd.stack))]

	var tr *function
	if t := r.Resolve(d["TR"]); t != nil && r.Name(t) != "Identity" {
		tr = rd.functionOf(t, 0)
	}
	var lut [256]byte
	for v := range lut {
		lut[v] = byte(v)
		if tr != nil {
			if out := tr.eval([]float64{float64(v) / 255}, 1); len(out) > 0 {
				lut[v] = to8(out[0])
			}
		}
	}
	m := &raster.Mask{R: area, A: make([]byte, w*h)}
	for y := 0; y < h; y++ {
		srow := sub.Pix[3*(y/k)*sw:]
		row := m.A[y*w : (y+1)*w]
		for x := range row {
			p := srow[3*(x/k) : 3*(x/k)+3]
			v := p[0]
			if !alpha {
				v = byte((30*uint32(p[0]) + 59*uint32(p[1]) + 11*uint32(p[2]) + 50) / 100)
			}
			row[x] = lut[v]
		}
	}
	if isRef {
		lm.ref, lm.ctm, lm.area, lm.m = ref, rd.gs.ctm, area, m
	}
	return m
}

// ---- XObjects ----

func (rd *renderer) doXObject(name pdf.Name, res pdf.Dict) {
	r := rd.r
	xo := r.Dict(res["XObject"])[name]
	s := r.Stream(xo)
	if s == nil {
		return
	}
	if oc := s.Dict["OC"]; oc != nil && !rd.visible(oc) {
		return
	}
	switch r.Name(s.Dict["Subtype"]) {
	case "Image":
		if rd.hidden == 0 {
			rd.drawImage(s, res)
		}
	case "Form":
		ref, _ := xo.(pdf.Ref)
		rd.drawForm(s, ref, res, raster.Matrix{})
	}
}

// drawForm runs a form XObject: its matrix, its bounding box as a clip,
// its resources. extra, when not zero, is a further transformation
// before the CTM (annotations).
func (rd *renderer) drawForm(s *pdf.Stream, ref pdf.Ref, res pdf.Dict, extra raster.Matrix) {
	r := rd.r
	if rd.depth >= 32 || (ref != (pdf.Ref{}) && rd.active[ref]) {
		return
	}
	dec, err := r.DecodeStream(s)
	if err != nil && len(dec.Data) == 0 {
		return
	}
	savedGS, savedStack := rd.gs, len(rd.stack)
	savedTm, savedTlm, savedPath, savedBase := rd.tm, rd.tlm, rd.path, rd.patBase
	rd.path = raster.Path{}
	if extra != (raster.Matrix{}) {
		rd.gs.ctm = extra.Mul(rd.gs.ctm)
	}
	if m := r.Numbers(s.Dict["Matrix"]); len(m) == 6 {
		rd.gs.ctm = raster.Matrix{m[0], m[1], m[2], m[3], m[4], m[5]}.Mul(rd.gs.ctm)
	}
	rd.patBase = rd.gs.ctm
	if bb := r.Numbers(s.Dict["BBox"]); len(bb) == 4 {
		var p raster.Path
		p.MoveTo(bb[0], bb[1])
		p.LineTo(bb[2], bb[1])
		p.LineTo(bb[2], bb[3])
		p.LineTo(bb[0], bb[3])
		p.Close()
		p.Transform(rd.gs.ctm)
		rd.gs.clip = raster.ClipMask(&rd.rast, &p, raster.NonZero, rd.gs.clip)
	}
	formRes := r.Dict(s.Dict["Resources"])
	if formRes == nil {
		formRes = res
	}
	if ref != (pdf.Ref{}) {
		rd.active[ref] = true
	}
	parent, layer := rd.canvas, rd.groupLayer(s, formRes)
	if layer != nil {
		// The group's own content starts with no alpha, blend mode or
		// soft mask: those apply to the group as a whole (§11.6.6).
		rd.canvas = layer
		rd.gs.fillAlpha, rd.gs.strokeAlp, rd.gs.blend, rd.gs.smask = 1, 1, raster.Normal, nil
	}
	rd.depth++
	rd.run(dec.Data, formRes)
	rd.depth--
	if layer != nil {
		rd.canvas = parent
		parent.Composite(layer, savedGS.fillAlpha, savedGS.blend, savedGS.smask)
	}
	if ref != (pdf.Ref{}) {
		delete(rd.active, ref)
	}
	rd.gs = savedGS
	rd.stack = rd.stack[:min(savedStack, len(rd.stack))]
	rd.tm, rd.tlm, rd.path, rd.patBase = savedTm, savedTlm, savedPath, savedBase
}

// maxLayerBytes bounds the memory one transparency group drawn apart may
// take; a larger group is drawn straight onto what lies beneath it.
const maxLayerBytes = 96 << 20

// groupLayer returns the canvas a transparency group form is drawn on
// apart, or nil when drawing it straight onto the page gives the same
// result: a group is drawn apart when it is a knockout group, when it
// is painted at an opacity, blend mode or soft mask that applies to it
// as a whole, or when it is isolated and its content blends.
func (rd *renderer) groupLayer(s *pdf.Stream, res pdf.Dict) *raster.Canvas {
	r := rd.r
	g := r.Dict(s.Dict["Group"])
	if g == nil || r.Name(g["S"]) != "Transparency" || rd.hidden > 0 {
		return nil
	}
	isolated, _ := r.Resolve(g["I"]).(pdf.Boolean)
	knockout, _ := r.Resolve(g["K"]).(pdf.Boolean)
	gs := rd.gs
	if !bool(knockout) && gs.fillAlpha >= 1 && gs.blend == raster.Normal && gs.smask == nil && !(bool(isolated) && blends(r, res)) {
		return nil
	}
	area := gs.clip.Rect.Intersect(rd.canvas.Bounds())
	if m := gs.clip.Mask; m != nil {
		area = area.Intersect(m.R)
	}
	if area.Empty() {
		return nil
	}
	per := 4
	if !isolated {
		per += 3
	}
	if knockout {
		per += 4
	}
	if (area.X1-area.X0)*(area.Y1-area.Y0) > maxLayerBytes/per {
		return nil
	}
	return raster.NewLayer(rd.canvas, area, bool(isolated), bool(knockout))
}

// blends reports whether resources set a blend mode other than Normal.
func blends(r *pdf.Reader, res pdf.Dict) bool {
	for _, o := range r.Dict(res["ExtGState"]) {
		bm := r.Resolve(r.Dict(o)["BM"])
		if a, ok := bm.(pdf.Array); ok && len(a) > 0 {
			bm = r.Resolve(a[0])
		}
		if n, ok := bm.(pdf.Name); ok && n != "Normal" && n != "Compatible" {
			return true
		}
	}
	return false
}

// ---- optional content (§8.11) ----

// hiddenGroups returns the optional content groups the document's
// default configuration turns off.
func (rd *renderer) hiddenGroups() map[pdf.Ref]bool {
	r := rd.r
	off := map[pdf.Ref]bool{}
	ocp := r.Dict(r.Catalog()["OCProperties"])
	d := r.Dict(ocp["D"])
	if d == nil {
		return off
	}
	if r.Name(d["BaseState"]) == "OFF" {
		for _, g := range r.Array(ocp["OCGs"]) {
			if ref, ok := g.(pdf.Ref); ok {
				off[ref] = true
			}
		}
		for _, g := range r.Array(d["ON"]) {
			if ref, ok := g.(pdf.Ref); ok {
				delete(off, ref)
			}
		}
	}
	for _, g := range r.Array(d["OFF"]) {
		if ref, ok := g.(pdf.Ref); ok {
			off[ref] = true
		}
	}
	return off
}

// visible reports whether optional content o (a group or membership
// dictionary) is shown.
func (rd *renderer) visible(o pdf.Object) bool {
	r := rd.r
	ref, isRef := o.(pdf.Ref)
	d := r.Dict(o)
	if d == nil {
		return true
	}
	switch r.Name(d["Type"]) {
	case "OCG":
		return !(isRef && rd.ocOff[ref])
	case "OCMD":
		var groups []pdf.Object
		switch g := d["OCGs"].(type) {
		case pdf.Array:
			groups = g
		case nil:
		default:
			groups = []pdf.Object{g}
		}
		if a := r.Array(d["OCGs"]); len(a) > 0 {
			groups = a
		}
		on, all := 0, 0
		for _, g := range groups {
			gr, ok := g.(pdf.Ref)
			if !ok {
				continue
			}
			all++
			if !rd.ocOff[gr] {
				on++
			}
		}
		if all == 0 {
			return true
		}
		switch r.Name(d["P"]) {
		case "AllOn":
			return on == all
		case "AnyOff":
			return on < all
		case "AllOff":
			return on == 0
		}
		return on > 0 // AnyOn
	}
	return true
}

// ---- annotations (§12.5.5) ----

func (rd *renderer) annotations(pg pdf.Page) {
	r := rd.r
	need := rd.needAppearances()
	for _, a := range r.Array(pg.Dict["Annots"]) {
		d := r.Dict(a)
		if d == nil || r.Name(d["Subtype"]) == "Popup" {
			continue
		}
		flags := r.Int(d["F"], 0)
		if flags&(2|32) != 0 { // Hidden, NoView
			continue
		}
		if oc := d["OC"]; oc != nil && !rd.visible(oc) {
			continue
		}
		ap := r.Resolve(r.Dict(d["AP"])["N"])
		var s *pdf.Stream
		switch v := ap.(type) {
		case *pdf.Stream:
			s = v
		case pdf.Dict:
			s = r.Stream(v[r.Name(d["AS"])])
		}
		ref, _ := r.Dict(d["AP"])["N"].(pdf.Ref)
		if built := rd.widgetAppearance(d, s, need); built != s {
			s, ref = built, pdf.Ref{}
		}
		rect := r.Numbers(d["Rect"])
		if s == nil || len(rect) != 4 {
			continue
		}
		bb := r.Numbers(s.Dict["BBox"])
		if len(bb) != 4 {
			continue
		}
		m := raster.Identity
		if v := r.Numbers(s.Dict["Matrix"]); len(v) == 6 {
			m = raster.Matrix{v[0], v[1], v[2], v[3], v[4], v[5]}
		}
		// The form's bounding box, transformed by its matrix, is fitted
		// to the annotation's rectangle.
		lo := raster.Point{X: math.Inf(1), Y: math.Inf(1)}
		hi := raster.Point{X: math.Inf(-1), Y: math.Inf(-1)}
		for _, p := range []raster.Point{{X: bb[0], Y: bb[1]}, {X: bb[2], Y: bb[1]}, {X: bb[2], Y: bb[3]}, {X: bb[0], Y: bb[3]}} {
			q := m.Apply(p)
			lo.X, lo.Y = math.Min(lo.X, q.X), math.Min(lo.Y, q.Y)
			hi.X, hi.Y = math.Max(hi.X, q.X), math.Max(hi.Y, q.Y)
		}
		x0, y0 := math.Min(rect[0], rect[2]), math.Min(rect[1], rect[3])
		x1, y1 := math.Max(rect[0], rect[2]), math.Max(rect[1], rect[3])
		sx, sy := 1.0, 1.0
		if hi.X > lo.X {
			sx = (x1 - x0) / (hi.X - lo.X)
		}
		if hi.Y > lo.Y {
			sy = (y1 - y0) / (hi.Y - lo.Y)
		}
		fit := raster.Matrix{sx, 0, 0, sy, x0 - lo.X*sx, y0 - lo.Y*sy}
		rd.gs = newGState(rd.base, rd.canvas.Bounds())
		rd.stack = rd.stack[:0]
		rd.drawForm(s, ref, pg.Resources, fit)
	}
}
