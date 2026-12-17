package sarekpdf

import (
	"testing"
	"unicode"
)

// TestShapingFastPathIsSafe checks every character of every script that
// needs shaping: none may fall in the ranges needsShaping skips.
func TestShapingFastPathIsSafe(t *testing.T) {
	for _, s := range shapingScripts {
		for r := rune(0); r <= unicode.MaxRune; r++ {
			if unicode.Is(s.table, r) && needsShaping(r) == "" {
				t.Errorf("%s character %U is not recognised", s.name, r)
				break
			}
		}
	}
}
