package sarekpdf

import "github.com/Trace-Arc/sarek_pdf/internal/sfnt"

// Thai and Lao need little shaping: their marks are placed by the font
// (GPOS mark and mkmk). The one rule of the script is SARA AM (U+0E33,
// Lao U+0EB3): it is drawn as NIKHAHIT (U+0E4D, Lao NIGGAHITA U+0ECD), a
// mark, and SARA AA (U+0E32, Lao U+0EB2), and the NIKHAHIT goes before
// the tone marks of its consonant so they stack on it (OpenType Thai and
// Lao script development specifications).

var (
	tagThai = sfnt.MakeTag("thai")
	tagLao  = sfnt.MakeTag("lao ")
)

// splitAm appends the two glyphs of AM (character index i) to buf,
// moving the ring before the tone marks just before it. It reports false,
// leaving buf as it was, when the font lacks either glyph. The AA glyph
// stands for the character; the ring for no text.
func splitAm(font *Font, buf []sfnt.Glyph, text []rune, am rune, i int) ([]sfnt.Glyph, bool) {
	ring, aa, toneLo, toneHi := rune(0x0E4D), rune(0x0E32), rune(0x0E48), rune(0x0E4B)
	if am == 0x0EB3 {
		ring, aa, toneLo, toneHi = 0x0ECD, 0x0EB2, 0x0EC8, 0x0ECB
	}
	rg, ok1 := font.f.GlyphIndex(ring)
	ag, ok2 := font.f.GlyphIndex(aa)
	if !ok1 || !ok2 {
		return buf, false
	}
	g := sfnt.Glyph{ID: rg, Char: i, Mask: maskGlobal, Mark: true, Part: true}
	// The ring goes before the tone marks of the consonant before it.
	at := len(buf)
	for at > 0 {
		if r := text[buf[at-1].Char]; r < toneLo || r > toneHi {
			break
		}
		at--
	}
	buf = append(buf, sfnt.Glyph{})
	copy(buf[at+1:], buf[at:])
	buf[at] = g
	return append(buf, sfnt.Glyph{ID: ag, Char: i, Mask: maskGlobal}), true
}
