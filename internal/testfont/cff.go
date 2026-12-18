package testfont

import "bytes"

// Charstring operators, for the programs below. Escaped operators are
// 12 followed by the second byte.
const (
	opHstemhm  = 18
	opHintmask = 19
	opRmoveto  = 21
	opRlineto  = 5
	opRrcurve  = 8
	opHvcurve  = 31
	opCallsubr = 10
	opCallg    = 29
	opReturn   = 11
	opEndchar  = 14
	opClose    = 9
	opHsbw     = 13
)

// op is a charstring or DICT operator.
type op []byte

// charstring assembles a charstring from numbers (int), operators (op)
// and raw bytes; t1 selects the Type 1 encoding of large numbers.
func charstring(t1 bool, parts ...any) []byte {
	var b []byte
	for _, p := range parts {
		switch v := p.(type) {
		case int:
			b = appendNum(b, v, t1)
		case op:
			b = append(b, v...)
		case []byte:
			b = append(b, v...)
		}
	}
	return b
}

func appendNum(b []byte, v int, t1 bool) []byte {
	switch {
	case v >= -107 && v <= 107:
		return append(b, byte(v+139))
	case v >= 108 && v <= 1131:
		v -= 108
		return append(b, byte(v/256+247), byte(v%256))
	case v >= -1131 && v <= -108:
		v = -v - 108
		return append(b, byte(v/256+251), byte(v%256))
	case t1:
		return append(b, 255, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
	}
	return append(b, 28, byte(v>>8), byte(v))
}

func o(code ...byte) op { return op(code) }

// cffIndex writes a CFF INDEX with 4-byte offsets.
func cffIndex(items ...[]byte) []byte {
	var b blob
	b.u16(len(items))
	if len(items) == 0 {
		return b.b
	}
	b.b = append(b.b, 4)
	off := 1
	b.u32(off)
	for _, it := range items {
		off += len(it)
		b.u32(off)
	}
	for _, it := range items {
		b.b = append(b.b, it...)
	}
	return b.b
}

// dictInt encodes an integer DICT operand in five bytes, so a DICT's size
// does not depend on the offsets it holds.
func dictInt(v int) []byte { return []byte{29, byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)} }

func dict(entries ...any) []byte {
	var b []byte
	for _, e := range entries {
		switch v := e.(type) {
		case int:
			b = append(b, dictInt(v)...)
		case op:
			b = append(b, v...)
		case []byte:
			b = append(b, v...)
		}
	}
	return b
}

// realOp encodes a DICT real number given as its decimal text.
func realOp(s string) []byte {
	b := []byte{30}
	var nib []byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			nib = append(nib, c-'0')
		case c == '.':
			nib = append(nib, 0xa)
		case c == '-':
			nib = append(nib, 0xe)
		}
	}
	nib = append(nib, 0xf)
	if len(nib)%2 == 1 {
		nib = append(nib, 0xf)
	}
	for i := 0; i < len(nib); i += 2 {
		b = append(b, nib[i]<<4|nib[i+1])
	}
	return b
}

// cffLayout holds the offsets a CFF's top DICT points to.
type cffLayout struct {
	charset, charStrings, private, privSize, fdArray, fdSelect int
}

// CFF returns a name-keyed CFF font program in the standard encoding,
// with these glyphs:
//
//   - A: the box (100, 0)-(600, 700), drawn by a local subroutine after
//     stem hints and a hint mask;
//   - B: a curved shape closed by a line from a global subroutine;
//   - grave: the box (200, 800)-(300, 900);
//   - Agrave: A with grave, made by the seac form of endchar;
//   - box.alt: a name outside the standard strings, the box
//     (0, 0)-(1000, 1000).
func CFF() []byte {
	glyphs := [][]byte{
		charstring(false, 500, o(opEndchar)),
		charstring(false, 500, 0, 50, 700, 50, o(opHstemhm), 100, 50, o(opHintmask), []byte{0xC0},
			100, 0, o(opRmoveto), -107, o(opCallsubr), o(opEndchar)),
		charstring(false, 100, 0, o(opRmoveto), 0, 300, 400, 300, 400, 0, o(opRrcurve),
			-107, o(opCallg), o(opEndchar)),
		charstring(false, 200, 800, o(opRmoveto), 100, 0, o(opRlineto), 0, 100, o(opRlineto), -100, 0, o(opRlineto), o(opEndchar)),
		charstring(false, 0, 0, 65, 193, o(opEndchar)),
		charstring(false, 1000, 0, 0, o(opRmoveto), 1000, 0, 0, 1000, -1000, 0, o(opRlineto), o(opEndchar)),
	}
	sids := []int{34, 35, 124, 174, 391} // A B grave Agrave box.alt
	local := cffIndex(charstring(false, 500, 0, 0, 700, -500, 0, o(opRlineto), o(opReturn)))
	global := cffIndex(charstring(false, -400, 0, o(opRlineto), o(opReturn)))

	build := func(l cffLayout) []byte {
		top := dict(l.charset, o(15), l.charStrings, o(17), l.privSize, l.private, o(18))
		var b []byte
		b = append(b, 1, 0, 4, 4)
		b = append(b, cffIndex([]byte("Test"))...)
		b = append(b, cffIndex(top)...)
		b = append(b, cffIndex([]byte("box.alt"))...)
		b = append(b, global...)
		return b
	}
	var l cffLayout
	priv := dict(0, o(19)) // Subrs, filled in below
	for pass := 0; pass < 2; pass++ {
		b := build(l)
		l.charset = len(b)
		cs := []byte{0}
		for _, s := range sids {
			cs = append(cs, byte(s>>8), byte(s))
		}
		b = append(b, cs...)
		l.charStrings = len(b)
		b = append(b, cffIndex(glyphs...)...)
		l.private = len(b)
		priv = dict(len(priv), o(19))
		l.privSize = len(priv)
		if pass == 1 {
			b = append(b, priv...)
			return append(b, local...)
		}
	}
	return nil
}

// CIDCFF returns a CID-keyed CFF font program with two font dictionaries:
// CID 10 is the box (0, 0)-(500, 500) in the first, whose matrix is the
// default; CID 20 is the same box in the second, whose FontMatrix doubles
// it. The charset is in format 2, the FDSelect in format 3.
func CIDCFF() []byte {
	box := charstring(false, 0, 0, o(opRmoveto), 500, 0, 0, 500, -500, 0, o(opRlineto), o(opEndchar))
	glyphs := [][]byte{charstring(false, o(opEndchar)), box, box}
	var fdArray, fdSelect, charset, charStrings, private int
	privs := [2][]byte{dict(), dict()}
	build := func() []byte {
		top := dict(391, 392, 0, o(12, 30), charset, o(15), charStrings, o(17), fdArray, o(12, 36), fdSelect, o(12, 37))
		var b []byte
		b = append(b, 1, 0, 4, 4)
		b = append(b, cffIndex([]byte("CIDTest"))...)
		b = append(b, cffIndex(top)...)
		b = append(b, cffIndex([]byte("Test"), []byte("Identity"))...)
		b = append(b, cffIndex()...)
		return b
	}
	for pass := 0; pass < 2; pass++ {
		b := build()
		charset = len(b)
		// Format 2: glyph 1 is CID 10; glyph 2 is CID 20.
		b = append(b, 2, 0, 10, 0, 0, 0, 20, 0, 0)
		charStrings = len(b)
		b = append(b, cffIndex(glyphs...)...)
		fdSelect = len(b)
		// Format 3: glyphs 0 and 1 use FD 0, glyph 2 FD 1.
		b = append(b, 3, 0, 2, 0, 0, 0, 0, 2, 1, 0, 3)
		fdArray = len(b)
		fd0 := dict(0, private, o(18))
		// FontMatrix [0.002 0 0 0.002 0 0].
		fd1 := dict(realOp("0.002"), o(139, 139), realOp("0.002"), o(139, 139, 12, 7), 0, private, o(18))
		b = append(b, cffIndex(fd0, fd1)...)
		private = len(b)
		if pass == 1 {
			b = append(b, privs[0]...)
			return b
		}
	}
	return nil
}

// Type1 returns a Type 1 font program, its private part encrypted with
// eexec, with glyphs like those of CFF:
//
//   - A (code 65): the box (100, 0)-(600, 700);
//   - B (code 66): a flex curve from (100, 0) to (500, 0), closed back;
//   - grave (code 193 in its encoding): the box (200, 800)-(300, 900) in
//     its own space;
//   - Agrave (code 192): A with grave through seac, the accent moved so
//     its box lies at (150, 800)-(250, 900).
//
// hex writes the encrypted part in hexadecimal.
func Type1(hex bool) []byte {
	enc := func(b []byte) []byte { return encrypt(b, 4330) }
	subrs := [][]byte{
		charstring(true, 3, 0, o(12, 16), o(12, 17), o(12, 17), o(12, 33), o(opReturn)),
		charstring(true, 0, 1, o(12, 16), o(opReturn)),
		charstring(true, 0, 2, o(12, 16), o(opReturn)),
		charstring(true, o(opReturn)),
	}
	flex := []any{1, o(opCallsubr)}
	// The reference point, then the six points of two curves.
	for _, d := range [][2]int{{200, 0}, {-100, 0}, {0, 100}, {100, 0}, {100, 0}, {100, 0}, {0, -100}} {
		flex = append(flex, d[0], d[1], o(opRmoveto), 2, o(opCallsubr))
	}
	flex = append(flex, 50, 500, 0, 0, o(opCallsubr))
	glyphs := map[string][]byte{
		".notdef": charstring(true, 0, 500, o(opHsbw), o(opEndchar)),
		"A": charstring(true, 100, 500, o(opHsbw), 500, 0, o(opRlineto), 0, 700, o(opRlineto),
			-500, 0, o(opRlineto), o(opClose), o(opEndchar)),
		"B": charstring(true, append([]any{100, 500, o(opHsbw), 0, 0, o(opRmoveto)}, append(flex,
			-400, 0, o(opRlineto), o(opClose), o(opEndchar))...)...),
		"grave": charstring(true, 200, 300, o(opHsbw), 0, 800, o(opRmoveto),
			100, 0, o(opRlineto), 0, 100, o(opRlineto), -100, 0, o(opRlineto), o(opClose), o(opEndchar)),
		"Agrave": charstring(true, 100, 500, o(opHsbw), 200, 50, 0, 65, 193, o(12, 6)),
	}
	var priv bytes.Buffer
	priv.WriteString("dup /Private 8 dict dup begin\n/RD{string currentfile exch readstring pop}executeonly def\n")
	priv.WriteString("/ND{noaccess def}executeonly def\n/NP{noaccess put}executeonly def\n/lenIV 4 def\n")
	priv.WriteString("/Subrs 4 array\n")
	for i, s := range subrs {
		e := enc(s)
		priv.WriteString("dup " + itoa(i) + " " + itoa(len(e)) + " RD ")
		priv.Write(e)
		priv.WriteString(" NP\n")
	}
	priv.WriteString("ND\n2 index /CharStrings 5 dict dup begin\n")
	for _, n := range []string{".notdef", "A", "B", "grave", "Agrave"} {
		e := enc(glyphs[n])
		priv.WriteString("/" + n + " " + itoa(len(e)) + " RD ")
		priv.Write(e)
		priv.WriteString(" ND\n")
	}
	priv.WriteString("end\nend\nreadonly put\nnoaccess put\ndup/FontName get exch definefont pop\nmark currentfile closefile\n")

	var b bytes.Buffer
	b.WriteString("%!PS-AdobeFont-1.0: Test 001.000\n12 dict begin\n/FontName /Test def\n/FontType 1 def\n")
	b.WriteString("/FontMatrix [0.001 0 0 0.001 0 0] readonly def\n/Encoding 256 array\n")
	b.WriteString("0 1 255 {1 index exch /.notdef put} for\ndup 65 /A put\ndup 66 /B put\n")
	b.WriteString("dup 192 /Agrave put\ndup 193 /grave put\nreadonly def\ncurrentfile eexec\n")
	e := encrypt(priv.Bytes(), 55665)
	if hex {
		const digits = "0123456789abcdef"
		for i, c := range e {
			b.WriteByte(digits[c>>4])
			b.WriteByte(digits[c&15])
			if i%32 == 31 {
				b.WriteByte('\n')
			}
		}
	} else {
		b.Write(e)
	}
	b.WriteString("\n" + string(bytes.Repeat([]byte("0"), 64)) + "\ncleartomark\n")
	return b.Bytes()
}

// encrypt applies Type 1 encryption with key r after four zero bytes.
func encrypt(plain []byte, r uint16) []byte {
	out := make([]byte, 0, len(plain)+4)
	for _, p := range append([]byte{0, 0, 0, 0}, plain...) {
		c := p ^ byte(r>>8)
		r = (uint16(c)+r)*52845 + 22719
		out = append(out, c)
	}
	return out
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
