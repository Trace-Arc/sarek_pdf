package typeset

import (
	"fmt"
	"unicode/utf8"
)

// FaceID identifies a Face in a Tree.
type FaceID uint16

// Metrics are a font's vertical metrics as fractions of the font size
// (1.0 = one em).
type Metrics struct {
	Ascent  float32 // above the baseline, positive
	Descent float32 // below the baseline, negative
	LineGap float32 // extra spacing for "normal" line height
	// Missing is the advance used for characters the font has no glyph for.
	Missing float32
}

// Face is the measuring side of a font: advance widths and vertical
// metrics. It is immutable after NewFace and safe for concurrent use.
type Face struct {
	name    string
	m       Metrics
	ascii   [128]float32 // direct lookup for the common case
	other   map[rune]float32
	missing float32
}

// NewFace builds a Face. advances maps characters to advance widths as
// fractions of the font size.
func NewFace(name string, m Metrics, advances map[rune]float32) (*Face, error) {
	ok := func(v float32, lo, hi float32) bool { return finite(v) && v >= lo && v <= hi }
	if !ok(m.Ascent, 0, 10) || !ok(m.Descent, -10, 0) || !ok(m.LineGap, 0, 10) || !ok(m.Missing, 0, 100) {
		return nil, fmt.Errorf("typeset: face %q: invalid metrics", name)
	}
	f := &Face{name: name, m: m, missing: m.Missing, other: make(map[rune]float32)}
	for i := range f.ascii {
		f.ascii[i] = m.Missing
	}
	for r, w := range advances {
		if !ok(w, 0, 100) || r < 0 || r > utf8.MaxRune {
			return nil, fmt.Errorf("typeset: face %q: invalid advance %v for %U", name, w, r)
		}
		if r < 128 {
			f.ascii[r] = w
		} else {
			f.other[r] = w
		}
	}
	return f, nil
}

// Name returns the face name given to NewFace.
func (f *Face) Name() string { return f.name }

// Metrics returns the face's vertical metrics.
func (f *Face) Metrics() Metrics { return f.m }

// Advance returns the advance width of r as a fraction of the font size.
func (f *Face) Advance(r rune) float32 {
	if r >= 0 && r < 128 {
		return f.ascii[r]
	}
	if r == zwsp {
		return 0
	}
	if w, ok := f.other[r]; ok {
		return w
	}
	return f.missing
}

// width returns the advance of UTF-8 text as a fraction of the font size.
func (f *Face) width(b []byte) float32 {
	var w float32
	for i := 0; i < len(b); {
		if c := b[i]; c < utf8.RuneSelf {
			w += f.ascii[c]
			i++
			continue
		}
		r, n := utf8.DecodeRune(b[i:])
		w += f.Advance(r)
		i += n
	}
	return w
}

const zwsp = '\u200B' // zero width space: a break opportunity with no width
