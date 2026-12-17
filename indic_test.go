package sarekpdf

import (
	"context"
	"reflect"
	"strings"
	"testing"

	tf "github.com/Trace-Arc/sarek_pdf/internal/testfont"
)

func TestIndicShaping(t *testing.T) {
	f := loadTestFont(t, tf.IndicFont())
	for _, tc := range []struct {
		text string
		want []uint16
	}{
		{"कि", []uint16{tf.GII, tf.GIKa}},                 // the vowel sign goes before its consonant
		{"क्त", []uint16{tf.GIKaHalf, tf.GITa}},           // half form before the base
		{"क्र", []uint16{tf.GIKa, tf.GIRakaar}},           // Ra below the base
		{"र्क", []uint16{tf.GIKa, tf.GIReph}},             // reph after the base
		{"र्कि", []uint16{tf.GII, tf.GIKa, tf.GIReph}},    // both
		{"क्‌त", []uint16{tf.GIKa, tf.GIVirama, tf.GITa}}, // ZWNJ: no half form
		{"क्ति", []uint16{tf.GII, tf.GIKaHalf, tf.GITa}},  // the sign goes before the conjunct
		{"ि", []uint16{tf.GII, tf.GIDot}},                 // a sign with no consonant: on a dotted circle
		{"कका", []uint16{tf.GIKa, tf.GIKa, tf.GIAa}},      // two syllables
	} {
		ids, _, _ := drawn(t, tc.text, f)
		if !reflect.DeepEqual(ids, tc.want) {
			t.Errorf("%q: glyphs %v, want %v", tc.text, ids, tc.want)
		}
	}
}

// TestIndicRoundTrip: reordered syllables extract in reading order, and
// readers are given each one's text in an ActualText span.
func TestIndicRoundTrip(t *testing.T) {
	f := loadTestFont(t, tf.IndicFont())
	text := "कि र्कि क्ति कका किका"
	out := drawDoc(t, func(c *Canvas) {
		c.SetFont(14, f)
		c.FillText(40, 50, text)
	})
	got, _ := out.Text(context.Background())
	if strings.TrimSpace(got) != text {
		t.Fatalf("extracted %q, want %q", got, text)
	}
	c := NewCanvas()
	c.SetFont(14, f)
	c.FillText(0, 20, "र्कि")
	if ops := string(c.ops); !strings.Contains(ops, "/Span <</ActualText <FEFF0930094D0915093F>>> BDC") ||
		!strings.Contains(ops, "EMC") {
		t.Fatalf("no ActualText span for a reordered syllable:\n%s", ops)
	}
}

func TestThaiSaraAm(t *testing.T) {
	f := loadTestFont(t, tf.ThaiFont())
	// SARA AM is drawn as the ring and AA; the ring goes before the tone
	// mark so the tone stacks on it.
	ids, texts, _ := drawn(t, "ก่ำ", f)
	if !reflect.DeepEqual(ids, []uint16{tf.GTKo, tf.GTRing, tf.GTTone, tf.GTAa}) {
		t.Fatalf("glyphs %v", ids)
	}
	if strings.Join(texts, "") != "ก่ำ" {
		t.Fatalf("texts %q", texts)
	}
	out := drawDoc(t, func(c *Canvas) {
		c.SetFont(14, f)
		c.FillText(40, 50, "ก่ำ")
	})
	if got, _ := out.Text(context.Background()); strings.TrimSpace(got) != "ก่ำ" {
		t.Fatalf("extracted %q", got)
	}
}

// FuzzIndicShaping shapes random sequences of Devanagari and Thai
// letters, signs and joiners: shaping never fails on them, and the
// glyphs' texts, in the order they are written, spell the input (joiners
// aside, which are not drawn).
func FuzzIndicShaping(f *testing.F) {
	pool := []rune("कतर्िा\u25CC\u200C\u200D गकขก่ำาุ")
	fonts := []*Font{loadTestFont(f, tf.IndicFont()), loadTestFont(f, tf.ThaiFont())}
	f.Add([]byte{0, 3, 1, 4, 2, 3, 0})
	f.Add([]byte{4, 4, 3, 3, 7, 8, 0, 3, 8})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 64 {
			b = b[:64]
		}
		var in []rune
		for _, c := range b {
			r := pool[int(c)%len(pool)]
			if r == 'ग' || r == 'ข' || r == 0x0E38 { // characters no test font has
				continue
			}
			in = append(in, r)
		}
		text := string(in)
		runs, err := layoutText(text, fonts, TextLTR)
		if err != nil {
			if strings.TrimSpace(text) == "" {
				return
			}
			t.Fatalf("%q: %v", text, err)
		}
		var got strings.Builder
		for _, r := range runs {
			for _, s := range r.texts {
				got.WriteString(s)
			}
		}
		strip := func(s string) string {
			return strings.NewReplacer("\u200C", "", "\u200D", "", "\u25CC", "").Replace(s)
		}
		if strip(got.String()) != strip(text) {
			t.Fatalf("%q: glyph texts spell %q", text, got.String())
		}
	})
}
