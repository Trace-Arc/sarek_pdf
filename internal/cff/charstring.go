package cff

import (
	"errors"
	"math"
)

// Limits against hostile programs.
const (
	maxStack     = 48
	maxDepth     = 10
	maxOps       = 1 << 16
	maxTransient = 32
)

var errCharstring = errors.New("cff: invalid charstring")

// Outline draws glyph g into sink, in glyph space (apply Matrix for text
// space).
func (f *Font) Outline(g uint16, sink Sink) error {
	if int(g) >= f.NumGlyphs() {
		return errors.New("cff: glyph out of range")
	}
	m := machine{f: f, sink: sink, local: f.fds[f.fd(g)].subrs}
	err := m.run(f.charStrings.get(int(g)), 0)
	if err == errEnd {
		err = nil
	}
	m.closePath()
	return err
}

var errEnd = errors.New("end")

// machine runs a Type 2 charstring (Adobe Technical Note 5177).
type machine struct {
	f      *Font
	sink   Sink
	local  index
	stack  [maxStack]float64
	n      int
	x, y   float64
	open   bool
	stems  int
	width  bool // the optional width argument has been dealt with
	ops    int
	trans  [maxTransient]float64
	accent bool // drawing the parts of an accented character
}

func bias(n int) int {
	switch {
	case n < 1240:
		return 107
	case n < 33900:
		return 1131
	}
	return 32768
}

func (m *machine) push(v float64) error {
	if m.n >= maxStack {
		return errCharstring
	}
	m.stack[m.n] = v
	m.n++
	return nil
}

// args drops the glyph width when this is the first operator that clears
// the stack and the stack holds one argument more than the operator
// takes (odd: the operator takes an even number).
func (m *machine) args(odd bool, fixed int) []float64 {
	a := m.stack[:m.n]
	if !m.width {
		m.width = true
		if (odd && len(a)%2 == 1) || (fixed > 0 && len(a) > fixed) {
			a = a[1:]
		}
	}
	return a
}

func (m *machine) moveTo(x, y float64) {
	m.closePath()
	m.x, m.y = x, y
	m.sink.MoveTo(x, y)
	m.open = true
}

func (m *machine) closePath() {
	if m.open {
		m.sink.Close()
		m.open = false
	}
}

func (m *machine) lineTo(x, y float64) {
	if !m.open {
		m.moveTo(m.x, m.y)
	}
	m.x, m.y = x, y
	m.sink.LineTo(x, y)
}

func (m *machine) curveTo(x1, y1, x2, y2, x, y float64) {
	if !m.open {
		m.moveTo(m.x, m.y)
	}
	m.x, m.y = x, y
	m.sink.CubeTo(x1, y1, x2, y2, x, y)
}

// rcurve draws a curve from relative offsets, each from the point
// before.
func (m *machine) rcurve(dx1, dy1, dx2, dy2, dx3, dy3 float64) {
	x1, y1 := m.x+dx1, m.y+dy1
	x2, y2 := x1+dx2, y1+dy2
	m.curveTo(x1, y1, x2, y2, x2+dx3, y2+dy3)
}

func (m *machine) run(code []byte, depth int) error {
	if depth > maxDepth {
		return errCharstring
	}
	for i := 0; i < len(code); {
		m.ops++
		if m.ops > maxOps {
			return errCharstring
		}
		b := code[i]
		i++
		switch {
		case b == 28:
			if i+2 > len(code) {
				return errCharstring
			}
			if err := m.push(float64(int16(uint16(code[i])<<8 | uint16(code[i+1])))); err != nil {
				return err
			}
			i += 2
			continue
		case b >= 32 && b <= 246:
			if err := m.push(float64(int(b) - 139)); err != nil {
				return err
			}
			continue
		case b >= 247 && b <= 250:
			if i >= len(code) {
				return errCharstring
			}
			if err := m.push(float64((int(b)-247)*256 + int(code[i]) + 108)); err != nil {
				return err
			}
			i++
			continue
		case b >= 251 && b <= 254:
			if i >= len(code) {
				return errCharstring
			}
			if err := m.push(float64(-(int(b)-251)*256 - int(code[i]) - 108)); err != nil {
				return err
			}
			i++
			continue
		case b == 255:
			if i+4 > len(code) {
				return errCharstring
			}
			v := int32(uint32(code[i])<<24 | uint32(code[i+1])<<16 | uint32(code[i+2])<<8 | uint32(code[i+3]))
			if err := m.push(float64(v) / 65536); err != nil {
				return err
			}
			i += 4
			continue
		}
		// An operator.
		switch b {
		case 1, 3, 18, 23: // hstem, vstem, hstemhm, vstemhm
			m.stems += len(m.args(true, 0)) / 2
		case 19, 20: // hintmask, cntrmask: stems may precede it as vstems
			m.stems += len(m.args(true, 0)) / 2
			i += (m.stems + 7) / 8
		case 21: // rmoveto
			a := m.args(false, 2)
			if len(a) >= 2 {
				m.moveTo(m.x+a[0], m.y+a[1])
			}
		case 22: // hmoveto
			if a := m.args(false, 1); len(a) >= 1 {
				m.moveTo(m.x+a[0], m.y)
			}
		case 4: // vmoveto
			if a := m.args(false, 1); len(a) >= 1 {
				m.moveTo(m.x, m.y+a[0])
			}
		case 5: // rlineto
			a := m.stack[:m.n]
			for k := 0; k+1 < len(a); k += 2 {
				m.lineTo(m.x+a[k], m.y+a[k+1])
			}
		case 6, 7: // hlineto, vlineto: alternating directions
			horiz := b == 6
			for _, d := range m.stack[:m.n] {
				if horiz {
					m.lineTo(m.x+d, m.y)
				} else {
					m.lineTo(m.x, m.y+d)
				}
				horiz = !horiz
			}
		case 8: // rrcurveto
			a := m.stack[:m.n]
			for k := 0; k+5 < len(a); k += 6 {
				m.rcurve(a[k], a[k+1], a[k+2], a[k+3], a[k+4], a[k+5])
			}
		case 24: // rcurveline
			a := m.stack[:m.n]
			k := 0
			for ; k+7 < len(a); k += 6 {
				m.rcurve(a[k], a[k+1], a[k+2], a[k+3], a[k+4], a[k+5])
			}
			if k+1 < len(a) {
				m.lineTo(m.x+a[k], m.y+a[k+1])
			}
		case 25: // rlinecurve
			a := m.stack[:m.n]
			k := 0
			for ; k+7 < len(a); k += 2 {
				m.lineTo(m.x+a[k], m.y+a[k+1])
			}
			if k+5 < len(a) {
				m.rcurve(a[k], a[k+1], a[k+2], a[k+3], a[k+4], a[k+5])
			}
		case 26, 27: // vvcurveto, hhcurveto
			a := m.stack[:m.n]
			var d1 float64
			if len(a)%4 == 1 {
				d1, a = a[0], a[1:]
			}
			for k := 0; k+3 < len(a); k += 4 {
				if b == 26 {
					m.rcurve(d1, a[k], a[k+1], a[k+2], 0, a[k+3])
				} else {
					m.rcurve(a[k], d1, a[k+1], a[k+2], a[k+3], 0)
				}
				d1 = 0
			}
		case 30, 31: // vhcurveto, hvcurveto: alternating tangents
			a := m.stack[:m.n]
			horiz := b == 31
			for k := 0; k+3 < len(a); k += 4 {
				var last float64
				if len(a)-k == 5 {
					last = a[k+4]
				}
				if horiz {
					m.rcurve(a[k], 0, a[k+1], a[k+2], last, a[k+3])
				} else {
					m.rcurve(0, a[k], a[k+1], a[k+2], a[k+3], last)
				}
				horiz = !horiz
			}
		case 10, 29: // callsubr, callgsubr
			if m.n == 0 {
				return errCharstring
			}
			m.n--
			subrs := m.local
			if b == 29 {
				subrs = m.f.gsubrs
			}
			k := int(m.stack[m.n]) + bias(subrs.n)
			if k < 0 || k >= subrs.n {
				return errCharstring
			}
			if err := m.run(subrs.get(k), depth+1); err != nil {
				return err
			}
			continue // the subroutine left its stack
		case 11: // return
			return nil
		case 14: // endchar
			a := m.args(false, 4)
			if len(a) == 4 && !m.accent {
				return m.seac(a[0], a[1], byte(a[2]), byte(a[3]))
			}
			m.closePath()
			return errEnd
		case 12:
			if i >= len(code) {
				return errCharstring
			}
			e := code[i]
			i++
			if err := m.escape(e); err != nil {
				return err
			}
			if e < 34 || e > 37 {
				continue // arithmetic keeps its result on the stack
			}
		default:
			// Reserved operators clear the stack.
		}
		m.n = 0
	}
	return nil
}

// seac draws an accented character from the glyphs the standard encoding
// gives the base and accent codes, the accent offset by (adx, ady).
func (m *machine) seac(adx, ady float64, base, accent byte) error {
	m.closePath()
	bg, ok1 := m.f.GlyphByName(StandardName(base))
	ag, ok2 := m.f.GlyphByName(StandardName(accent))
	if !ok1 || !ok2 {
		return errEnd
	}
	sub := machine{f: m.f, sink: m.sink, local: m.local, accent: true}
	if err := sub.run(m.f.charStrings.get(int(bg)), 0); err != nil && err != errEnd {
		return err
	}
	sub.closePath()
	off := offsetSink{Sink: m.sink, dx: adx, dy: ady}
	sub = machine{f: m.f, sink: &off, local: m.local, accent: true}
	if err := sub.run(m.f.charStrings.get(int(ag)), 0); err != nil && err != errEnd {
		return err
	}
	sub.closePath()
	return errEnd
}

type offsetSink struct {
	Sink
	dx, dy float64
}

func (o *offsetSink) MoveTo(x, y float64) { o.Sink.MoveTo(x+o.dx, y+o.dy) }
func (o *offsetSink) LineTo(x, y float64) { o.Sink.LineTo(x+o.dx, y+o.dy) }
func (o *offsetSink) CubeTo(x1, y1, x2, y2, x, y float64) {
	o.Sink.CubeTo(x1+o.dx, y1+o.dy, x2+o.dx, y2+o.dy, x+o.dx, y+o.dy)
}

// escape runs a two-byte operator: flex curves and the arithmetic and
// storage operators.
func (m *machine) escape(e byte) error {
	a := m.stack[:m.n]
	need := func(k int) bool { return len(a) >= k }
	pop := func() float64 { m.n--; return m.stack[m.n] }
	switch e {
	case 35: // flex
		if need(12) {
			m.rcurve(a[0], a[1], a[2], a[3], a[4], a[5])
			m.rcurve(a[6], a[7], a[8], a[9], a[10], a[11])
		}
	case 34: // hflex
		if need(7) {
			y0 := m.y
			m.rcurve(a[0], 0, a[1], a[2], a[3], 0)
			m.rcurve(a[4], 0, a[5], y0-m.y, a[6], 0)
		}
	case 36: // hflex1
		if need(9) {
			y0 := m.y
			m.rcurve(a[0], a[1], a[2], a[3], a[4], 0)
			m.rcurve(a[5], 0, a[6], a[7], a[8], y0-m.y-a[7])
		}
	case 37: // flex1
		if need(11) {
			x0, y0 := m.x, m.y
			dx := a[0] + a[2] + a[4] + a[6] + a[8]
			dy := a[1] + a[3] + a[5] + a[7] + a[9]
			m.rcurve(a[0], a[1], a[2], a[3], a[4], a[5])
			x2, y2 := m.x+a[6], m.y+a[7]
			x3, y3 := x2+a[8], y2+a[9]
			if math.Abs(dx) > math.Abs(dy) {
				m.curveTo(x2, y2, x3, y3, x3+a[10], y0)
			} else {
				m.curveTo(x2, y2, x3, y3, x0, y3+a[10])
			}
		}
	case 3, 4: // and, or
		if !need(2) {
			return errCharstring
		}
		y, x := pop(), pop()
		r := x != 0 && y != 0
		if e == 4 {
			r = x != 0 || y != 0
		}
		m.push(b2f(r))
	case 5: // not
		if !need(1) {
			return errCharstring
		}
		m.push(b2f(pop() == 0))
	case 9, 14, 26: // abs, neg, sqrt
		if !need(1) {
			return errCharstring
		}
		v := pop()
		switch e {
		case 9:
			v = math.Abs(v)
		case 14:
			v = -v
		case 26:
			v = math.Sqrt(math.Max(v, 0))
		}
		m.push(v)
	case 10, 11, 12, 24, 15: // add, sub, div, mul, eq
		if !need(2) {
			return errCharstring
		}
		y, x := pop(), pop()
		var v float64
		switch e {
		case 10:
			v = x + y
		case 11:
			v = x - y
		case 12:
			if y != 0 {
				v = x / y
			}
		case 24:
			v = x * y
		case 15:
			v = b2f(x == y)
		}
		m.push(v)
	case 18: // drop
		if need(1) {
			pop()
		}
	case 20: // put
		if !need(2) {
			return errCharstring
		}
		k, v := int(pop()), pop()
		if k >= 0 && k < maxTransient {
			m.trans[k] = v
		}
	case 21: // get
		if !need(1) {
			return errCharstring
		}
		k := int(pop())
		v := 0.0
		if k >= 0 && k < maxTransient {
			v = m.trans[k]
		}
		m.push(v)
	case 22: // ifelse
		if !need(4) {
			return errCharstring
		}
		v2, v1, s2, s1 := pop(), pop(), pop(), pop()
		if v1 > v2 {
			s1 = s2
		}
		m.push(s1)
	case 23: // random: any value in (0, 1]; a fixed one keeps output deterministic
		m.push(0.5)
	case 27: // dup
		if !need(1) {
			return errCharstring
		}
		return m.push(a[len(a)-1])
	case 28: // exch
		if need(2) {
			a[len(a)-1], a[len(a)-2] = a[len(a)-2], a[len(a)-1]
		}
	case 29: // index
		if !need(1) {
			return errCharstring
		}
		k := int(pop())
		if k < 0 {
			k = 0
		}
		if k >= m.n {
			return errCharstring
		}
		return m.push(m.stack[m.n-1-k])
	case 30: // roll
		if !need(2) {
			return errCharstring
		}
		j, n := int(pop()), int(pop())
		if n <= 0 || n > m.n {
			return errCharstring
		}
		s := m.stack[m.n-n : m.n]
		j %= n
		if j < 0 {
			j += n
		}
		var tmp [maxStack]float64
		for k := range s {
			tmp[(k+j)%n] = s[k]
		}
		copy(s, tmp[:n])
	default:
		// dotsection and reserved operators.
		m.n = 0
	}
	return nil
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
