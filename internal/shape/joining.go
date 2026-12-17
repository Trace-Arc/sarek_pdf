// Package shape holds the script-specific rules of text shaping:
// Arabic cursive joining (The Unicode Standard, §9.2) and the Arabic
// presentation forms used when a font has no substitution rules for
// joining.
package shape

import "sort"

// JoiningType is a Unicode Joining_Type value.
type JoiningType uint8

const (
	jU JoiningType = iota // non-joining
	jR                    // right-joining: joins to the character before it
	jL                    // left-joining: joins to the character after it
	jD                    // dual-joining
	jC                    // join-causing (tatweel, zero width joiner)
	jT                    // transparent (marks): skipped when joining
)

type joinRange struct {
	lo, hi rune
	t      JoiningType
}

func joiningType(r rune) JoiningType {
	i := sort.Search(len(joinRanges), func(i int) bool { return joinRanges[i].hi >= r })
	if i < len(joinRanges) && joinRanges[i].lo <= r {
		return joinRanges[i].t
	}
	return jU
}

// Form is the contextual form of a joining character.
type Form uint8

const (
	None Form = iota // the character does not take forms
	Isol             // joins neither side
	Fina             // joins the character before it only
	Init             // joins the character after it only
	Medi             // joins both sides
)

// Forms returns the form of every character of text, in logical order
// (§9.2, rules R1 to R7): a character joins the one before it when it is
// right- or dual-joining and the nearest non-transparent character before
// it is dual- or left-joining or join-causing; symmetrically for the one
// after it. Characters that are not right-, left- or dual-joining get
// None.
func Forms(text []rune) []Form {
	return AppendForms(nil, text)
}

// AppendForms appends the forms of text to forms, as Forms gives them.
// Text without joining characters costs no allocation beyond forms.
func AppendForms(forms []Form, text []rune) []Form {
	any := false
	for _, r := range text {
		forms = append(forms, None)
		if t := joiningType(r); t == jR || t == jD || t == jL {
			any = true
		}
	}
	if !any {
		return forms
	}
	all := forms
	forms = forms[len(forms)-len(text):] // the new part, written below
	types := make([]JoiningType, len(text))
	for i, r := range text {
		types[i] = joiningType(r)
	}
	neighbour := func(i, step int) JoiningType {
		for j := i + step; j >= 0 && j < len(text); j += step {
			if types[j] != jT {
				return types[j]
			}
		}
		return jU
	}
	for i, t := range types {
		if t != jR && t != jD && t != jL {
			continue
		}
		before, after := neighbour(i, -1), neighbour(i, 1)
		joinsBefore := (t == jR || t == jD) && (before == jD || before == jL || before == jC)
		joinsAfter := (t == jL || t == jD) && (after == jD || after == jR || after == jC)
		switch {
		case joinsBefore && joinsAfter:
			forms[i] = Medi
		case joinsBefore:
			forms[i] = Fina
		case joinsAfter:
			forms[i] = Init
		default:
			forms[i] = Isol
		}
	}
	return all
}

// Presentation returns the presentation form of r in form f, if Unicode
// encodes one.
func Presentation(r rune, f Form) (rune, bool) {
	if f == None {
		return 0, false
	}
	p, ok := presentation[r]
	if !ok {
		return 0, false
	}
	v := p[[...]int{Isol: 0, Fina: 1, Init: 2, Medi: 3}[f]]
	return v, v != 0
}

// LamAlef returns the presentation form of the ligature of lam followed
// by alef, when the lam takes form lamForm (isolated or initial gives
// the isolated ligature; final or medial, the final one).
func LamAlef(alef rune, lamForm Form) (rune, bool) {
	p, ok := lamAlef[alef]
	if !ok {
		return 0, false
	}
	if lamForm == Fina || lamForm == Medi {
		return p[1], p[1] != 0
	}
	return p[0], p[0] != 0
}

// Joins reports whether r takes contextual forms (it is right-, left- or
// dual-joining).
func Joins(r rune) bool {
	t := joiningType(r)
	return t == jR || t == jL || t == jD
}
