package bidi

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"testing"
)

// runConformance checks the algorithm against the cases of
// BidiCharacterTest.txt (Unicode Character Database). Each line holds
// code points; the paragraph direction (0 LTR, 1 RTL, 2 auto); the
// resolved paragraph level; the resolved levels, x for characters removed
// by X9; and the visual order of the remaining characters.
func runConformance(t *testing.T, path string) {
	f, err := os.Open(path)
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	cases, failed := 0, 0
	for line := 0; sc.Scan(); line++ {
		s := sc.Text()
		if s == "" || s[0] == '#' {
			continue
		}
		fl := strings.Split(s, ";")
		var text []rune
		for _, h := range strings.Fields(fl[0]) {
			v, _ := strconv.ParseUint(h, 16, 32)
			text = append(text, rune(v))
		}
		dir := []Direction{LTR, RTL, Auto}[fl[1][0]-'0']
		cases++
		p := Resolve(text, dir)
		levels := p.LineLevels()
		ok := strconv.Itoa(int(p.Level)) == strings.TrimSpace(fl[2])
		for i, want := range strings.Fields(fl[3]) {
			if want == "x" {
				continue
			}
			if strconv.Itoa(int(levels[i])) != want {
				ok = false
			}
		}
		var order []string
		for _, i := range p.VisualOrder() {
			order = append(order, strconv.Itoa(i))
		}
		if strings.Join(order, " ") != strings.Join(strings.Fields(fl[4]), " ") {
			ok = false
		}
		if !ok {
			if failed++; failed <= 10 {
				t.Errorf("line %d: %s\n  got level %d, levels %v, order %v", line+1, s, p.Level, levels, order)
			}
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d cases failed", failed, cases)
	}
	t.Logf("%d conformance cases", cases)
}

func TestConformanceFull(t *testing.T) {
	path := os.Getenv("BIDI_CHARACTER_TEST")
	if path == "" {
		t.Skip("set BIDI_CHARACTER_TEST to the full BidiCharacterTest.txt")
	}
	runConformance(t, path)
}

// TestPlainRanges checks that no character in the ranges PlainLTR
// accepts can raise a level: none is R, AL, AN or a directional control.
func TestPlainRanges(t *testing.T) {
	for r := rune(0); r <= 0x10FFFF; r++ {
		if !plainRange(r) {
			continue
		}
		switch c := ClassOf(r); c {
		case R, AL, AN, LRE, LRO, RLE, RLO, PDF, LRI, RLI, FSI, PDI:
			t.Fatalf("%U has class %d inside the plain ranges", r, c)
		}
	}
}

func TestConformanceSample(t *testing.T) {
	runConformance(t, "testdata/BidiCharacterTest-sample.txt")
}

// FuzzResolve checks that any text resolves without panicking and that
// the visual order is a permutation of the characters X9 keeps.
func FuzzResolve(f *testing.F) {
	f.Add("abc \u05D0\u05D1\u05D2 (123) \u2067x\u2069", uint8(2))
	f.Add("\u202B\u202Aa\u202C\u202C\u2066\u2069\u2068", uint8(0))
	f.Fuzz(func(t *testing.T, s string, d uint8) {
		text := []rune(s)
		p := Resolve(text, Direction(d%3))
		seen := make([]bool, len(text))
		for _, i := range p.VisualOrder() {
			if i < 0 || i >= len(text) || seen[i] || p.removed[i] {
				t.Fatalf("bad visual order for %q", s)
			}
			seen[i] = true
		}
		for i := range text {
			if !seen[i] && !p.removed[i] {
				t.Fatalf("character %d missing from the visual order of %q", i, s)
			}
			if p.Levels[i] > MaxDepth+1 {
				t.Fatalf("level %d", p.Levels[i])
			}
		}
	})
}
