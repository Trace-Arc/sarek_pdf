package render

import (
	"math"
	"strconv"
)

// The PostScript calculator of type 4 functions (ISO 32000-2 §7.10.5):
// numbers, operators and the procedures of if and ifelse.

type psOp struct {
	op   string
	num  float64
	isN  bool
	then []psOp // if, ifelse
	els  []psOp // ifelse
}

func parsePS(b []byte) []psOp {
	toks := psTokens(b)
	i := 0
	// The program is one procedure.
	for i < len(toks) && toks[i] != "{" {
		i++
	}
	if i >= len(toks) {
		return nil
	}
	i++
	prog, _ := psBlock(toks, i, 0)
	return prog
}

func psTokens(b []byte) []string {
	var out []string
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == '{' || c == '}':
			out = append(out, string(c))
			i++
		case c == '%':
			for i < len(b) && b[i] != '\n' && b[i] != '\r' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == 0:
			i++
		default:
			j := i
			for j < len(b) && !(b[j] == ' ' || b[j] == '\t' || b[j] == '\n' || b[j] == '\r' || b[j] == '{' || b[j] == '}' || b[j] == '%') {
				j++
			}
			out = append(out, string(b[i:j]))
			i = j
		}
	}
	return out
}

// psBlock parses the tokens of a procedure from i to its closing brace.
func psBlock(toks []string, i, depth int) ([]psOp, int) {
	var ops []psOp
	var pending [][]psOp // procedures waiting for if/ifelse
	for i < len(toks) {
		t := toks[i]
		i++
		switch t {
		case "}":
			return ops, i
		case "{":
			if depth > 32 {
				return ops, len(toks)
			}
			var p []psOp
			p, i = psBlock(toks, i, depth+1)
			pending = append(pending, p)
		case "if":
			if n := len(pending); n >= 1 {
				ops = append(ops, psOp{op: "if", then: pending[n-1]})
				pending = pending[:n-1]
			}
		case "ifelse":
			if n := len(pending); n >= 2 {
				ops = append(ops, psOp{op: "ifelse", then: pending[n-2], els: pending[n-1]})
				pending = pending[:n-2]
			}
		default:
			if v, err := strconv.ParseFloat(t, 64); err == nil {
				ops = append(ops, psOp{num: v, isN: true})
			} else {
				ops = append(ops, psOp{op: t})
			}
		}
	}
	return ops, i
}

// runPS runs prog with in on the stack and returns the stack.
func runPS(prog []psOp, in []float64) []float64 {
	st := append(make([]float64, 0, 32), in...)
	steps := 0
	psExec(prog, &st, &steps, 0)
	return st
}

func psExec(prog []psOp, stp *[]float64, steps *int, depth int) {
	if depth > 32 {
		return
	}
	pop := func() float64 {
		st := *stp
		if len(st) == 0 {
			return 0
		}
		v := st[len(st)-1]
		*stp = st[:len(st)-1]
		return v
	}
	push := func(v float64) {
		if len(*stp) < 1000 {
			*stp = append(*stp, v)
		}
	}
	b := func(v bool) float64 {
		if v {
			return 1
		}
		return 0
	}
	for _, o := range prog {
		if *steps++; *steps > 100000 {
			return
		}
		if o.isN {
			push(o.num)
			continue
		}
		switch o.op {
		case "add":
			y, x := pop(), pop()
			push(x + y)
		case "sub":
			y, x := pop(), pop()
			push(x - y)
		case "mul":
			y, x := pop(), pop()
			push(x * y)
		case "div":
			y, x := pop(), pop()
			if y != 0 {
				push(x / y)
			} else {
				push(0)
			}
		case "idiv":
			y, x := pop(), pop()
			if int64(y) != 0 {
				push(float64(int64(x) / int64(y)))
			} else {
				push(0)
			}
		case "mod":
			y, x := pop(), pop()
			if int64(y) != 0 {
				push(float64(int64(x) % int64(y)))
			} else {
				push(0)
			}
		case "neg":
			push(-pop())
		case "abs":
			push(math.Abs(pop()))
		case "ceiling":
			push(math.Ceil(pop()))
		case "floor":
			push(math.Floor(pop()))
		case "round":
			push(math.Floor(pop() + 0.5))
		case "truncate", "cvi":
			push(math.Trunc(pop()))
		case "cvr":
		case "sqrt":
			push(math.Sqrt(math.Max(0, pop())))
		case "sin":
			push(math.Sin(pop() * math.Pi / 180))
		case "cos":
			push(math.Cos(pop() * math.Pi / 180))
		case "atan":
			den, num := pop(), pop()
			a := math.Atan2(num, den) * 180 / math.Pi
			if a < 0 {
				a += 360
			}
			push(a)
		case "exp":
			e, base := pop(), pop()
			push(math.Pow(base, e))
		case "ln":
			push(math.Log(math.Max(1e-300, pop())))
		case "log":
			push(math.Log10(math.Max(1e-300, pop())))
		case "eq":
			y, x := pop(), pop()
			push(b(x == y))
		case "ne":
			y, x := pop(), pop()
			push(b(x != y))
		case "gt":
			y, x := pop(), pop()
			push(b(x > y))
		case "ge":
			y, x := pop(), pop()
			push(b(x >= y))
		case "lt":
			y, x := pop(), pop()
			push(b(x < y))
		case "le":
			y, x := pop(), pop()
			push(b(x <= y))
		case "and":
			y, x := pop(), pop()
			push(float64(int64(x) & int64(y)))
		case "or":
			y, x := pop(), pop()
			push(float64(int64(x) | int64(y)))
		case "xor":
			y, x := pop(), pop()
			push(float64(int64(x) ^ int64(y)))
		case "not":
			x := pop()
			if x == 0 || x == 1 {
				push(1 - x)
			} else {
				push(float64(^int64(x)))
			}
		case "bitshift":
			s, x := pop(), pop()
			if s >= 0 {
				push(float64(int64(x) << uint(min(s, 62))))
			} else {
				push(float64(int64(x) >> uint(min(-s, 62))))
			}
		case "true":
			push(1)
		case "false":
			push(0)
		case "pop":
			pop()
		case "dup":
			v := pop()
			push(v)
			push(v)
		case "exch":
			y, x := pop(), pop()
			push(y)
			push(x)
		case "copy":
			n := int(pop())
			st := *stp
			if n > 0 && n <= len(st) {
				*stp = append(st, st[len(st)-n:]...)
			}
		case "index":
			n := int(pop())
			st := *stp
			if n >= 0 && n < len(st) {
				push(st[len(st)-1-n])
			} else {
				push(0)
			}
		case "roll":
			j, n := int(pop()), int(pop())
			st := *stp
			if n > 0 && n <= len(st) {
				seg := st[len(st)-n:]
				j = ((j % n) + n) % n
				tmp := append([]float64(nil), seg...)
				for i := range seg {
					seg[(i+j)%n] = tmp[i]
				}
			}
		case "if":
			if pop() != 0 {
				psExec(o.then, stp, steps, depth+1)
			}
		case "ifelse":
			if pop() != 0 {
				psExec(o.then, stp, steps, depth+1)
			} else {
				psExec(o.els, stp, steps, depth+1)
			}
		}
	}
}
