package testfont

// Glyph indices of ShapingFont.
const (
	GSpace = 1 + iota
	GBeh
	GBehInit
	GBehMedi
	GBehFina
	GLam
	GLamInit
	GLamMedi
	GLamFina
	GAlef
	GAlefFina
	GLamAlef
	GLamAlefFina
	GFatha
	GA
	GV
	GF
	GI
	GFi
	GX
	GXAlt
	GY
)

// ShapingFont returns a font with OpenType Layout tables that exercise
// shaping: Arabic forms (init, medi, fina) of beh and lam, alef's final
// form, lam-alef ligatures that skip marks (rlig), a fatha mark with an
// anchor on beh (mark), an "fi" ligature (liga), x becoming x.alt before y
// (calt, through a nested lookup) and kerning of A V by -80 units (kern).
// All glyphs advance 500 units except the space (250).
func ShapingFont() []byte {
	g := func(r ...rune) Glyph { return Glyph{Runes: r, Advance: 500} }
	glyphs := []Glyph{
		{Runes: []rune{' '}, Advance: 250},
		g(0x0628), g(), g(), g(),
		g(0x0644), g(), g(), g(),
		g(0x0627), g(),
		g(), g(),
		{Runes: []rune{0x064E}, Box: &[4]int{-300, 750, -200, 850}},
		g('A'), g('V'), g('f'), g('i'), g(), g('x'), g(), g('y'),
	}
	gsub := Layout([]string{"arab", "latn", "DFLT"},
		[]Feature{
			{"fina", []int{0}}, {"medi", []int{1}}, {"init", []int{2}},
			{"rlig", []int{3}}, {"liga", []int{4}}, {"calt", []int{5}},
		},
		[]Lookup{
			{Type: 1, Subtables: [][]byte{SingleSubst(map[uint16]uint16{GBeh: GBehFina, GLam: GLamFina, GAlef: GAlefFina})}},
			{Type: 1, Subtables: [][]byte{SingleSubst(map[uint16]uint16{GBeh: GBehMedi, GLam: GLamMedi})}},
			{Type: 1, Subtables: [][]byte{SingleSubst(map[uint16]uint16{GBeh: GBehInit, GLam: GLamInit})}},
			{Type: 4, Flag: 0x0008, Subtables: [][]byte{LigatureSubst( // IgnoreMarks
				Ligature{GLamAlef, []uint16{GLamInit, GAlefFina}},
				Ligature{GLamAlefFina, []uint16{GLamMedi, GAlefFina}})}},
			{Type: 4, Subtables: [][]byte{LigatureSubst(Ligature{GFi, []uint16{GF, GI}})}},
			{Type: 6, Subtables: [][]byte{ChainContext(nil, [][]uint16{{GX}}, [][]uint16{{GY}}, [][2]int{{0, 6}})}},
			{Type: 1, Subtables: [][]byte{SingleSubst(map[uint16]uint16{GX: GXAlt})}},
		})
	gpos := Layout([]string{"arab", "latn", "DFLT"},
		[]Feature{{"kern", []int{0}}, {"mark", []int{1}}},
		[]Lookup{
			{Type: 2, Subtables: [][]byte{PairPos(map[[2]uint16]int{{GA, GV}: -80})}},
			{Type: 4, Subtables: [][]byte{MarkAttach(
				map[uint16][2]int{GFatha: {-250, 750}},
				map[uint16][2]int{GBeh: {250, 700}, GBehInit: {300, 700}, GBehMedi: {250, 650}, GBehFina: {200, 700}})}},
		})
	gdef := GDEF(map[uint16]int{GFatha: 3, GLamAlef: 2, GLamAlefFina: 2, GFi: 2})
	return Build(Font{Name: "Shaping Test", Glyphs: glyphs,
		Tables: map[string][]byte{"GSUB": gsub, "GPOS": gpos, "GDEF": gdef}})
}

// PresentationFont returns a font without layout tables that encodes the
// Arabic presentation forms of beh (isolated, final, initial, medial),
// lam, alef and the lam-alef ligature, as older fonts do.
func PresentationFont() []byte {
	var glyphs []Glyph
	for _, r := range []rune{0x0628, 0xFE8F, 0xFE90, 0xFE91, 0xFE92, 0x0644, 0xFEDD, 0xFEDE, 0xFEDF, 0xFEE0,
		0x0627, 0xFE8D, 0xFE8E, 0xFEFB, 0xFEFC} {
		glyphs = append(glyphs, Glyph{Runes: []rune{r}, Advance: 500})
	}
	return Build(Font{Name: "Presentation Test", Glyphs: glyphs})
}
