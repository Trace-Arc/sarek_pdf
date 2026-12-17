package shape

import "sort"

// IndicCategory is a character's Indic_Syllabic_Category (Unicode
// IndicSyllabicCategory.txt): its role in a syllable.
type IndicCategory uint8

// IndicPosition is a character's Indic_Positional_Category: where a
// dependent sign is drawn relative to its base.
type IndicPosition uint8

type indicRange struct {
	lo, hi rune
	cat    IndicCategory
	pos    IndicPosition
}

// Indic returns the syllabic and positional categories of r.
func Indic(r rune) (IndicCategory, IndicPosition) {
	i := sort.Search(len(indicRanges), func(i int) bool { return indicRanges[i].hi >= r })
	if i < len(indicRanges) && indicRanges[i].lo <= r {
		return indicRanges[i].cat, indicRanges[i].pos
	}
	return iscOther, ipcNA
}

// SplitVowel returns the parts of a vowel sign written in parts (as
// Unicode decomposes it), or nil.
func SplitVowel(r rune) []rune { return splitVowels[r] }

// IsConsonant reports a consonant that can head a syllable.
func IsConsonant(c IndicCategory) bool {
	return c == iscConsonant || c == iscConsonantWithStacker
}

// IsDeadConsonant reports a consonant written without its vowel that
// forms a syllable of its own (a chillu, khanda ta).
func IsDeadConsonant(c IndicCategory) bool { return c == iscConsonantDead }

// IsVowelIndependent reports an independent vowel letter.
func IsVowelIndependent(c IndicCategory) bool { return c == iscVowelIndependent }

// IsVowelSign reports a dependent vowel sign (matra).
func IsVowelSign(c IndicCategory) bool { return c == iscVowelDependent }

// IsVirama reports a virama, which kills a consonant's inherent vowel.
func IsVirama(c IndicCategory) bool { return c == iscVirama || c == iscPureKiller }

// IsNukta reports a nukta.
func IsNukta(c IndicCategory) bool { return c == iscNukta }

// IsSyllableModifier reports signs that end a syllable: bindus,
// visargas and the like.
func IsSyllableModifier(c IndicCategory) bool {
	return c == iscBindu || c == iscVisarga || c == iscSyllableModifier || c == iscGeminationMark ||
		c == iscModifyingLetter
}

// IsCantillation reports a Vedic cantillation mark.
func IsCantillation(c IndicCategory) bool { return c == iscCantillationMark || c == iscToneMark }

// IsPlaceholder reports a character that stands in for a consonant.
func IsPlaceholder(c IndicCategory) bool { return c == iscConsonantPlaceholder }

// IsLeft, IsTop and IsBottom report where a sign is drawn: before its
// base, above or below it. Signs on more than one side are written in
// parts (SplitVowel) or count as drawn after the base.
func IsLeft(p IndicPosition) bool   { return p == ipcLeft }
func IsTop(p IndicPosition) bool    { return p == ipcTop }
func IsBottom(p IndicPosition) bool { return p == ipcBottom }

// IsPrecedingRepha reports a reph encoded as a character of its own,
// written before the consonant it sits on (Malayalam dot reph).
func IsPrecedingRepha(c IndicCategory) bool { return c == iscConsonantPrecedingRepha }
