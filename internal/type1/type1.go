// Package type1 reads Type 1 font programs, as PDF files embed them
// (FontFile), and draws their glyphs from Type 1 charstrings (Adobe Type
// 1 Font Format).
package type1

import (
	"bytes"
	"errors"
	"strconv"

	"github.com/Trace-Arc/sarek_pdf/internal/cff"
)

// Sink receives a glyph's outline in glyph space, y up.
type Sink = cff.Sink

// Font is a parsed Type 1 font, read-only after Parse.
type Font struct {
	matrix      [6]float64
	encoding    [256]string
	charStrings map[string][]byte // decrypted, without their lenIV bytes
	subrs       [][]byte
	// weights of a multiple master font's masters, for the instance its
	// WeightVector selects.
	weights []float64
}

// ErrInvalid reports a font program that cannot be read.
var ErrInvalid = errors.New("type1: invalid font")

// Parse reads a Type 1 font program: its clear text, then the part
// encrypted with eexec, in binary or hexadecimal, with or without the
// segment headers of the PFB format.
func Parse(data []byte) (*Font, error) {
	data = stripPFB(data)
	i := bytes.Index(data, []byte("eexec"))
	if i < 0 {
		return nil, ErrInvalid
	}
	clear := data[:i]
	enc := data[i+5:]
	for len(enc) > 0 && (enc[0] == '\r' || enc[0] == '\n' || enc[0] == ' ' || enc[0] == '\t') {
		enc = enc[1:]
	}
	if isHex(enc) {
		enc = fromHex(enc)
	}
	priv := decrypt(enc, 55665, 4)

	f := &Font{matrix: [6]float64{0.001, 0, 0, 0.001, 0, 0}, charStrings: map[string][]byte{}}
	if m := numbersAfter(clear, "/FontMatrix", 6); len(m) == 6 {
		f.matrix = [6]float64(m)
	}
	f.readEncoding(clear)
	if i := bytes.Index(clear, []byte("/WeightVector")); i >= 0 {
		if w := numbersAfter(clear[i:], "/WeightVector", 16); len(w) >= 2 {
			f.weights = w
		}
	}
	lenIV := 4
	if v := numbersAfter(priv, "/lenIV", 1); len(v) == 1 {
		lenIV = int(v[0])
	}
	f.readSubrs(priv, lenIV)
	f.readCharStrings(priv, lenIV)
	if len(f.charStrings) == 0 {
		return nil, ErrInvalid
	}
	return f, nil
}

// stripPFB joins the data of PFB segments; other data is returned as is.
func stripPFB(b []byte) []byte {
	if len(b) < 6 || b[0] != 0x80 {
		return b
	}
	var out []byte
	for len(b) >= 6 && b[0] == 0x80 && (b[1] == 1 || b[1] == 2) {
		n := int(b[2]) | int(b[3])<<8 | int(b[4])<<16 | int(b[5])<<24
		b = b[6:]
		if n < 0 || n > len(b) {
			n = len(b)
		}
		out = append(out, b[:n]...)
		b = b[n:]
	}
	return out
}

func isHex(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	for _, c := range b[:4] {
		if hexVal(c) < 0 {
			return false
		}
	}
	return true
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func fromHex(b []byte) []byte {
	out := make([]byte, 0, len(b)/2)
	hi := -1
	for _, c := range b {
		v := hexVal(c)
		if v < 0 {
			continue
		}
		if hi < 0 {
			hi = v
		} else {
			out = append(out, byte(hi<<4|v))
			hi = -1
		}
	}
	return out
}

// decrypt undoes Type 1 encryption with key r, dropping the first skip
// bytes of plain text.
func decrypt(b []byte, r uint16, skip int) []byte {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		out = append(out, c^byte(r>>8))
		r = (uint16(c)+r)*52845 + 22719
	}
	if skip < 0 {
		skip = 0
	}
	if skip > len(out) {
		return nil
	}
	return out[skip:]
}

// charstring decrypts a charstring; a negative lenIV means it is not
// encrypted.
func charstring(b []byte, lenIV int) []byte {
	if lenIV < 0 {
		return b
	}
	return decrypt(b, 4330, lenIV)
}

// ---- tokens ----

type scanner struct {
	b []byte
	p int
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == 0
}

func isDelim(c byte) bool {
	return c == '[' || c == ']' || c == '{' || c == '}' || c == '(' || c == ')' || c == '<' || c == '>' || c == '/' || c == '%'
}

// token returns the next token: a name with its slash, a delimiter, or a
// run of regular characters.
func (s *scanner) token() []byte {
	for s.p < len(s.b) {
		c := s.b[s.p]
		if isSpace(c) {
			s.p++
			continue
		}
		if c == '%' {
			for s.p < len(s.b) && s.b[s.p] != '\n' && s.b[s.p] != '\r' {
				s.p++
			}
			continue
		}
		break
	}
	if s.p >= len(s.b) {
		return nil
	}
	start := s.p
	c := s.b[s.p]
	s.p++
	if isDelim(c) && c != '/' {
		return s.b[start:s.p]
	}
	for s.p < len(s.b) && !isSpace(s.b[s.p]) && !isDelim(s.b[s.p]) {
		s.p++
	}
	return s.b[start:s.p]
}

func (s *scanner) int() (int, bool) {
	t := s.token()
	v, err := strconv.Atoi(string(t))
	return v, err == nil
}

// binary reads n bytes after the single space that follows an RD token.
func (s *scanner) binary(n int) ([]byte, bool) {
	s.p++ // the space
	if n < 0 || s.p+n > len(s.b) || s.p > len(s.b) {
		return nil, false
	}
	b := s.b[s.p : s.p+n]
	s.p += n
	return b, true
}

// numbersAfter reads up to n numbers after key, skipping brackets.
func numbersAfter(b []byte, key string, n int) []float64 {
	i := bytes.Index(b, []byte(key))
	if i < 0 {
		return nil
	}
	s := scanner{b: b, p: i + len(key)}
	var out []float64
	for len(out) < n {
		t := s.token()
		if t == nil {
			break
		}
		if len(t) == 1 && (t[0] == '[' || t[0] == '{') {
			continue
		}
		v, err := strconv.ParseFloat(string(t), 64)
		if err != nil {
			break
		}
		out = append(out, v)
	}
	return out
}

func (f *Font) readEncoding(clear []byte) {
	i := bytes.Index(clear, []byte("/Encoding"))
	if i < 0 {
		return
	}
	s := scanner{b: clear, p: i + len("/Encoding")}
	t := s.token()
	if string(t) == "StandardEncoding" {
		for c := 0; c < 256; c++ {
			f.encoding[c] = cff.StandardName(byte(c))
		}
		return
	}
	// "dup <code> /<name> put" entries, up to "readonly def" or "def".
	for {
		t = s.token()
		if t == nil || string(t) == "def" || string(t) == "readonly" {
			return
		}
		if string(t) != "dup" {
			continue
		}
		code, ok := s.int()
		name := s.token()
		if !ok || code < 0 || code > 255 || len(name) < 2 || name[0] != '/' {
			continue
		}
		f.encoding[code] = string(name[1:])
	}
}

func (f *Font) readSubrs(priv []byte, lenIV int) {
	i := bytes.Index(priv, []byte("/Subrs"))
	if i < 0 {
		return
	}
	s := scanner{b: priv, p: i + len("/Subrs")}
	n, ok := s.int()
	if !ok || n <= 0 || n > 1<<16 {
		return
	}
	f.subrs = make([][]byte, n)
	s.token() // array
	for {
		t := s.token()
		for t != nil && string(t) != "dup" {
			// "NP", "|", "noaccess put" between entries.
			switch string(t) {
			case "NP", "|", "noaccess", "put", "readonly":
				t = s.token()
				continue
			}
			return
		}
		if t == nil {
			return
		}
		k, ok1 := s.int()
		ln, ok2 := s.int()
		s.token() // RD or -|
		bin, ok3 := s.binary(ln)
		if !ok1 || !ok2 || !ok3 {
			return
		}
		if k >= 0 && k < n {
			f.subrs[k] = charstring(bin, lenIV)
		}
	}
}

func (f *Font) readCharStrings(priv []byte, lenIV int) {
	i := bytes.Index(priv, []byte("/CharStrings"))
	if i < 0 {
		return
	}
	s := scanner{b: priv, p: i + len("/CharStrings")}
	for t := s.token(); t != nil && string(t) != "begin"; t = s.token() {
	}
	for {
		t := s.token()
		if t == nil || string(t) == "end" {
			return
		}
		if t[0] != '/' {
			continue // ND, |-, noaccess def
		}
		name := string(t[1:])
		ln, ok := s.int()
		if !ok {
			return
		}
		s.token() // RD or -|
		bin, ok := s.binary(ln)
		if !ok {
			return
		}
		f.charStrings[name] = charstring(bin, lenIV)
	}
}

// Matrix is the transformation from glyph space to text space.
func (f *Font) Matrix() [6]float64 { return f.matrix }

// EncodingName returns the glyph name the font's built-in encoding gives
// code, or "".
func (f *Font) EncodingName(code byte) string { return f.encoding[code] }

// HasGlyph reports whether the font has a glyph called name.
func (f *Font) HasGlyph(name string) bool { _, ok := f.charStrings[name]; return ok }
