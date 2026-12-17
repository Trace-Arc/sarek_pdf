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
	// Space is the advance of U+0020 SPACE.
	Space float32
}

func (m Metrics) valid() bool {
	ok := func(v float32, lo, hi float32) bool { return finite(v) && v >= lo && v <= hi }
	return ok(m.Ascent, 0, 10) && ok(m.Descent, -10, 0) && ok(m.LineGap, 0, 10) && ok(m.Space, 0, 100)
}

// Face measures text set in one font (or one list of fallback fonts).
// A Face must be safe for concurrent use: one Tree may be laid out by
// several goroutines at once.
type Face interface {
	Metrics() Metrics
	// Measure returns the advance of text, as a fraction of the font
	// size, when it is set as one run: shaped, kerned and, if rtl, right
	// to left. text holds no white space. An error (text the face cannot
	// set) stops the layout and is returned by Layout.
	Measure(text []byte, rtl bool) (float32, error)
}

// SimpleFace is a Face with a fixed advance per character, without
// kerning or shaping: enough for monospaced or synthetic fonts and for
// tests.
type SimpleFace struct {
	name    string
	m       Metrics
	ascii   [128]float32 // direct lookup for the common case
	other   map[rune]float32
	missing float32
}

// NewFace builds a SimpleFace. advances maps characters to advance
// widths as fractions of the font size; other characters take missing.
// The space advance in m is taken from advances when it has U+0020.
func NewFace(name string, m Metrics, missing float32, advances map[rune]float32) (*SimpleFace, error) {
	if w, ok := advances[' ']; ok {
		m.Space = w
	}
	if !m.valid() || !finite(missing) || missing < 0 || missing > 100 {
		return nil, fmt.Errorf("typeset: face %q: invalid metrics", name)
	}
	f := &SimpleFace{name: name, m: m, missing: missing, other: make(map[rune]float32)}
	for i := range f.ascii {
		f.ascii[i] = missing
	}
	for r, w := range advances {
		if !finite(w) || w < 0 || w > 100 || r < 0 || r > utf8.MaxRune {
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
func (f *SimpleFace) Name() string { return f.name }

// Metrics returns the face's vertical metrics.
func (f *SimpleFace) Metrics() Metrics { return f.m }

// Advance returns the advance width of r as a fraction of the font size.
func (f *SimpleFace) Advance(r rune) float32 {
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

// Measure returns the sum of the advances of text.
func (f *SimpleFace) Measure(b []byte, _ bool) (float32, error) {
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
	return w, nil
}

const zwsp = '\u200B' // zero width space: a break opportunity with no width
