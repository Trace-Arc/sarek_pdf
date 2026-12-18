package render

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Trace-Arc/sarek_pdf/internal/font"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// Appearances of form fields that the file does not give (ISO 32000-2
// §12.7.4.3, §12.7.5): a widget without an appearance stream, or every
// text and choice field when the form asks readers to build them
// (NeedAppearances). The appearance is a form XObject made here, drawn
// like any other: background and border from the widget's appearance
// characteristics (MK, BS), then the field's value in the font, size
// and colour of its default appearance string (DA).

// Field flags (Table 227, 229, 231, 233).
const (
	ffMultiline  = 1 << 12
	ffPassword   = 1 << 13
	ffRadio      = 1 << 15
	ffPushbutton = 1 << 16
	ffCombo      = 1 << 17
	ffComb       = 1 << 24
)

// field is what drawing a widget's appearance needs of its field.
type field struct {
	typ    pdf.Name // Tx, Ch, Btn, Sig
	flags  int
	value  pdf.Object
	da     string
	q      int
	maxLen int
	opt    pdf.Array
	top    int // TI
	sel    pdf.Array
}

// inherited looks key up in the widget and its ancestors.
func (rd *renderer) inherited(d pdf.Dict, key pdf.Name) pdf.Object {
	for i := 0; d != nil && i < 32; i++ {
		if v, ok := d[key]; ok {
			return rd.r.Resolve(v)
		}
		d = rd.r.Dict(d["Parent"])
	}
	return nil
}

func (rd *renderer) fieldOf(d pdf.Dict) field {
	r := rd.r
	acro := r.Dict(r.Catalog()["AcroForm"])
	f := field{typ: r.Name(rd.inherited(d, "FT")), value: rd.inherited(d, "V")}
	if v, ok := pdf.Num(rd.inherited(d, "Ff")); ok {
		f.flags = int(v)
	}
	da := rd.inherited(d, "DA")
	if da == nil {
		da = r.Resolve(acro["DA"])
	}
	if s, ok := da.(pdf.String); ok {
		f.da = string(s)
	}
	q := rd.inherited(d, "Q")
	if q == nil {
		q = r.Resolve(acro["Q"])
	}
	if v, ok := pdf.Num(q); ok {
		f.q = int(v)
	}
	if v, ok := pdf.Num(rd.inherited(d, "MaxLen")); ok {
		f.maxLen = int(v)
	}
	f.opt, _ = rd.inherited(d, "Opt").(pdf.Array)
	if v, ok := pdf.Num(rd.inherited(d, "TI")); ok {
		f.top = int(v)
	}
	f.sel, _ = rd.inherited(d, "I").(pdf.Array)
	return f
}

// needAppearances reports whether the form asks readers to build the
// fields' appearances.
func (rd *renderer) needAppearances() bool {
	b, _ := rd.r.Resolve(rd.r.Dict(rd.r.Catalog()["AcroForm"])["NeedAppearances"]).(pdf.Boolean)
	return bool(b)
}

// widgetAppearance returns the appearance to draw for widget d, whose
// file appearance is s (nil if none): s itself, or one built for it.
func (rd *renderer) widgetAppearance(d pdf.Dict, s *pdf.Stream, need bool) *pdf.Stream {
	r := rd.r
	if r.Name(d["Subtype"]) != "Widget" {
		return s
	}
	f := rd.fieldOf(d)
	switch f.typ {
	case "Tx", "Ch":
		if s != nil && !need {
			return s
		}
	case "Btn":
		if s != nil {
			return s
		}
	default:
		return s
	}
	rect := r.Numbers(d["Rect"])
	if len(rect) != 4 {
		return s
	}
	w, h := math.Abs(rect[2]-rect[0]), math.Abs(rect[3]-rect[1])
	if w <= 0 || h <= 0 || w > 1e5 || h > 1e5 {
		return s
	}
	mk := r.Dict(d["MK"])
	rot := ((r.Int(mk["R"], 0) % 360) + 360) % 360 / 90 * 90
	if rot == 90 || rot == 270 {
		w, h = h, w
	}
	res := pdf.Dict{}
	for k, v := range r.Dict(r.Dict(r.Catalog()["AcroForm"])["DR"]) {
		res[k] = v
	}
	var b strings.Builder
	if s != nil {
		// Rebuild only the variable text of the file's appearance; its
		// own resources come first.
		for k, v := range r.Dict(s.Dict["Resources"]) {
			res[k] = v
		}
		if dec, err := r.Decode(s); err == nil {
			text := rd.variableText(f, d, mk, res, w, h, 0)
			b.WriteString(replaceTx(string(dec), text))
		}
	} else {
		bw := rd.frame(&b, d, mk, w, h)
		switch f.typ {
		case "Btn":
			rd.button(&b, f, d, mk, res, w, h, bw)
		default:
			b.WriteString(rd.variableText(f, d, mk, res, w, h, bw))
		}
	}
	dict := pdf.Dict{"Type": pdf.Name("XObject"), "Subtype": pdf.Name("Form"),
		"BBox": pdf.Array{pdf.Real(0), pdf.Real(0), pdf.Real(w), pdf.Real(h)}, "Resources": res}
	switch rot {
	case 90:
		dict["Matrix"] = pdf.Array{pdf.Integer(0), pdf.Integer(1), pdf.Integer(-1), pdf.Integer(0), pdf.Real(h), pdf.Integer(0)}
	case 180:
		dict["Matrix"] = pdf.Array{pdf.Integer(-1), pdf.Integer(0), pdf.Integer(0), pdf.Integer(-1), pdf.Real(w), pdf.Real(h)}
	case 270:
		dict["Matrix"] = pdf.Array{pdf.Integer(0), pdf.Integer(-1), pdf.Integer(1), pdf.Integer(0), pdf.Integer(0), pdf.Real(w)}
	}
	return &pdf.Stream{Dict: dict, Raw: []byte(b.String())}
}

// replaceTx puts text in place of the /Tx BMC … EMC section of an
// appearance's content, or after it when it has none (§12.7.4.3).
func replaceTx(content, text string) string {
	i := strings.Index(content, "/Tx BMC")
	if i < 0 {
		return content + "\n" + text
	}
	depth, j := 0, i+len("/Tx BMC")
	for j < len(content) {
		switch {
		case strings.HasPrefix(content[j:], "BMC") || strings.HasPrefix(content[j:], "BDC"):
			depth++
			j += 3
		case strings.HasPrefix(content[j:], "EMC"):
			if depth == 0 {
				return content[:i] + text + content[j+3:]
			}
			depth--
			j += 3
		default:
			j++
		}
	}
	return content[:i] + text
}

// colour returns the operator setting an MK colour array, nil if none
// (Table 192: 1 grey, 3 RGB, 4 CMYK components).
func colour(a []float64, stroke bool) string {
	ops := [...]string{1: "g", 3: "rg", 4: "k"}
	if len(a) >= len(ops) || ops[len(a)] == "" {
		return ""
	}
	op := ops[len(a)]
	if stroke {
		op = strings.ToUpper(op)
	}
	var b strings.Builder
	for _, v := range a {
		fmt.Fprintf(&b, "%s ", num(v))
	}
	return b.String() + op
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// frame draws the widget's background and border, and returns the
// border's width.
func (rd *renderer) frame(b *strings.Builder, d, mk pdf.Dict, w, h float64) float64 {
	r := rd.r
	if bg := colour(r.Numbers(mk["BG"]), false); bg != "" {
		fmt.Fprintf(b, "q %s 0 0 %s %s re f Q\n", bg, num(w), num(h))
	}
	bc := colour(r.Numbers(mk["BC"]), true)
	bs := r.Dict(d["BS"])
	bw := 1.0
	if v, ok := pdf.Num(r.Resolve(bs["W"])); ok {
		bw = v
	} else if a := r.Numbers(d["Border"]); len(a) >= 3 {
		bw = a[2]
	}
	if bc == "" || bw <= 0 {
		return 0
	}
	bw = math.Min(bw, math.Min(w, h)/2)
	switch r.Name(bs["S"]) {
	case "U":
		fmt.Fprintf(b, "q %s %s w 0 %s m %s %s l S Q\n", bc, num(bw), num(bw/2), num(w), num(bw/2))
	case "D":
		dash := "3"
		if a := r.Numbers(bs["D"]); len(a) > 0 {
			var parts []string
			for _, v := range a {
				parts = append(parts, num(v))
			}
			dash = strings.Join(parts, " ")
		}
		fmt.Fprintf(b, "q %s %s w [%s] 0 d %s %s %s %s re S Q\n", bc, num(bw), dash, num(bw/2), num(bw/2), num(w-bw), num(h-bw))
	default:
		fmt.Fprintf(b, "q %s %s w %s %s %s %s re S Q\n", bc, num(bw), num(bw/2), num(bw/2), num(w-bw), num(h-bw))
	}
	return bw
}

// da is a parsed default appearance string: its operators with the font
// and size taken out.
type da struct {
	font pdf.Name
	size float64
	ops  string // the other operators, as written
	fill string // the fill colour operator, if any
}

func parseDA(s string) da {
	var out da
	toks := strings.Fields(s)
	var keep []string
	var args []string
	for _, t := range toks {
		switch t {
		case "Tf":
			if len(args) >= 2 {
				out.font = pdf.Name(strings.TrimPrefix(args[len(args)-2], "/"))
				out.size, _ = strconv.ParseFloat(args[len(args)-1], 64)
			}
			args = nil
		case "Tm":
			args = nil // positioned here instead
		case "g", "rg", "k":
			out.fill = strings.Join(append(args, t), " ")
			keep = append(keep, args...)
			keep = append(keep, t)
			args = nil
		default:
			if t != "" && (t[0] == '/' || t[0] == '-' || t[0] == '.' || (t[0] >= '0' && t[0] <= '9')) {
				args = append(args, t)
				continue
			}
			keep = append(keep, args...)
			keep = append(keep, t)
			args = nil
		}
	}
	out.ops = strings.Join(keep, " ")
	return out
}

// textFont is the font a field's text is drawn in, with what laying it
// out needs.
type textFont struct {
	f       *font.Font
	gf      *glyphFont
	ascent  float64 // per unit of size
	descent float64
}

func (rd *renderer) textFont(res pdf.Dict, name pdf.Name) *textFont {
	f := rd.fonts.Get(rd.r.Dict(res["Font"])[name])
	if f == nil {
		return nil
	}
	tf := &textFont{f: f, gf: rd.glyphFont(f), ascent: f.Ascent, descent: f.Descent}
	if tf.ascent <= 0 || tf.ascent > 2 {
		tf.ascent = 0.75
	}
	if tf.descent >= 0 || tf.descent < -1 {
		tf.descent = -0.25
	}
	return tf
}

// encode returns text's codes in the font and its width per unit of
// size; characters the font cannot show are reported as left out.
func (rd *renderer) encode(tf *textFont, text string) ([]byte, float64) {
	b, missing := tf.f.Encode(text)
	if len(missing) > 0 {
		rd.omit("form field text in font " + tf.f.Name + ", which has no code for some of its characters")
	}
	w := 0.0
	tf.f.Decode(b, func(g font.Glyph) { w += tf.gf.advance(g) })
	return b, w
}

func hexString(b []byte) string { return fmt.Sprintf("<%X>", b) }

// textValue is a field's value as text: a text string, or a name (as
// some writers give a choice).
func textValue(o pdf.Object) string {
	switch v := o.(type) {
	case pdf.String:
		return pdf.TextString(v)
	case pdf.Name:
		return string(v)
	case pdf.Array:
		if len(v) > 0 {
			return textValue(v[0])
		}
	}
	return ""
}

// variableText lays out the field's value (§12.7.4.3) inside a border
// of width bw.
func (rd *renderer) variableText(f field, d, mk pdf.Dict, res pdf.Dict, w, h, bw float64) string {
	r := rd.r
	a := parseDA(f.da)
	tf := rd.textFont(res, a.font)
	if tf == nil {
		if f.da != "" {
			rd.omit("form field text in a font the form does not give")
		}
		return "/Tx BMC EMC"
	}
	pad := 2 + bw
	if bw == 0 {
		pad = 2
	}
	inner := [4]float64{pad, pad, w - 2*pad, h - 2*pad}
	var lines []string
	listBox := f.typ == "Ch" && f.flags&ffCombo == 0
	value := textValue(f.value)
	switch {
	case listBox:
		for _, o := range f.opt {
			lines = append(lines, optionText(r, o))
		}
	case f.typ == "Ch":
		value = choiceDisplay(r, f.opt, value)
		lines = []string{value}
	case f.flags&ffPassword != 0:
		lines = []string{strings.Repeat("*", len([]rune(value)))}
	default:
		value = strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n")
		lines = []string{value}
	}
	multiline := f.typ == "Tx" && f.flags&ffMultiline != 0 && f.flags&ffPassword == 0
	// A comb of more cells than could be seen is laid out as plain text.
	comb := f.typ == "Tx" && f.flags&(ffComb|ffMultiline|ffPassword) == ffComb && f.maxLen > 0 && f.maxLen <= 1000
	size := a.size
	lineH := func(s float64) float64 { return (tf.ascent - tf.descent) * s }
	if multiline {
		if size <= 0 {
			// Auto size: the largest up to 12 at which the text fits.
			size = 12
			for ; size > 4; size -= 0.5 {
				if float64(len(rd.wrap(tf, value, size, inner[2])))*lineH(size) <= inner[3] {
					break
				}
			}
		}
		lines = rd.wrap(tf, value, size, inner[2])
	} else if size <= 0 {
		// Auto size: as tall as the field allows, narrowed to fit.
		size = inner[3] / (tf.ascent - tf.descent)
		if !listBox && !comb {
			if _, tw := rd.encode(tf, lines[0]); tw > 0 {
				size = math.Min(size, inner[2]/tw)
			}
		}
		size = math.Max(size, 1)
	}
	var b strings.Builder
	if comb && bw > 0 {
		// Cells divided in the border's colour, as readers draw them.
		if bc := colour(r.Numbers(mk["BC"]), true); bc != "" {
			fmt.Fprintf(&b, "q %s %s w", bc, num(bw))
			for i := 1; i < f.maxLen; i++ {
				x := pad + inner[2]*float64(i)/float64(f.maxLen)
				fmt.Fprintf(&b, " %s 0 m %s %s l", num(x), num(x), num(h))
			}
			b.WriteString(" S Q\n")
		}
	}
	fmt.Fprintf(&b, "/Tx BMC q %s %s %s %s re W n\n", num(inner[0]), num(inner[1]), num(inner[2]), num(inner[3]))
	if listBox {
		// Selected options are highlighted, as readers show them.
		selected := map[int]bool{}
		for _, o := range f.sel {
			if v, ok := pdf.Num(r.Resolve(o)); ok {
				selected[int(v)] = true
			}
		}
		if len(selected) == 0 {
			for i, o := range f.opt {
				if optionValue(r, o) == value && value != "" {
					selected[i] = true
				}
			}
		}
		y := h - pad
		for i := max(0, f.top); i < len(lines) && y > pad; i++ {
			if selected[i] {
				fmt.Fprintf(&b, "q 0.6 0.757 0.855 rg %s %s %s %s re f Q\n", num(bw), num(y-lineH(size)), num(w-2*bw), num(lineH(size)))
			}
			y -= lineH(size)
		}
	}
	fmt.Fprintf(&b, "BT /%s %s Tf %s\n", string(a.font), num(size), a.ops)
	if a.fill == "" {
		b.WriteString("0 g\n")
	}
	switch {
	case comb:
		cell := inner[2] / float64(f.maxLen)
		y := (h-lineH(size))/2 - tf.descent*size
		x0 := pad
		for i, ch := range []rune(lines[0]) {
			if i >= f.maxLen {
				break
			}
			code, cw := rd.encode(tf, string(ch))
			fmt.Fprintf(&b, "1 0 0 1 %s %s Tm %s Tj\n", num(x0+cell*float64(i)+(cell-cw*size)/2), num(y), hexString(code))
		}
	case multiline || listBox:
		y := h - pad - tf.ascent*size
		start := 0
		if listBox {
			start = max(0, f.top)
		}
		for i := start; i < len(lines) && y+tf.ascent*size > 0; i++ {
			code, lw := rd.encode(tf, lines[i])
			fmt.Fprintf(&b, "1 0 0 1 %s %s Tm %s Tj\n", num(alignX(f.q, pad, inner[2], lw*size)), num(y), hexString(code))
			y -= lineH(size)
		}
	default:
		code, lw := rd.encode(tf, lines[0])
		y := (h-lineH(size))/2 - tf.descent*size
		fmt.Fprintf(&b, "1 0 0 1 %s %s Tm %s Tj\n", num(alignX(f.q, pad, inner[2], lw*size)), num(y), hexString(code))
	}
	b.WriteString("ET Q EMC")
	return b.String()
}

// alignX places a line of width lw in a box from x of width boxW by
// quadding q: 0 left, 1 centred, 2 right.
func alignX(q int, x, boxW, lw float64) float64 {
	switch q {
	case 1:
		return x + (boxW-lw)/2
	case 2:
		return x + boxW - lw
	}
	return x
}

// wrap breaks text into lines no wider than width at size, at spaces
// where it can and inside a word where it must.
func (rd *renderer) wrap(tf *textFont, text string, size, width float64) []string {
	var out []string
	measure := func(s string) float64 {
		b, _ := tf.f.Encode(s)
		w := 0.0
		tf.f.Decode(b, func(g font.Glyph) { w += tf.gf.advance(g) })
		return w * size
	}
	for _, para := range strings.Split(text, "\n") {
		line := ""
		for _, word := range strings.Split(para, " ") {
			try := word
			if line != "" {
				try = line + " " + word
			}
			if measure(try) <= width || line == "" && measure(word) <= width {
				line = try
				continue
			}
			if line != "" {
				out = append(out, line)
				line = ""
			}
			// A word longer than the line breaks where it must.
			for _, ch := range word {
				if line != "" && measure(line+string(ch)) > width {
					out = append(out, line)
					line = ""
				}
				line += string(ch)
			}
		}
		out = append(out, line)
		if len(out) > 1000 {
			break
		}
	}
	return out
}

// optionText is the text a choice option shows: [export, display] or a
// single string (§12.7.5.4).
func optionText(r *pdf.Reader, o pdf.Object) string {
	if a := r.Array(o); len(a) >= 2 {
		return textValue(r.Resolve(a[1]))
	}
	return textValue(r.Resolve(o))
}

func optionValue(r *pdf.Reader, o pdf.Object) string {
	if a := r.Array(o); len(a) >= 1 {
		return textValue(r.Resolve(a[0]))
	}
	return textValue(r.Resolve(o))
}

// choiceDisplay is what a combo box shows for value: the display text of
// the option whose export value it is, or the value itself.
func choiceDisplay(r *pdf.Reader, opt pdf.Array, value string) string {
	for _, o := range opt {
		if optionValue(r, o) == value {
			return optionText(r, o)
		}
	}
	return value
}

// button draws a check box, radio button or push-button that has no
// appearance (§12.7.5.2): its caption, or its mark when it is on.
func (rd *renderer) button(b *strings.Builder, f field, d, mk pdf.Dict, res pdf.Dict, w, h, bw float64) {
	r := rd.r
	a := parseDA(f.da)
	fill := a.fill
	if fill == "" {
		fill = "0 g"
	}
	// The mark is filled or stroked in the text colour.
	fs := strings.Fields(fill)
	fs[len(fs)-1] = strings.ToUpper(fs[len(fs)-1])
	fill += " " + strings.Join(fs, " ")
	if f.flags&ffPushbutton != 0 {
		caption := textValue(r.Resolve(mk["CA"]))
		if caption == "" {
			return
		}
		f.value, f.q = pdf.String(caption), 1
		f.typ = "Tx"
		b.WriteString(rd.variableText(f, d, mk, res, w, h, bw))
		return
	}
	state := r.Name(d["AS"])
	if state == "" {
		state = r.Name(f.value)
	}
	if state == "" || state == "Off" {
		return
	}
	style := "4" // check
	if f.flags&ffRadio != 0 {
		style = "l" // circle
	}
	if ca := textValue(r.Resolve(mk["CA"])); ca != "" {
		style = ca[:1]
	}
	// The mark, drawn as a shape: the symbols readers use for the
	// caption characters of the ZapfDingbats font.
	s := math.Min(w, h) - 2*(bw+1)
	if s <= 0 {
		return
	}
	cx, cy := w/2, h/2
	fmt.Fprintf(b, "q %s\n", fill)
	switch style {
	case "l": // circle
		circle(b, cx, cy, s*0.3)
		b.WriteString("f\n")
	case "8": // cross
		fmt.Fprintf(b, "%s w %s %s m %s %s l %s %s m %s %s l S\n", num(s*0.12), num(cx-s*0.3), num(cy-s*0.3), num(cx+s*0.3), num(cy+s*0.3),
			num(cx-s*0.3), num(cy+s*0.3), num(cx+s*0.3), num(cy-s*0.3))
	case "u": // diamond
		fmt.Fprintf(b, "%s %s m %s %s l %s %s l %s %s l h f\n", num(cx), num(cy+s*0.4), num(cx+s*0.4), num(cy), num(cx), num(cy-s*0.4), num(cx-s*0.4), num(cy))
	case "n": // square
		fmt.Fprintf(b, "%s %s %s %s re f\n", num(cx-s*0.3), num(cy-s*0.3), num(s*0.6), num(s*0.6))
	case "H": // star
		for i := 0; i < 10; i++ {
			rad := s * 0.42
			if i%2 == 1 {
				rad = s * 0.17
			}
			ang := math.Pi/2 + float64(i)*math.Pi/5
			op := "l"
			if i == 0 {
				op = "m"
			}
			fmt.Fprintf(b, "%s %s %s ", num(cx+rad*math.Cos(ang)), num(cy+rad*math.Sin(ang)), op)
		}
		b.WriteString("h f\n")
	default: // check
		fmt.Fprintf(b, "%s w 1 J 1 j %s %s m %s %s l %s %s l S\n", num(s*0.12),
			num(cx-s*0.32), num(cy+s*0.02), num(cx-s*0.08), num(cy-s*0.26), num(cx+s*0.34), num(cy+s*0.3))
	}
	b.WriteString("Q\n")
}

// circle appends a closed circle path of radius rad about (cx, cy).
func circle(b *strings.Builder, cx, cy, rad float64) {
	k := 0.5523 * rad
	fmt.Fprintf(b, "%s %s m ", num(cx+rad), num(cy))
	fmt.Fprintf(b, "%s %s %s %s %s %s c ", num(cx+rad), num(cy+k), num(cx+k), num(cy+rad), num(cx), num(cy+rad))
	fmt.Fprintf(b, "%s %s %s %s %s %s c ", num(cx-k), num(cy+rad), num(cx-rad), num(cy+k), num(cx-rad), num(cy))
	fmt.Fprintf(b, "%s %s %s %s %s %s c ", num(cx-rad), num(cy-k), num(cx-k), num(cy-rad), num(cx), num(cy-rad))
	fmt.Fprintf(b, "%s %s %s %s %s %s c h ", num(cx+k), num(cy-rad), num(cx+rad), num(cy-k), num(cx+rad), num(cy))
}
