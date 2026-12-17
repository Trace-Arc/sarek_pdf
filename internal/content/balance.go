package content

import (
	"bytes"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// SaveBalance reports how a content stream uses the graphics state stack
// (ISO 32000-2 §8.4.2). end is the number of q operators still open at the
// end of the stream; low is the lowest depth reached, negative when the
// stream restores (Q) more states than it saved. Both are relative to the
// depth at the start of the stream.
//
// It only tokenises: strings, names, comments, dictionaries and inline
// image data are skipped without building objects, so it runs at memory
// speed and does not allocate.
func SaveBalance(data []byte) (end, low int) {
	depth := 0
	for i := 0; i < len(data); {
		c := data[i]
		switch {
		case pdf.IsWhite(c):
			i++
		case c == '%':
			for i < len(data) && data[i] != '\n' && data[i] != '\r' {
				i++
			}
		case c == '(':
			i = skipLiteral(data, i)
		case c == '<':
			if i+1 < len(data) && data[i+1] == '<' {
				i += 2
				continue
			}
			j := bytes.IndexByte(data[i:], '>')
			if j < 0 {
				return depth, low
			}
			i += j + 1
		case c == '/':
			i++
			for i < len(data) && pdf.IsRegular(data[i]) {
				i++
			}
		case !pdf.IsRegular(c): // other delimiters: [ ] { } > )
			i++
		default:
			j := i
			for j < len(data) && pdf.IsRegular(data[j]) {
				j++
			}
			tok := data[i:j]
			i = j
			switch {
			case len(tok) == 1 && tok[0] == 'q':
				depth++
			case len(tok) == 1 && tok[0] == 'Q':
				depth--
				low = min(low, depth)
			case len(tok) == 2 && tok[0] == 'B' && tok[1] == 'I':
				i = skipInlineImage(data, i)
			}
		}
	}
	return depth, low
}

// skipLiteral returns the position after the literal string starting at
// data[i] == '(' (ISO 32000-2 §7.3.4.2: balanced parentheses, backslash
// escapes).
func skipLiteral(data []byte, i int) int {
	nest := 0
	for ; i < len(data); i++ {
		switch data[i] {
		case '\\':
			i++
		case '(':
			nest++
		case ')':
			if nest--; nest == 0 {
				return i + 1
			}
		}
	}
	return len(data)
}

// skipInlineImage returns the position after the EI operator of an
// inline image whose BI operator ends at data[i].
func skipInlineImage(data []byte, i int) int {
	for i < len(data) {
		c := data[i]
		if !pdf.IsRegular(c) {
			if c == '(' {
				i = skipLiteral(data, i)
			} else {
				i++
			}
			continue
		}
		j := i
		for j < len(data) && pdf.IsRegular(data[j]) {
			j++
		}
		if j-i == 2 && data[i] == 'I' && data[i+1] == 'D' {
			start := min(j+1, len(data)) // one white-space byte follows ID
			return min(findEI(data, start)+2, len(data))
		}
		i = j
	}
	return len(data)
}
