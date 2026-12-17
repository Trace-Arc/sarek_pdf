package sarekpdf

import (
	"fmt"
	"image"
	"sort"

	"github.com/Trace-Arc/sarek_pdf/internal/imgenc"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// Image is a raster image to draw on a Canvas or place in a Flow. Load an
// image once and use it any number of times, in any number of documents
// and goroutines: it is immutable, and a document embeds it once however
// often it is drawn.
//
// JPEG files are embedded as they are, without recompression; their
// metadata (Exif, including any location, comments and other application
// data) is left out, and their Exif orientation is applied when drawing.
// PNG files are embedded without decoding when PDF can take their samples
// as they are; otherwise, and for images given to NewImage, the pixels
// are stored losslessly, with transparency kept as a soft mask.
type Image struct {
	im *imgenc.Image
}

// LoadImage loads a JPEG or PNG file. Lossless, hierarchical and
// arithmetic-coded JPEG files, which PDF readers cannot display, are
// refused.
func LoadImage(data []byte) (*Image, error) {
	im, err := imgenc.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("sarekpdf: %w", err)
	}
	return &Image{im: im}, nil
}

// LoadImageScaled loads a JPEG, PNG or GIF file to show at most maxSide
// pixels on its longer side, as for thumbnails: a larger image is
// reduced (by averaging) before it is embedded, which keeps documents
// small. A reduced JPEG is stored as a JPEG again and keeps its
// orientation; a GIF shows its first frame.
func LoadImageScaled(data []byte, maxSide int) (*Image, error) {
	im, err := imgenc.DecodeScaled(data, maxSide)
	if err != nil {
		return nil, fmt.Errorf("sarekpdf: %w", err)
	}
	return &Image{im: im}, nil
}

// NewImage makes an Image from decoded pixels, for formats other than
// JPEG and PNG or for generated images.
func NewImage(img image.Image) (*Image, error) {
	im, err := imgenc.FromImage(img)
	if err != nil {
		return nil, fmt.Errorf("sarekpdf: %w", err)
	}
	return &Image{im: im}, nil
}

// Size returns the image's size in pixels as displayed: after its
// orientation, so a portrait photograph stored sideways is taller than
// wide.
func (i *Image) Size() (width, height int) {
	if i.im.Orientation >= 5 { // turned by a quarter
		return i.im.Height, i.im.Width
	}
	return i.im.Width, i.im.Height
}

// placement returns the matrix that maps the image's unit square onto
// the rectangle at (x, y), w by h, in display space (y down), turned and
// flipped as its orientation says.
func (i *Image) placement(x, y, w, h float64) [6]float64 {
	// For each orientation, the displayed position (s, t), as fractions
	// of the width and height from the top-left corner, of image space
	// (u, v): s = s0 + su·u + sv·v, t = t0 + tu·u + tv·v. Image space has
	// v up and the first row at the top (ISO 32000-2 §8.9.4).
	o := [9][6]float64{
		1: {0, 1, 0, 1, 0, -1},
		2: {1, -1, 0, 1, 0, -1},
		3: {1, -1, 0, 0, 0, 1},
		4: {0, 1, 0, 0, 0, 1},
		5: {1, 0, -1, 0, 1, 0},
		6: {0, 0, 1, 0, 1, 0},
		7: {0, 0, 1, 1, -1, 0},
		8: {1, 0, -1, 1, -1, 0},
	}[i.im.Orientation]
	return [6]float64{w * o[1], h * o[4], w * o[2], h * o[5], x + w*o[0], y + h*o[3]}
}

// imageUse writes each image of a document once.
type imageUse struct {
	refs map[*Image]pdf.Ref
}

// ref returns the reference of img's XObject, writing it on first use.
func (u *imageUse) ref(img *Image, c *copier, cw *pdf.CompactWriter) pdf.Ref {
	if r, ok := u.refs[img]; ok {
		return r
	}
	if u.refs == nil {
		u.refs = map[*Image]pdf.Ref{}
	}
	ref := c.alloc()
	var smask pdf.Ref
	if m := img.im.Mask(); m != nil {
		smask = c.alloc()
		cw.Write(smask, m.Stream(pdf.Ref{}))
	}
	cw.Write(ref, img.im.Stream(smask))
	u.refs[img] = ref
	return ref
}

// DrawImage draws img into the rectangle with its top-left corner at
// (x, y), w wide and h tall, in the current transformation. The image is
// stretched to fill it; keep the proportions of Size to avoid
// distortion. The current opacity applies.
func (c *Canvas) DrawImage(img *Image, x, y, w, h float64) {
	if !c.ok(x, y, w, h) {
		return
	}
	if img == nil || w <= 0 || h <= 0 {
		c.fail("DrawImage with a nil image or an empty rectangle")
		return
	}
	if c.pathOpen() {
		c.fail("DrawImage while a path is being built")
		return
	}
	name, ok := c.imageNames[img]
	if !ok {
		if c.imageNames == nil {
			c.imageNames = map[*Image]string{}
		}
		name = fmt.Sprintf("Im%d", len(c.imageNames)+1)
		c.imageNames[img] = name
	}
	m := img.placement(x, y, w, h)
	c.ops = append(c.ops, "q "...)
	c.ops = appendNums(c.ops, m[:]...)
	c.ops = append(c.ops, " cm /"...)
	c.ops = append(c.ops, name...)
	c.ops = append(c.ops, " Do Q\n"...)
}

func sortedImageNames(m map[string]*Image) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
