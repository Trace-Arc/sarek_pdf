package shape

import (
	"reflect"
	"testing"
)

func TestForms(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []Form
	}{
		// sin, lam, alef, mim: alef joins only to the lam before it, so
		// the mim after it stands alone.
		{"سلام", []Form{Init, Medi, Fina, Isol}},
		{"ب", []Form{Isol}},
		{"بب", []Form{Init, Fina}},
		{"ببب", []Form{Init, Medi, Fina}},
		// A mark between letters is transparent.
		{"بِب", []Form{Init, None, Fina}},
		// Zero width joiner and tatweel cause joining; ZWNJ prevents it.
		{"ب\u200D", []Form{Init, None}},
		{"ـبـ", []Form{None, Medi, None}},
		{"ب\u200Cب", []Form{Isol, None, Isol}},
		// Latin around Arabic does not join.
		{"aبb", []Form{None, Isol, None}},
		// Persian peh and gaf, Urdu yeh barree.
		{"پگے", []Form{Init, Medi, Fina}},
	} {
		if got := Forms([]rune(tc.text)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: %v, want %v", tc.text, got, tc.want)
		}
	}
	if got := Forms([]rune("\u200Dب")); !reflect.DeepEqual(got, []Form{None, Fina}) {
		t.Errorf("ZWJ before a letter: %v", got)
	}
	if got := Forms([]rune("Hello")); !reflect.DeepEqual(got, make([]Form, 5)) {
		t.Errorf("Latin: %v", got)
	}
}

func TestPresentationForms(t *testing.T) {
	for _, tc := range []struct {
		r    rune
		f    Form
		want rune
	}{
		{0x0628, Isol, 0xFE8F}, {0x0628, Fina, 0xFE90}, {0x0628, Init, 0xFE91}, {0x0628, Medi, 0xFE92},
		{0x0627, Fina, 0xFE8E},
	} {
		if got, ok := Presentation(tc.r, tc.f); !ok || got != tc.want {
			t.Errorf("%U form %d: %U %v, want %U", tc.r, tc.f, got, ok, tc.want)
		}
	}
	if _, ok := Presentation(0x0627, Init); ok {
		t.Error("alef has no initial form")
	}
	if got, ok := LamAlef(0x0627, Init); !ok || got != 0xFEFB {
		t.Errorf("lam-alef isolated: %U", got)
	}
	if got, ok := LamAlef(0x0627, Medi); !ok || got != 0xFEFC {
		t.Errorf("lam-alef final: %U", got)
	}
}
