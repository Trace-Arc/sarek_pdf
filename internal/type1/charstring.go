package type1

import (
	"errors"

	"github.com/Trace-Arc/sarek_pdf/internal/cff"
)

const (
	maxStack = 48
	maxDepth = 10
	maxOps   = 1 << 16
)

var (
	errCharstring = errors.New("type1: invalid charstring")
	errEnd        = errors.New("end")
)

// Outline draws the glyph called name into sink, in glyph space.
func (f *Font) Outline(name string, sink Sink) error {
	cs, ok := f.charStrings[name]
	if !ok {
		return errors.New("type1: no glyph " + name)
	}
	m := machine{f: f, sink: sink}
	err := m.run(cs, 0)
	m.closePath()
	if err == errEnd {
		err = nil
	}
	return err
}

// machine runs a Type 1 charstring.
type machine struct {
	f      *Font
	sink   Sink
	stack  [maxStack]float64
	n      int
	ps     []float64 // results of othersubrs, for pop
	x, y   float64
	sbx    float64
	open   bool
	flex   bool
	flexPt [][2]float64
	ops    int
	accent bool
}

func (m *machine) push(v float64) error {
	if m.n >= maxStack {
		return errCharstring
	}
	m.stack[m.n] = v
	m.n++
	return nil
}

func (m *machine) closePath() {
	if m.open {
		m.sink.Close()
		m.open = false
	}
}

func (m *machine) moveTo(x, y float64) {
	m.x, m.y = x, y
	if m.flex {
		return // flex points are collected by othersubr 2
	}
	m.closePath()
	m.sink.MoveTo(x, y)
	m.open = true
}

func (m *machine) lineTo(x, y float64) {
	if !m.open {
		m.sink.MoveTo(m.x, m.y)
		m.open = true
	}
	m.x, m.y = x, y
	m.sink.LineTo(x, y)
}

func (m *machine) curveTo(x1, y1, x2, y2, x, y float64) {
	if !m.open {
		m.sink.MoveTo(m.x, m.y)
		m.open = true
	}
	m.x, m.y = x, y
	m.sink.CubeTo(x1, y1, x2, y2, x, y)
}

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
			if err := m.push(float64(v)); err != nil {
				return err
			}
			i += 4
			continue
		}
		a := m.stack[:m.n]
		switch b {
		case 13: // hsbw
			if len(a) >= 2 {
				m.sbx = a[0]
				m.x, m.y = a[0], 0
			}
		case 21: // rmoveto
			if len(a) >= 2 {
				m.moveTo(m.x+a[0], m.y+a[1])
			}
		case 22: // hmoveto
			if len(a) >= 1 {
				m.moveTo(m.x+a[0], m.y)
			}
		case 4: // vmoveto
			if len(a) >= 1 {
				m.moveTo(m.x, m.y+a[0])
			}
		case 5: // rlineto
			if len(a) >= 2 {
				m.lineTo(m.x+a[0], m.y+a[1])
			}
		case 6: // hlineto
			if len(a) >= 1 {
				m.lineTo(m.x+a[0], m.y)
			}
		case 7: // vlineto
			if len(a) >= 1 {
				m.lineTo(m.x, m.y+a[0])
			}
		case 8: // rrcurveto
			if len(a) >= 6 {
				m.rcurve(a[0], a[1], a[2], a[3], a[4], a[5])
			}
		case 30: // vhcurveto
			if len(a) >= 4 {
				m.rcurve(0, a[0], a[1], a[2], a[3], 0)
			}
		case 31: // hvcurveto
			if len(a) >= 4 {
				m.rcurve(a[0], 0, a[1], a[2], 0, a[3])
			}
		case 9: // closepath
			m.closePath()
		case 10: // callsubr
			if m.n == 0 {
				return errCharstring
			}
			m.n--
			k := int(m.stack[m.n])
			if k < 0 || k >= len(m.f.subrs) {
				return errCharstring
			}
			if err := m.run(m.f.subrs[k], depth+1); err != nil {
				return err
			}
			continue
		case 11: // return
			return nil
		case 14: // endchar
			m.closePath()
			return errEnd
		case 1, 3: // hstem, vstem
		case 12:
			if i >= len(code) {
				return errCharstring
			}
			e := code[i]
			i++
			keep, err := m.escape(e, depth)
			if err != nil {
				return err
			}
			if keep {
				continue
			}
		}
		m.n = 0
	}
	return nil
}

// escape runs a two-byte operator; keep reports that it left results on
// the stack.
func (m *machine) escape(e byte, depth int) (keep bool, err error) {
	a := m.stack[:m.n]
	switch e {
	case 7: // sbw
		if len(a) >= 4 {
			m.sbx = a[0]
			m.x, m.y = a[0], a[1]
		}
	case 6: // seac
		if len(a) >= 5 && !m.accent {
			return false, m.seac(a[0], a[1], a[2], byte(a[3]), byte(a[4]))
		}
		return false, errEnd
	case 12: // div
		if len(a) < 2 {
			return false, errCharstring
		}
		if a[len(a)-1] != 0 {
			a[len(a)-2] /= a[len(a)-1]
		}
		m.n--
		return true, nil
	case 16: // callothersubr
		if len(a) < 2 {
			return false, errCharstring
		}
		num, n := int(a[len(a)-1]), int(a[len(a)-2])
		if n < 0 || n > len(a)-2 {
			return false, errCharstring
		}
		args := a[len(a)-2-n : len(a)-2]
		m.n -= n + 2
		m.othersubr(num, args)
		return true, nil
	case 17: // pop
		if len(m.ps) > 0 {
			v := m.ps[len(m.ps)-1]
			m.ps = m.ps[:len(m.ps)-1]
			return true, m.push(v)
		}
		return true, nil
	case 33: // setcurrentpoint
		if len(a) >= 2 {
			m.x, m.y = a[0], a[1]
		}
	}
	// dotsection, vstem3, hstem3 and others clear the stack.
	return false, nil
}

// othersubr runs the standard other subroutines: flex (0, 1, 2) and hint
// replacement (3). Others return their arguments, for pop.
func (m *machine) othersubr(num int, args []float64) {
	m.ps = m.ps[:0]
	switch num {
	case 1:
		m.flex = true
		m.flexPt = m.flexPt[:0]
	case 2:
		if m.flex {
			m.flexPt = append(m.flexPt, [2]float64{m.x, m.y})
		}
	case 0:
		// The first point is the reference point; the next six are two
		// curves.
		if m.flex {
			m.flex = false
			if p := m.flexPt; len(p) >= 7 {
				m.curveTo(p[1][0], p[1][1], p[2][0], p[2][1], p[3][0], p[3][1])
				m.curveTo(p[4][0], p[4][1], p[5][0], p[5][1], p[6][0], p[6][1])
			}
		}
		// The charstring pops the end point, y last.
		m.ps = append(m.ps, m.y, m.x)
	case 3:
		m.ps = append(m.ps, 3)
	case 14, 15, 16, 17, 18:
		// Multiple master blending: n values, each the first master's
		// value followed by the other masters' deltas, weighted.
		n := [...]int{1, 2, 3, 4, 6}[num-14]
		k := len(m.f.weights)
		if k >= 2 && len(args) == n*k {
			for i := n - 1; i >= 0; i-- {
				v := args[i]
				for j := 1; j < k; j++ {
					v += m.f.weights[j] * args[n+i*(k-1)+j-1]
				}
				m.ps = append(m.ps, v)
			}
			return
		}
		for k := len(args) - 1; k >= 0; k-- {
			m.ps = append(m.ps, args[k])
		}
	default:
		for k := len(args) - 1; k >= 0; k-- {
			m.ps = append(m.ps, args[k])
		}
	}
}

// seac draws an accented character from the glyphs the standard encoding
// gives the base and accent codes. The accent's origin is (adx, ady)
// from the base's; its outline already includes its sidebearing asb,
// and the base's the character's own.
func (m *machine) seac(asb, adx, ady float64, base, accent byte) error {
	m.closePath()
	bc, ok1 := m.f.charStrings[cff.StandardName(base)]
	ac, ok2 := m.f.charStrings[cff.StandardName(accent)]
	if !ok1 || !ok2 {
		return errEnd
	}
	sub := machine{f: m.f, sink: m.sink, accent: true}
	if err := sub.run(bc, 0); err != nil && err != errEnd {
		return err
	}
	sub.closePath()
	off := offsetSink{Sink: m.sink, dx: adx + m.sbx - asb, dy: ady}
	sub = machine{f: m.f, sink: &off, accent: true}
	if err := sub.run(ac, 0); err != nil && err != errEnd {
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
