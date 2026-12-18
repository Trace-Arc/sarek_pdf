package render

import (
	"strings"
	"unicode/utf8"

	"github.com/Trace-Arc/sarek_pdf/internal/cff"
	"github.com/Trace-Arc/sarek_pdf/internal/font"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/internal/raster"
	"github.com/Trace-Arc/sarek_pdf/internal/sfnt"
	"github.com/Trace-Arc/sarek_pdf/internal/type1"
)

// textOp handles the text operators (ISO 32000-2 §9.3, §9.4).
func (rd *renderer) textOp(op pdf.Keyword, res pdf.Dict) {
	gs := &rd.gs
	switch op {
	case "BT":
		rd.tm, rd.tlm = raster.Identity, raster.Identity
		rd.textClip.Reset()
		rd.textClipped = false
	case "ET":
		if rd.textClipped {
			// Glyphs drawn in a clipping mode clip together (§9.3.6); with
			// none, nothing is left visible.
			gs.clip = raster.ClipMask(&rd.rast, &rd.textClip, raster.NonZero, gs.clip)
			rd.textClip.Reset()
			rd.textClipped = false
		}
	case "Tc":
		gs.charSp = rd.num(0)
	case "Tw":
		gs.wordSp = rd.num(0)
	case "Tz":
		gs.hscale = rd.num(0) / 100
	case "TL":
		gs.lead = rd.num(0)
	case "Ts":
		gs.rise = rd.num(0)
	case "Tr":
		gs.mode = int(rd.num(0))
	case "Tf":
		if n, ok := rd.obj(0).(pdf.Name); ok {
			gs.font = rd.fonts.Get(rd.r.Dict(res["Font"])[n])
		}
		gs.size = rd.num(1)
	case "Td":
		rd.tlm = raster.Matrix{1, 0, 0, 1, rd.num(0), rd.num(1)}.Mul(rd.tlm)
		rd.tm = rd.tlm
	case "TD":
		gs.lead = -rd.num(1)
		rd.tlm = raster.Matrix{1, 0, 0, 1, rd.num(0), rd.num(1)}.Mul(rd.tlm)
		rd.tm = rd.tlm
	case "Tm":
		if v := rd.nums(); len(v) == 6 {
			rd.tlm = raster.Matrix{v[0], v[1], v[2], v[3], v[4], v[5]}
			rd.tm = rd.tlm
		}
	case "T*":
		rd.nextLine()
	case "Tj":
		if s, ok := rd.last().(pdf.String); ok {
			rd.show([]byte(s), res)
		}
	case "'":
		rd.nextLine()
		if s, ok := rd.last().(pdf.String); ok {
			rd.show([]byte(s), res)
		}
	case "\"":
		gs.wordSp, gs.charSp = rd.num(0), rd.num(1)
		rd.nextLine()
		if s, ok := rd.last().(pdf.String); ok {
			rd.show([]byte(s), res)
		}
	case "TJ":
		a, ok := rd.last().(pdf.Array)
		if !ok {
			return
		}
		for _, e := range a {
			switch v := e.(type) {
			case pdf.String:
				rd.show([]byte(v), res)
			default:
				if n, ok := pdf.Num(v); ok {
					tx := -n / 1000 * gs.size * gs.hscale
					rd.tm = raster.Matrix{1, 0, 0, 1, tx, 0}.Mul(rd.tm)
				}
			}
		}
	}
}

func (rd *renderer) nextLine() {
	rd.tlm = raster.Matrix{1, 0, 0, 1, 0, -rd.gs.lead}.Mul(rd.tlm)
	rd.tm = rd.tlm
}

// show draws a string with the current font and advances the text
// matrix.
func (rd *renderer) show(s []byte, res pdf.Dict) {
	gs := &rd.gs
	f := gs.font
	if f == nil {
		return
	}
	gf := rd.glyphFont(f)
	mode := gs.mode
	draw := rd.hidden == 0 && mode != 3 && mode != 7
	if draw && gf.tt == nil && gf.cff == nil && gf.t1 == nil && gf.type3 == nil {
		rd.omit("text in font " + f.Name + ", which the file does not embed, with no fallback font")
	}
	f.Decode(s, func(g font.Glyph) {
		// The glyph's space: size and horizontal scaling, the rise, the
		// text matrix, the CTM.
		trm := raster.Matrix{gs.size * gs.hscale, 0, 0, gs.size, 0, gs.rise}.Mul(rd.tm)
		if draw || mode >= 4 {
			rd.drawGlyph(f, gf, g, trm, res, mode)
		}
		tx := gf.advance(g)*gs.size + gs.charSp
		if g.Space {
			tx += gs.wordSp
		}
		rd.tm = raster.Matrix{1, 0, 0, 1, tx * gs.hscale, 0}.Mul(rd.tm)
	})
}

// drawGlyph draws one glyph in text space trm.
func (rd *renderer) drawGlyph(f *font.Font, gf *glyphFont, g font.Glyph, trm raster.Matrix, res pdf.Dict, mode int) {
	gs := &rd.gs
	if gf.type3 != nil {
		if mode != 3 && rd.hidden == 0 {
			rd.type3Glyph(gf, g, trm)
		}
		return
	}
	p := gf.outline(g)
	if p == nil && gf.fallback && gf.tt != nil && rd.hidden == 0 && mode != 3 && strings.TrimSpace(g.Text) != "" {
		rd.omit("characters the fallback fonts do not have, in font " + f.Name)
	}
	if p == nil || p.Empty() {
		return
	}
	full := trm.Mul(gs.ctm)
	if rd.hidden == 0 {
		switch mode {
		case 0, 2, 4, 6:
			rd.fillPath(p, full, false)
		}
		switch mode {
		case 1, 2, 5, 6:
			// Stroked in user space: the glyph in text space, the CTM after.
			var up raster.Path
			up.AppendTransformed(p, trm)
			rd.strokePath(&up, gs.ctm)
		}
	}
	if mode >= 4 {
		rd.textClip.AppendTransformed(p, full)
		rd.textClipped = true
	}
}

// ---- fonts ----

// glyphFont draws the glyphs of a PDF font: from its embedded TrueType,
// CFF or Type 1 program, as Type 3 content streams, or with a fallback
// font.
type glyphFont struct {
	tt *sfnt.Font // an embedded TrueType program (or the cmaps of an
	// OpenType one with CFF outlines), or a fallback
	cff *cff.Font
	t1  *type1.Font
	// The glyph names a simple font's codes select, for CFF and Type 1
	// programs; "" where the program has none.
	names    [256]string
	fallback bool
	symbolic bool
	cid      bool
	cidToGID []byte // nil: identity
	upem     float64
	cache    map[uint32]*raster.Path
	// Type 3.
	type3 *type3Font
}

type type3Font struct {
	matrix raster.Matrix
	procs  pdf.Dict
	names  [256]pdf.Name
	res    pdf.Dict
}

func (rd *renderer) glyphFont(f *font.Font) *glyphFont {
	if gf, ok := rd.glyphs[f]; ok {
		return gf
	}
	gf := rd.loadGlyphFont(f)
	rd.glyphs[f] = gf
	return gf
}

// loadGlyphFont reads what draws f's glyphs from the dictionary it was
// loaded from.
func (rd *renderer) loadGlyphFont(f *font.Font) *glyphFont {
	gf := &glyphFont{cache: map[uint32]*raster.Path{}, upem: 1000}
	r := rd.r
	d := f.Dict()
	if d == nil {
		return rd.fallbackFont(gf, f, nil)
	}
	if r.Name(d["Subtype"]) == "Type3" {
		t3 := &type3Font{matrix: raster.Matrix{0.001, 0, 0, 0.001, 0, 0}, procs: r.Dict(d["CharProcs"]),
			res: r.Dict(d["Resources"])}
		if m := r.Numbers(d["FontMatrix"]); len(m) == 6 {
			t3.matrix = raster.Matrix{m[0], m[1], m[2], m[3], m[4], m[5]}
		}
		code := 0
		for _, e := range r.Array(r.Dict(d["Encoding"])["Differences"]) {
			switch v := r.Resolve(e).(type) {
			case pdf.Name:
				if code >= 0 && code < 256 {
					t3.names[code] = v
				}
				code++
			default:
				if n, ok := pdf.Num(v); ok {
					code = int(n)
				}
			}
		}
		gf.type3 = t3
		return gf
	}
	fd := d
	if r.Name(d["Subtype"]) == "Type0" {
		gf.cid = true
		if a := r.Array(d["DescendantFonts"]); len(a) > 0 {
			fd = r.Dict(a[0])
			if s := r.Stream(fd["CIDToGIDMap"]); s != nil {
				if res, err := r.DecodeStream(s); err == nil || len(res.Data) > 0 {
					gf.cidToGID = res.Data
				}
			}
		}
	}
	desc := r.Dict(fd["FontDescriptor"])
	gf.symbolic = r.Int(desc["Flags"], 0)&4 != 0
	if gf.cid && !f.KnownCIDs() {
		// The glyphs its codes select are not known: drawn by their text
		// with a fallback font instead of with wrong glyphs.
		return rd.fallbackFont(gf, f, desc)
	}
	if s := r.Stream(desc["FontFile2"]); s != nil {
		if res, err := r.DecodeStream(s); err == nil || len(res.Data) > 0 {
			if tt, err := sfnt.ParseOutlines(res.Data, 0); err == nil {
				gf.tt, gf.upem = tt, float64(tt.UnitsPerEm())
				return gf
			}
		}
	}
	if s := r.Stream(desc["FontFile3"]); s != nil {
		if res, err := r.DecodeStream(s); err == nil || len(res.Data) > 0 {
			data := res.Data
			if r.Name(s.Dict["Subtype"]) == "OpenType" || len(data) >= 4 && (string(data[:4]) == "OTTO" || string(data[:4]) == "\x00\x01\x00\x00") {
				tt, err := sfnt.ParseOutlines(data, 0)
				if err == nil && tt.CFF() == nil {
					gf.tt, gf.upem = tt, float64(tt.UnitsPerEm())
					return gf
				}
				if err == nil {
					data = tt.CFF()
				}
				if c, err := cff.Parse(data); err == nil {
					gf.tt, gf.cff = tt, c
					rd.simpleNames(gf, d, func(code byte) string {
						g, _ := c.Encoding(code)
						return c.GlyphName(g)
					}, c.GlyphByName)
					return gf
				}
			} else if c, err := cff.Parse(data); err == nil {
				gf.cff = c
				rd.simpleNames(gf, d, func(code byte) string {
					g, _ := c.Encoding(code)
					return c.GlyphName(g)
				}, c.GlyphByName)
				return gf
			}
		}
	}
	if s := r.Stream(desc["FontFile"]); s != nil {
		if res, err := r.DecodeStream(s); err == nil || len(res.Data) > 0 {
			if t1, err := type1.Parse(res.Data); err == nil {
				gf.t1 = t1
				rd.simpleNames(gf, d, t1.EncodingName, func(n string) (uint16, bool) { return 0, t1.HasGlyph(n) })
				return gf
			}
		}
	}
	return rd.fallbackFont(gf, f, desc)
}

// simpleNames resolves the glyph name each code of a simple font selects
// (ISO 32000-2 §9.6.5.2): the Differences of its encoding, then its base
// encoding, which by default is the font program's own; has tells which
// names the program has.
func (rd *renderer) simpleNames(gf *glyphFont, d pdf.Dict, builtin func(byte) string, has func(string) (uint16, bool)) {
	if gf.cid {
		return
	}
	r := rd.r
	var base *font.Encoding
	var diffs [256]string
	named := func(n pdf.Name) *font.Encoding {
		switch n {
		case "WinAnsiEncoding":
			return &font.WinAnsiEncoding
		case "MacRomanEncoding":
			return &font.MacRomanEncoding
		case "StandardEncoding":
			return &font.StandardEncoding
		}
		return nil
	}
	switch e := r.Resolve(d["Encoding"]).(type) {
	case pdf.Name:
		base = named(e)
	case pdf.Dict:
		base = named(r.Name(e["BaseEncoding"]))
		code := 0
		for _, o := range r.Array(e["Differences"]) {
			switch v := r.Resolve(o).(type) {
			case pdf.Name:
				if code >= 0 && code < 256 {
					diffs[code] = string(v)
				}
				code++
			default:
				if n, ok := pdf.Num(v); ok {
					code = int(n)
				}
			}
		}
	}
	try := func(c int, name string) bool {
		if name == "" {
			return false
		}
		if _, ok := has(name); ok {
			gf.names[c] = name
			return true
		}
		return false
	}
	for c := 0; c < 256; c++ {
		if try(c, diffs[c]) {
			continue
		}
		if (base == nil || gf.symbolic) && try(c, builtin(byte(c))) {
			continue
		}
		enc := base
		if enc == nil {
			enc = &font.StandardEncoding
		}
		found := false
		if rn := enc[c]; rn != 0 {
			for _, n := range font.GlyphNames(rn) {
				if try(c, n) {
					found = true
					break
				}
			}
		}
		if !found {
			try(c, builtin(byte(c)))
		}
	}
}

// fallbackFont draws f with one of the fallback fonts, chosen by its
// descriptor's flags and its name.
func (rd *renderer) fallbackFont(gf *glyphFont, f *font.Font, desc pdf.Dict) *glyphFont {
	flags := rd.r.Int(desc["Flags"], 0)
	name := strings.ToLower(f.Name)
	set := &rd.opts.Fallback.Sans
	switch {
	case f.Monospace || flags&1 != 0 || strings.Contains(name, "courier") || strings.Contains(name, "mono"):
		set = &rd.opts.Fallback.Mono
	case f.Serif || flags&2 != 0 || strings.Contains(name, "times") || strings.Contains(name, "serif") && !strings.Contains(name, "sans"):
		set = &rd.opts.Fallback.Serif
	}
	style := 0
	if f.Bold || flags&(1<<18) != 0 || strings.Contains(name, "bold") {
		style |= 1
	}
	if f.Italic || flags&64 != 0 || strings.Contains(name, "italic") || strings.Contains(name, "oblique") {
		style |= 2
	}
	tt := set[style]
	if tt == nil {
		tt = set[0]
	}
	if tt == nil {
		tt = rd.opts.Fallback.Sans[style]
	}
	if tt == nil {
		tt = rd.opts.Fallback.Sans[0]
	}
	gf.tt, gf.fallback = tt, true
	if tt != nil {
		gf.upem = float64(tt.UnitsPerEm())
		gf.cid = false
	}
	return gf
}

// outline returns glyph g's outline in text space (one unit is the font
// size), or nil.
func (gf *glyphFont) outline(g font.Glyph) *raster.Path {
	if gf.t1 != nil || gf.cff != nil {
		return gf.programOutline(g)
	}
	if gf.tt == nil {
		return nil
	}
	key := g.CID
	if gf.fallback {
		r, _ := utf8.DecodeRuneInString(g.Text)
		key = uint32(r) | 1<<31
	}
	if p, ok := gf.cache[key]; ok {
		return p
	}
	gid, ok := gf.glyphIndex(g)
	var p *raster.Path
	if ok {
		p = &raster.Path{}
		sink := pathSink{p: p, s: 1 / gf.upem}
		if gf.fallback && g.Width > 0 {
			// Keep the document's layout: the substitute is stretched to
			// the width the PDF gives the glyph.
			if adv := float64(gf.tt.Advance(gid)); adv > 0 {
				sink.sx = g.Width / (adv / gf.upem)
			}
		}
		if err := gf.tt.Outline(gid, &sink); err != nil {
			p = nil
		}
	}
	if len(gf.cache) < 1<<14 {
		gf.cache[key] = p
	}
	return p
}

// programOutline returns the outline of glyph g from a CFF or Type 1
// program, in text space.
func (gf *glyphFont) programOutline(g font.Glyph) *raster.Path {
	if p, ok := gf.cache[g.CID]; ok {
		return p
	}
	p := &raster.Path{}
	sink := pathSink{p: p, s: 1}
	var m [6]float64
	var err error
	switch {
	case gf.t1 != nil:
		name := gf.names[g.Code&0xFF]
		if name == "" {
			name = gf.nameFromText(g, func(n string) bool { return gf.t1.HasGlyph(n) })
		}
		if name == "" {
			name = ".notdef" // what a code without a glyph draws (§9.6.6.4)
		}
		m, err = gf.t1.Matrix(), gf.t1.Outline(name, &sink)
	default:
		gid, ok := gf.cffGlyph(g)
		if !ok {
			gid = 0 // .notdef
		}
		m, err = gf.cff.Matrix(gid), gf.cff.Outline(gid, &sink)
	}
	if err != nil && p != nil && p.Empty() {
		p = nil
	}
	if p != nil {
		p.Transform(raster.Matrix(m))
	}
	if len(gf.cache) < 1<<14 {
		gf.cache[g.CID] = p
	}
	return p
}

// cffGlyph finds the glyph of a CFF program for a code or CID.
func (gf *glyphFont) cffGlyph(g font.Glyph) (uint16, bool) {
	c := gf.cff
	if gf.cid {
		if c.CIDKeyed() {
			return c.GlyphByCID(g.CID)
		}
		if gf.cidToGID != nil {
			cid := g.CID
			if 2*int(cid)+1 >= len(gf.cidToGID) {
				return 0, false
			}
			gid := uint16(gf.cidToGID[2*cid])<<8 | uint16(gf.cidToGID[2*cid+1])
			return gid, int(gid) < c.NumGlyphs()
		}
		return uint16(g.CID), int(g.CID) < c.NumGlyphs()
	}
	if name := gf.names[g.Code&0xFF]; name != "" {
		return c.GlyphByName(name)
	}
	if gf.tt != nil {
		// An OpenType font: its cmaps.
		if gid, ok := gf.glyphIndex(g); ok {
			return gid, true
		}
	}
	if name := gf.nameFromText(g, func(n string) bool { _, ok := c.GlyphByName(n); return ok }); name != "" {
		return c.GlyphByName(name)
	}
	if c.CIDKeyed() || c.GlyphName(1) == "" {
		// No names to go by: the built-in encoding, or the code as the
		// glyph index.
		if gid, ok := c.Encoding(byte(g.Code)); ok {
			return gid, true
		}
		return uint16(g.Code), g.Code > 0 && int(g.Code) < c.NumGlyphs()
	}
	return c.Encoding(byte(g.Code))
}

// nameFromText finds a glyph by the names of the character the code
// stands for.
func (gf *glyphFont) nameFromText(g font.Glyph, has func(string) bool) string {
	r, _ := utf8.DecodeRuneInString(g.Text)
	if r == utf8.RuneError || r == 0 {
		return ""
	}
	for _, n := range font.GlyphNames(r) {
		if has(n) {
			return n
		}
	}
	return ""
}

// glyphIndex finds the glyph for a code (§9.6.5.4, §9.7.4.2).
// advance is a glyph's width per unit of font size: the width the PDF
// gives it, or the font program's own where it gives none.
func (gf *glyphFont) advance(g font.Glyph) float64 {
	if !g.NoWidth || gf.tt == nil || gf.upem <= 0 {
		return g.Width
	}
	if gid, ok := gf.glyphIndex(g); ok {
		return float64(gf.tt.Advance(gid)) / gf.upem
	}
	return g.Width
}

func (gf *glyphFont) glyphIndex(g font.Glyph) (uint16, bool) {
	tt := gf.tt
	n := tt.NumGlyphs()
	if gf.fallback {
		r, _ := utf8.DecodeRuneInString(g.Text)
		if r == utf8.RuneError || r == 0 {
			return 0, false
		}
		if gid, ok := tt.GlyphIndex(r); ok {
			return gid, true
		}
		return tt.CmapLookup(3, 1, uint32(r))
	}
	if gf.cid {
		cid := g.CID
		if gf.cidToGID != nil {
			if 2*int(cid)+1 >= len(gf.cidToGID) {
				return 0, false
			}
			gid := uint16(gf.cidToGID[2*cid])<<8 | uint16(gf.cidToGID[2*cid+1])
			return gid, int(gid) < n
		}
		return uint16(cid), int(cid) < n
	}
	code := g.Code
	// A symbolic font, or one without a Unicode cmap: the (3,0) cmap, whose
	// codes may be offset into the private area, or the (1,0) cmap.
	if gf.symbolic || !tt.HasCmap(3, 1) {
		if tt.HasCmap(3, 0) {
			for _, base := range []uint32{0, 0xF000, 0xF100, 0xF200} {
				if gid, ok := tt.CmapLookup(3, 0, base+code); ok {
					return gid, true
				}
			}
		}
		if gid, ok := tt.CmapLookup(1, 0, code); ok {
			return gid, true
		}
	}
	if r, _ := utf8.DecodeRuneInString(g.Text); r != utf8.RuneError && r != 0 {
		if gid, ok := tt.CmapLookup(3, 1, uint32(r)); ok {
			return gid, true
		}
	}
	if gid, ok := tt.CmapLookup(1, 0, code); ok {
		return gid, true
	}
	if gid, ok := tt.CmapLookup(3, 0, 0xF000+code); ok {
		return gid, true
	}
	// No usable cmap: the code is the glyph index (subsets often do this).
	return uint16(code), int(code) < n && code > 0
}

// pathSink collects an outline in text space.
type pathSink struct {
	p  *raster.Path
	s  float64 // font units to text space
	sx float64 // extra horizontal stretch; 0 means none
}

func (k *pathSink) xy(x, y float64) (float64, float64) {
	if k.sx != 0 {
		x *= k.sx
	}
	return x * k.s, y * k.s
}
func (k *pathSink) MoveTo(x, y float64) { k.p.MoveTo(k.xy(x, y)) }
func (k *pathSink) LineTo(x, y float64) { k.p.LineTo(k.xy(x, y)) }
func (k *pathSink) QuadTo(cx, cy, x, y float64) {
	a, b := k.xy(cx, cy)
	c, d := k.xy(x, y)
	k.p.QuadTo(a, b, c, d)
}
func (k *pathSink) CubeTo(x1, y1, x2, y2, x, y float64) {
	a, b := k.xy(x1, y1)
	c, d := k.xy(x2, y2)
	e, f := k.xy(x, y)
	k.p.CubeTo(a, b, c, d, e, f)
}
func (k *pathSink) Close() { k.p.Close() }

// type3Glyph runs the content stream of a Type 3 glyph (§9.6.4).
func (rd *renderer) type3Glyph(gf *glyphFont, g font.Glyph, trm raster.Matrix) {
	t3 := gf.type3
	if g.Code > 255 || rd.depth >= 32 {
		return
	}
	name := t3.names[g.Code]
	s := rd.r.Stream(t3.procs[name])
	if s == nil {
		return
	}
	dec, err := rd.r.DecodeStream(s)
	if err != nil && len(dec.Data) == 0 {
		return
	}
	savedGS, savedStack := rd.gs, len(rd.stack)
	savedTm, savedTlm, savedPath, savedBase := rd.tm, rd.tlm, rd.path, rd.patBase
	rd.path = raster.Path{}
	rd.gs.ctm = t3.matrix.Mul(trm).Mul(rd.gs.ctm)
	rd.patBase = rd.gs.ctm
	res := t3.res
	rd.depth++
	rd.run(dec.Data, res)
	rd.depth--
	rd.gs = savedGS
	rd.stack = rd.stack[:min(savedStack, len(rd.stack))]
	rd.tm, rd.tlm, rd.path, rd.patBase = savedTm, savedTlm, savedPath, savedBase
}
