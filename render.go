package sarekpdf

import (
	"context"
	"fmt"
	"image"
	"io"
	"math"

	"github.com/Trace-Arc/sarek_pdf/internal/content"
	"github.com/Trace-Arc/sarek_pdf/internal/raster"
	"github.com/Trace-Arc/sarek_pdf/internal/render"
	"github.com/Trace-Arc/sarek_pdf/internal/sfnt"
)

// RenderOptions control how a page is drawn into an image.
type RenderOptions struct {
	// Scale is the number of pixels per PDF point (1/72 inch): 1 draws at
	// 72 dots per inch, 4 at 288. Zero means 1. A page whose UserUnit
	// makes its units larger than a point is drawn at its true size.
	Scale float64
	// MaxPixels, if positive, limits the longest side of the image: the
	// scale is reduced to fit.
	MaxPixels int
	// MinLineWidth is the narrowest a stroked line is drawn, in pixels,
	// so hairlines stay visible. Zero draws lines at their true width
	// (with a hairline, width 0, one pixel wide).
	MinLineWidth float64
	// Annotations draws the page's annotations as readers show them.
	Annotations bool
	// Overprint chooses when overprinting is shown: by default in PDF/X
	// documents, which are made for print and assume it, as readers do.
	Overprint Overprint
	// Fonts draw text in fonts a PDF does not embed. Without them such
	// text is not drawn.
	Fonts *FallbackFonts
}

// FallbackFonts are the fonts used for text whose font a PDF does not
// embed, by family and style. Each family takes up to four fonts:
// regular, bold, italic and bold italic; a missing style uses the
// family's regular font, and a missing family the sans-serif one. Only
// fonts with TrueType outlines draw.
type FallbackFonts struct {
	Sans, Serif, Mono [4]*Font
}

// PageImage is a rendered page: RGB pixels on a white background.
type PageImage struct {
	// Width and Height are the image's size in pixels.
	Width, Height int
	// Scale is the number of pixels per unit of the page's coordinates
	// (the coordinates text and drawings are reported in): per point, or
	// per UserUnit points on a page that sets it.
	Scale float64
	// Omitted lists what the page has that could not be drawn, once
	// each: images in a format not decoded, text in a font the file does
	// not embed when no fallback font was given or the fallback fonts lack
	// its characters.
	Omitted []string
	c       *raster.Canvas
}

// Overprint is when a rendering shows overprinting: colours that print
// over others instead of knocking them out (ISO 32000-2 §8.6.7).
type Overprint uint8

const (
	// OverprintAuto shows overprinting in PDF/X documents only.
	OverprintAuto Overprint = iota
	// OverprintOn always shows it.
	OverprintOn
	// OverprintOff never shows it.
	OverprintOff
)

// RenderPage draws page n (1-based) into an image.
func (d *Document) RenderPage(ctx context.Context, n int, opts RenderOptions) (*PageImage, error) {
	if n < 1 || n > len(d.pages) {
		return nil, fmt.Errorf("sarekpdf: page %d out of range 1..%d", n, len(d.pages))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pg := d.pages[n-1]
	scale := opts.Scale
	if scale == 0 {
		scale = 1
	}
	if scale < 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return nil, fmt.Errorf("sarekpdf: invalid render scale %v", opts.Scale)
	}
	_, w, h := content.PageMatrix(pg.CropBox, pg.Rotate)
	// Pixels per unit of the page's coordinates.
	scale *= pg.UserUnit
	if opts.MaxPixels > 0 {
		if long := math.Max(w, h) * scale; long > float64(opts.MaxPixels) {
			scale = float64(opts.MaxPixels) / math.Max(w, h)
		}
	}
	ro := render.Options{Scale: scale, MinLineWidth: opts.MinLineWidth, Annotations: opts.Annotations,
		Overprint: render.Overprint(opts.Overprint)}
	if f := opts.Fonts; f != nil {
		set := func(dst *[4]*sfnt.Font, src [4]*Font) {
			for i, x := range src {
				if x != nil {
					dst[i] = x.f
				}
			}
		}
		set(&ro.Fallback.Sans, f.Sans)
		set(&ro.Fallback.Serif, f.Serif)
		set(&ro.Fallback.Mono, f.Mono)
	}
	c, omitted, err := render.Page(ctx, d.r, d.fonts, pg, ro)
	if err != nil {
		return nil, fmt.Errorf("sarekpdf: page %d: %w", n, err)
	}
	return &PageImage{Width: c.W, Height: c.H, Scale: scale, Omitted: omitted, c: c}, nil
}

// WritePNG writes the image as an 8-bit RGB PNG.
func (p *PageImage) WritePNG(w io.Writer) error { return p.c.WritePNG(w) }

// Image returns a copy of the pixels as an image.
func (p *PageImage) Image() *image.RGBA { return p.c.Image() }

// RGB returns the pixels, three bytes a pixel, row by row. The slice is
// the image's own.
func (p *PageImage) RGB() []byte { return p.c.Pix }
