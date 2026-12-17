// Package bidi implements the Unicode Bidirectional Algorithm
// (UAX #9) for one paragraph laid out on one line: it resolves the
// embedding level of every character and returns the visual order in
// which to draw them. The rule names in the comments (P2, X1, W1, N0, L2,
// ...) are those of UAX #9.
package bidi

import "sort"

// Class is a Bidi_Class value.
type Class uint8

const (
	L Class = iota
	R
	AL
	EN
	ES
	ET
	AN
	CS
	NSM
	BN
	B
	S
	WS
	ON
	LRE
	LRO
	RLE
	RLO
	PDF
	LRI
	RLI
	FSI
	PDI
)

type classRange struct {
	lo, hi rune
	class  Class
}

type bracket struct {
	pair rune
	open bool
}

// ClassOf returns the Bidi_Class of r.
func ClassOf(r rune) Class {
	i := sort.Search(len(classRanges), func(i int) bool { return classRanges[i].hi >= r })
	if i < len(classRanges) && classRanges[i].lo <= r {
		return classRanges[i].class
	}
	return L
}

// Mirror returns the Bidi_Mirroring_Glyph of r, if it has one.
func Mirror(r rune) (rune, bool) {
	m, ok := mirrors[r]
	return m, ok
}

// Direction is the base direction of a paragraph.
type Direction uint8

const (
	Auto Direction = iota // from the first strong character (P2, P3)
	LTR
	RTL
)

// MaxDepth is the deepest embedding level (BD2).
const MaxDepth = 125

// Paragraph is a resolved paragraph.
type Paragraph struct {
	text    []rune
	initial []Class // Bidi_Class of each character
	types   []Class // resolved types
	Levels  []uint8 // resolved embedding level of each character
	Level   uint8   // paragraph embedding level
	removed []bool  // removed by X9 (embedding controls, BN)
}

func isIsolateInit(c Class) bool { return c == LRI || c == RLI || c == FSI }
func removedByX9(c Class) bool {
	return c == RLE || c == LRE || c == RLO || c == LRO || c == PDF || c == BN
}

// Resolve resolves the levels of text, one paragraph, with base
// direction dir. A paragraph separator (class B) ends the paragraph only
// at the end of text; inside, it is treated as specified for the end of a
// line (L1).
func Resolve(text []rune, dir Direction) *Paragraph {
	n := len(text)
	p := &Paragraph{text: text, initial: make([]Class, n), types: make([]Class, n),
		Levels: make([]uint8, n), removed: make([]bool, n)}
	for i, r := range text {
		p.initial[i] = ClassOf(r)
	}
	copy(p.types, p.initial)
	matchingPDI, matchingInit := p.matchIsolates()

	switch dir {
	case LTR:
		p.Level = 0
	case RTL:
		p.Level = 1
	default:
		p.Level = p.firstStrong(0, n, matchingPDI) // P2, P3
	}
	p.explicit(matchingPDI)
	for _, seq := range p.isolatingRunSequences(matchingPDI, matchingInit) {
		seq.resolveWeak()
		seq.resolveBrackets()
		seq.resolveNeutral()
		seq.resolveImplicit()
	}
	return p
}

// matchIsolates pairs isolate initiators with their PDI (BD9).
// The maps stay nil, and cost nothing, for text without isolates.
func (p *Paragraph) matchIsolates() (pdi, init map[int]int) {
	var stack []int
	for i, c := range p.initial {
		switch {
		case isIsolateInit(c):
			stack = append(stack, i)
		case c == PDI && len(stack) > 0:
			if pdi == nil {
				pdi, init = map[int]int{}, map[int]int{}
			}
			pdi[stack[len(stack)-1]] = i
			init[i] = stack[len(stack)-1]
			stack = stack[:len(stack)-1]
		case c == B:
			stack = stack[:0]
		}
	}
	return pdi, init
}

// firstStrong returns 1 when the first strong character in [from, to),
// skipping isolates, is R or AL, and 0 otherwise (P2, P3).
func (p *Paragraph) firstStrong(from, to int, matchingPDI map[int]int) uint8 {
	for i := from; i < to; i++ {
		switch c := p.initial[i]; {
		case c == L:
			return 0
		case c == R || c == AL:
			return 1
		case isIsolateInit(c):
			end, ok := matchingPDI[i]
			if !ok {
				return 0
			}
			i = end
		}
	}
	return 0
}

type status struct {
	level    uint8
	override Class // ON means no override
	isolate  bool
}

// explicit applies X1 to X9.
func (p *Paragraph) explicit(matchingPDI map[int]int) {
	stack := make([]status, 1, MaxDepth+2)
	stack[0] = status{level: p.Level, override: ON}
	overflowIsolates, overflowEmbeddings, validIsolates := 0, 0, 0
	next := func(odd bool) uint8 {
		l := stack[len(stack)-1].level + 1
		if (l%2 == 1) != odd {
			l++
		}
		return l
	}
	for i, c := range p.initial {
		top := stack[len(stack)-1]
		switch c {
		case RLE, LRE, RLO, LRO: // X2-X5
			p.Levels[i] = top.level
			l := next(c == RLE || c == RLO)
			if l <= MaxDepth && overflowIsolates == 0 && overflowEmbeddings == 0 {
				st := status{level: l, override: ON}
				if c == RLO {
					st.override = R
				} else if c == LRO {
					st.override = L
				}
				stack = append(stack, st)
			} else if overflowIsolates == 0 {
				overflowEmbeddings++
			}
		case RLI, LRI, FSI: // X5a-X5c
			p.Levels[i] = top.level
			if top.override != ON {
				p.types[i] = top.override
			}
			rtl := c == RLI
			if c == FSI {
				end, ok := matchingPDI[i]
				if !ok {
					end = len(p.initial)
				}
				rtl = p.firstStrong(i+1, end, matchingPDI) == 1
			}
			l := next(rtl)
			if l <= MaxDepth && overflowIsolates == 0 && overflowEmbeddings == 0 {
				validIsolates++
				stack = append(stack, status{level: l, override: ON, isolate: true})
			} else {
				overflowIsolates++
			}
		case PDI: // X6a
			if overflowIsolates > 0 {
				overflowIsolates--
			} else if validIsolates > 0 {
				overflowEmbeddings = 0
				for !stack[len(stack)-1].isolate {
					stack = stack[:len(stack)-1]
				}
				stack = stack[:len(stack)-1]
				validIsolates--
			}
			top = stack[len(stack)-1]
			p.Levels[i] = top.level
			if top.override != ON {
				p.types[i] = top.override
			}
		case PDF: // X7
			p.Levels[i] = top.level
			if overflowIsolates > 0 {
			} else if overflowEmbeddings > 0 {
				overflowEmbeddings--
			} else if !top.isolate && len(stack) >= 2 {
				stack = stack[:len(stack)-1]
			}
		case B: // X8
			p.Levels[i] = p.Level
		case BN:
			p.Levels[i] = top.level
		default: // X6
			p.Levels[i] = top.level
			if top.override != ON {
				p.types[i] = top.override
			}
		}
		p.removed[i] = removedByX9(c) // X9
	}
}

// sequence is an isolating run sequence (BD13): the indices of its
// characters, in order, and its boundary types.
type sequence struct {
	p        *Paragraph
	idx      []int
	level    uint8
	sos, eos Class
}

func (s *sequence) t(k int) Class      { return s.p.types[s.idx[k]] }
func (s *sequence) set(k int, c Class) { s.p.types[s.idx[k]] = c }
func dirOf(level uint8) Class {
	if level%2 == 1 {
		return R
	}
	return L
}

// isolatingRunSequences applies X10.
func (p *Paragraph) isolatingRunSequences(matchingPDI, matchingInit map[int]int) []*sequence {
	// Level runs of the characters that remain after X9.
	var runs [][]int
	var cur []int
	for i := range p.text {
		if p.removed[i] {
			continue
		}
		if len(cur) > 0 && p.Levels[cur[0]] != p.Levels[i] {
			runs = append(runs, cur)
			cur = nil
		}
		cur = append(cur, i)
	}
	if len(cur) > 0 {
		runs = append(runs, cur)
	}
	var runStarting map[int]int
	if len(matchingPDI) > 0 {
		runStarting = make(map[int]int, len(runs))
		for k, r := range runs {
			runStarting[r[0]] = k
		}
	}
	var seqs []*sequence
	for _, r := range runs {
		if _, isPDI := matchingInit[r[0]]; isPDI && p.initial[r[0]] == PDI {
			continue // continues the sequence of its isolate initiator
		}
		idx := append([]int(nil), r...)
		for {
			last := idx[len(idx)-1]
			end, ok := matchingPDI[last]
			if !ok || !isIsolateInit(p.initial[last]) {
				break
			}
			k, ok := runStarting[end]
			if !ok {
				break
			}
			idx = append(idx, runs[k]...)
		}
		seqs = append(seqs, p.newSequence(idx, matchingPDI))
	}
	return seqs
}

func (p *Paragraph) newSequence(idx []int, matchingPDI map[int]int) *sequence {
	level := p.Levels[idx[0]]
	prev := p.Level
	for i := idx[0] - 1; i >= 0; i-- {
		if !p.removed[i] {
			prev = p.Levels[i]
			break
		}
	}
	next := p.Level
	last := idx[len(idx)-1]
	if _, ok := matchingPDI[last]; !(isIsolateInit(p.initial[last]) && !ok) && !isIsolateInit(p.initial[last]) {
		for i := last + 1; i < len(p.text); i++ {
			if !p.removed[i] {
				next = p.Levels[i]
				break
			}
		}
	}
	return &sequence{p: p, idx: idx, level: level, sos: dirOf(max(prev, level)), eos: dirOf(max(next, level))}
}

// resolveWeak applies W1 to W7.
func (s *sequence) resolveWeak() {
	n := len(s.idx)
	// W1
	for k := 0; k < n; k++ {
		if s.t(k) == NSM {
			switch {
			case k == 0:
				s.set(k, s.sos)
			case isIsolateInit(s.t(k-1)) || s.t(k-1) == PDI:
				s.set(k, ON)
			default:
				s.set(k, s.t(k-1))
			}
		}
	}
	// W2, W3
	last := s.sos
	for k := 0; k < n; k++ {
		switch c := s.t(k); c {
		case L, R, AL:
			last = c
		case EN:
			if last == AL {
				s.set(k, AN)
			}
		}
	}
	for k := 0; k < n; k++ {
		if s.t(k) == AL {
			s.set(k, R)
		}
	}
	// W4
	for k := 1; k+1 < n; k++ {
		c, a, b := s.t(k), s.t(k-1), s.t(k+1)
		if c == ES && a == EN && b == EN {
			s.set(k, EN)
		} else if c == CS && a == b && (a == EN || a == AN) {
			s.set(k, a)
		}
	}
	// W5
	for k := 0; k < n; k++ {
		if s.t(k) != ET {
			continue
		}
		end := k
		for end < n && s.t(end) == ET {
			end++
		}
		if (k > 0 && s.t(k-1) == EN) || (end < n && s.t(end) == EN) {
			for j := k; j < end; j++ {
				s.set(j, EN)
			}
		}
		k = end
	}
	// W6
	for k := 0; k < n; k++ {
		if c := s.t(k); c == ES || c == ET || c == CS {
			s.set(k, ON)
		}
	}
	// W7
	last = s.sos
	for k := 0; k < n; k++ {
		switch c := s.t(k); c {
		case L, R:
			last = c
		case EN:
			if last == L {
				s.set(k, L)
			}
		}
	}
}

// strong returns the direction a type counts as in N0 and N1: EN and AN
// count as R; other types are not strong (ON).
func strong(c Class) Class {
	switch c {
	case L:
		return L
	case R, AL, EN, AN:
		return R
	}
	return ON
}

// resolveBrackets applies N0 using the paired brackets of BD16.
func (s *sequence) resolveBrackets() {
	type pair struct{ open, close int }
	var pairs []pair
	type opener struct {
		k    int
		want rune // the closing bracket that matches
	}
	var stack []opener
	canonical := func(r rune) rune { // the bracket pairs that are canonically equivalent
		switch r {
		case 0x2329:
			return 0x3008
		case 0x232A:
			return 0x3009
		}
		return r
	}
outer:
	for k := range s.idx {
		if s.t(k) != ON {
			continue
		}
		r := s.p.text[s.idx[k]]
		b, ok := brackets[r]
		if !ok {
			continue
		}
		if b.open {
			if len(stack) == 63 {
				break outer // BD16: stop processing on overflow
			}
			stack = append(stack, opener{k, canonical(b.pair)})
			continue
		}
		for j := len(stack) - 1; j >= 0; j-- {
			if stack[j].want == canonical(r) {
				pairs = append(pairs, pair{stack[j].k, k})
				stack = stack[:j]
				break
			}
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].open < pairs[j].open })

	e := dirOf(s.level)
	for _, pr := range pairs {
		found := ON
		for k := pr.open + 1; k < pr.close; k++ {
			if d := strong(s.t(k)); d == e {
				found = e
				break
			} else if d != ON {
				found = d
			}
		}
		if found == ON {
			continue // no strong type inside: leave the brackets to N1, N2
		}
		dir := e
		if found != e {
			// Opposite direction inside: use the context before the
			// opening bracket.
			ctx := s.sos
			for k := pr.open - 1; k >= 0; k-- {
				if d := strong(s.t(k)); d != ON {
					ctx = d
					break
				}
			}
			if ctx == found {
				dir = found
			}
		}
		for _, k := range []int{pr.open, pr.close} {
			s.set(k, dir)
			// Marks that followed the bracket take its new direction.
			for j := k + 1; j < len(s.idx) && s.p.initial[s.idx[j]] == NSM; j++ {
				s.set(j, dir)
			}
		}
	}
}

func isNI(c Class) bool {
	return c == B || c == S || c == WS || c == ON || c == LRI || c == RLI || c == FSI || c == PDI
}

// resolveNeutral applies N1 and N2.
func (s *sequence) resolveNeutral() {
	n := len(s.idx)
	e := dirOf(s.level)
	for k := 0; k < n; k++ {
		if !isNI(s.t(k)) {
			continue
		}
		end := k
		for end < n && isNI(s.t(end)) {
			end++
		}
		before, after := s.sos, s.eos
		if k > 0 {
			before = strong(s.t(k - 1))
		}
		if end < n {
			after = strong(s.t(end))
		}
		dir := e
		if before == after && before != ON {
			dir = before
		}
		for j := k; j < end; j++ {
			s.set(j, dir)
		}
		k = end
	}
}

// resolveImplicit applies I1 and I2.
func (s *sequence) resolveImplicit() {
	for _, i := range s.idx {
		c, l := s.p.types[i], s.p.Levels[i]
		if l%2 == 0 {
			switch c {
			case R:
				s.p.Levels[i] = l + 1
			case AN, EN:
				s.p.Levels[i] = l + 2
			}
		} else if c == L || c == EN || c == AN {
			s.p.Levels[i] = l + 1
		}
	}
}

// LineLevels returns the levels for drawing the paragraph as one line:
// separators, and whitespace and isolate controls before them or at the
// end of the line, take the paragraph level (L1). Characters removed by
// X9 have no appearance; their levels only matter inside such runs.
func (p *Paragraph) LineLevels() []uint8 {
	out := append([]uint8(nil), p.Levels...)
	trailing := true
	for i := len(out) - 1; i >= 0; i-- {
		c := p.initial[i]
		switch {
		case c == S || c == B:
			out[i] = p.Level
			trailing = true
		case trailing && (c == WS || isIsolateInit(c) || c == PDI || removedByX9(c)):
			out[i] = p.Level
		default:
			trailing = false
		}
	}
	return out
}

// VisualOrder returns the indices of the characters to draw, from left
// to right (L2). Characters removed by X9 are left out, since they have
// no appearance.
func (p *Paragraph) VisualOrder() []int {
	levels := p.LineLevels()
	order := make([]int, 0, len(levels))
	for i := range levels {
		if !p.removed[i] {
			order = append(order, i)
		}
	}
	var hi, lowOdd uint8 = 0, MaxDepth + 2
	for _, i := range order {
		l := levels[i]
		hi = max(hi, l)
		if l%2 == 1 {
			lowOdd = min(lowOdd, l)
		}
	}
	for l := hi; l >= lowOdd && l > 0; l-- {
		for k := 0; k < len(order); {
			if levels[order[k]] < l {
				k++
				continue
			}
			end := k
			for end < len(order) && levels[order[end]] >= l {
				end++
			}
			for a, b := k, end-1; a < b; a, b = a+1, b-1 {
				order[a], order[b] = order[b], order[a]
			}
			k = end
		}
	}
	return order
}

// PlainLTR reports whether text in a paragraph that is not forced right
// to left is laid out as written: every character is in a range without
// right-to-left letters, Arabic digits or directional controls (Latin,
// Greek, Cyrillic, Armenian; the symbol, CJK and Hangul blocks). The
// paragraph level is then 0 and every character stays at level 0, so the
// algorithm need not run.
func PlainLTR(text []rune, dir Direction) bool {
	if dir == RTL {
		return false
	}
	for _, r := range text {
		if !plainRange(r) {
			return false
		}
	}
	return true
}

func plainRange(r rune) bool {
	return r < 0x0590 || (r >= 0x2E80 && r < 0xA000) || (r >= 0xAC00 && r < 0xD7A4)
}

// PlainRune reports whether r is in a range PlainLTR accepts.
func PlainRune(r rune) bool { return plainRange(r) }
