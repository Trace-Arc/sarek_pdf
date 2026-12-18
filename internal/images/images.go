// Package images converts PDF image XObjects into portable image files
// (JPEG pass-through, PNG for raw samples) using only the standard library.
package images

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"

	"github.com/Trace-Arc/sarek_pdf/internal/ccitt"
	"github.com/Trace-Arc/sarek_pdf/internal/jbig2"
	"github.com/Trace-Arc/sarek_pdf/internal/jpx"
	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
	"github.com/Trace-Arc/sarek_pdf/model"
)

// MaxPixels bounds decoded image size (default 100 megapixels).
var MaxPixels = 100_000_000

// Convert produces a model.Image for an image stream. When decode is false
// only geometry and dimensions are filled in.
func Convert(r *pdf.Reader, s *pdf.Stream, bbox model.Rect, decode bool) *model.Image {
	d := s.Dict
	w := r.Int(d["Width"], 0)
	h := r.Int(d["Height"], 0)
	img := &model.Image{BBox: bbox, Width: w, Height: h}
	if !decode || w <= 0 || h <= 0 || w*h > MaxPixels {
		return img
	}
	res, err := r.DecodeStream(s)
	if err != nil && len(res.Data) == 0 {
		return img
	}
	switch res.Remaining {
	case "DCTDecode":
		img.Format, img.Data = "jpeg", res.Data
		return img
	case "JPXDecode":
		img.Format, img.Data = "jp2", res.Data
		return img
	case "JBIG2Decode":
		if g := jbig2Image(r, d, res.Data, res.RemainingParms, w, h); g != nil {
			img.Format, img.Data = "png", encodePNG(g)
		} else {
			img.Format, img.Data = "jbig2", res.Data
		}
		return img
	case "CCITTFaxDecode":
		if g := ccittImage(r, d, res.Data, res.RemainingParms, w, h); g != nil {
			img.Format, img.Data = "png", encodePNG(g)
		} else {
			img.Format, img.Data = "ccitt", res.Data
		}
		return img
	}
	if data := toPNG(r, d, res.Data, w, h); data != nil {
		img.Format, img.Data = "png", data
	}
	return img
}

type colorSpace struct {
	n       int    // components
	palette []byte // Indexed: base RGB triples
	cmyk    bool
}

func resolveCS(r *pdf.Reader, o pdf.Object) colorSpace {
	switch v := r.Resolve(o).(type) {
	case pdf.Name:
		switch v {
		case "DeviceGray", "CalGray", "G":
			return colorSpace{n: 1}
		case "DeviceRGB", "CalRGB", "RGB", "Lab":
			return colorSpace{n: 3}
		case "DeviceCMYK", "CMYK":
			return colorSpace{n: 4, cmyk: true}
		}
	case pdf.Array:
		if len(v) == 0 {
			break
		}
		switch r.Name(v[0]) {
		case "ICCBased":
			if s := r.Stream(v[1]); s != nil {
				n := r.Int(s.Dict["N"], 3)
				return colorSpace{n: n, cmyk: n == 4}
			}
		case "Indexed", "I":
			if len(v) < 4 {
				break
			}
			base := resolveCS(r, v[1])
			var lookup []byte
			switch l := r.Resolve(v[3]).(type) {
			case pdf.String:
				lookup = []byte(l)
			case *pdf.Stream:
				lookup, _ = r.Decode(l)
			}
			return colorSpace{n: 1, palette: paletteRGB(lookup, base)}
		case "CalRGB", "Lab":
			return colorSpace{n: 3}
		case "CalGray":
			return colorSpace{n: 1}
		case "Separation", "DeviceN":
			n := 1
			if names := r.Array(v[1]); len(names) > 0 {
				n = len(names)
			}
			return colorSpace{n: n} // rendered as gray (tint)
		}
	}
	return colorSpace{n: 3}
}

func paletteRGB(lookup []byte, base colorSpace) []byte {
	if base.n == 3 {
		return lookup
	}
	var out []byte
	for i := 0; i+base.n <= len(lookup); i += base.n {
		switch base.n {
		case 1:
			out = append(out, lookup[i], lookup[i], lookup[i])
		case 4:
			r, g, b := cmykToRGB(lookup[i], lookup[i+1], lookup[i+2], lookup[i+3])
			out = append(out, r, g, b)
		}
	}
	return out
}

func cmykToRGB(c, m, y, k byte) (byte, byte, byte) {
	kk := 255 - int(k)
	return byte((255 - int(c)) * kk / 255), byte((255 - int(m)) * kk / 255), byte((255 - int(y)) * kk / 255)
}

func toPNG(r *pdf.Reader, d pdf.Dict, data []byte, w, h int) []byte {
	img := rawImage(r, d, data, w, h)
	if img == nil {
		return nil
	}
	return encodePNG(img)
}

func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}

// rawImage converts decoded image samples into an image.Image.
func rawImage(r *pdf.Reader, d pdf.Dict, data []byte, w, h int) image.Image {
	bpc := r.Int(d["BitsPerComponent"], 8)
	mask, _ := r.Resolve(d["ImageMask"]).(pdf.Boolean)
	cs := colorSpace{n: 1}
	if mask {
		bpc = 1
	} else {
		cs = resolveCS(r, d["ColorSpace"])
	}
	if bpc != 1 && bpc != 2 && bpc != 4 && bpc != 8 && bpc != 16 {
		return nil
	}
	rowBits := w * cs.n * bpc
	rowLen := (rowBits + 7) / 8
	if len(data) < rowLen*h {
		h = len(data) / max(rowLen, 1)
		if h == 0 {
			return nil
		}
	}
	decode := r.Numbers(d["Decode"])
	invert := len(decode) >= 2 && decode[0] > decode[1]
	// ImageMask with the default Decode [0 1]: 0 = painted (black), which
	// is exactly the gray value we produce, so no extra inversion.
	sample := func(row []byte, idx int) int {
		switch bpc {
		case 8:
			return int(row[idx])
		case 16:
			return int(row[idx*2])
		}
		bit := idx * bpc
		v := int(row[bit/8]>>(8-bpc-bit%8)) & (1<<bpc - 1)
		if cs.palette != nil {
			return v
		}
		return v * 255 / (1<<bpc - 1)
	}
	var out image.Image
	switch {
	case cs.palette != nil:
		pal := make(color.Palette, 0, len(cs.palette)/3)
		for i := 0; i+2 < len(cs.palette) && len(pal) < 256; i += 3 {
			pal = append(pal, color.RGBA{cs.palette[i], cs.palette[i+1], cs.palette[i+2], 255})
		}
		if len(pal) == 0 {
			return nil
		}
		im := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		for y := 0; y < h; y++ {
			row := data[y*rowLen:]
			for x := 0; x < w; x++ {
				v := sample(row, x)
				if v >= len(pal) {
					v = len(pal) - 1
				}
				im.Pix[y*im.Stride+x] = uint8(v)
			}
		}
		out = im
	case cs.n == 1:
		im := image.NewGray(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			row := data[y*rowLen:]
			for x := 0; x < w; x++ {
				v := sample(row, x)
				if invert {
					v = 255 - v
				}
				im.Pix[y*im.Stride+x] = uint8(v)
			}
		}
		out = im
	case cs.n == 3 || cs.n == 4:
		im := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			row := data[y*rowLen:]
			for x := 0; x < w; x++ {
				var c [4]byte
				for k := 0; k < cs.n; k++ {
					c[k] = byte(sample(row, x*cs.n+k))
				}
				o := y*im.Stride + x*4
				if cs.n == 4 {
					c[0], c[1], c[2] = cmykToRGB(c[0], c[1], c[2], c[3])
				}
				im.Pix[o], im.Pix[o+1], im.Pix[o+2], im.Pix[o+3] = c[0], c[1], c[2], 255
			}
		}
		out = im
	default:
		return nil
	}
	return out
}

// ErrUndecodable is returned for image data sarek_pdf cannot rasterise.
var ErrUndecodable = errors.New("images: unsupported image codec")

// Decode rasterises an image XObject (or inline image) for OCR.
func Decode(r *pdf.Reader, s *pdf.Stream) (image.Image, error) {
	d := s.Dict
	w, h := r.Int(d["Width"], 0), r.Int(d["Height"], 0)
	if w <= 0 || h <= 0 || w*h > MaxPixels {
		return nil, fmt.Errorf("images: invalid size %dx%d", w, h)
	}
	res, err := r.DecodeStream(s)
	if err != nil && len(res.Data) == 0 {
		return nil, err
	}
	switch res.Remaining {
	case "":
		if img := rawImage(r, d, res.Data, w, h); img != nil {
			return img, nil
		}
		return nil, errors.New("images: unsupported colour space or depth")
	case "DCTDecode":
		return jpeg.Decode(bytes.NewReader(res.Data))
	case "CCITTFaxDecode":
		if img := ccittImage(r, d, res.Data, res.RemainingParms, w, h); img != nil {
			return img, nil
		}
		return nil, ccitt.ErrInvalid
	case "JBIG2Decode":
		if img := jbig2Image(r, d, res.Data, res.RemainingParms, w, h); img != nil {
			return img, nil
		}
		return nil, fmt.Errorf("%w: JBIG2Decode", ErrUndecodable)
	case "JPXDecode":
		return jpxImage(res.Data)
	}
	return nil, fmt.Errorf("%w: %s", ErrUndecodable, res.Remaining)
}

func ccittImage(r *pdf.Reader, d pdf.Dict, data []byte, parms pdf.Dict, w, h int) *image.Gray {
	p := ccitt.Params{K: r.Int(parms["K"], 0), Columns: r.Int(parms["Columns"], w), Rows: r.Int(parms["Rows"], h),
		EndOfBlock: true}
	if b, ok := r.Resolve(parms["BlackIs1"]).(pdf.Boolean); ok {
		p.BlackIs1 = bool(b)
	}
	if b, ok := r.Resolve(parms["EncodedByteAlign"]).(pdf.Boolean); ok {
		p.ByteAlign = bool(b)
	}
	if b, ok := r.Resolve(parms["EndOfBlock"]).(pdf.Boolean); ok {
		p.EndOfBlock = bool(b)
	}
	pix, rows, err := ccitt.Decode(data, p)
	if rows == 0 || (err != nil && rows < h/2) {
		return nil
	}
	g := image.NewGray(image.Rect(0, 0, p.Columns, rows))
	copy(g.Pix, pix)
	// /Decode [1 0] inverts.
	if dec := r.Numbers(d["Decode"]); len(dec) >= 2 && dec[0] > dec[1] {
		for i := range g.Pix {
			g.Pix[i] = 255 - g.Pix[i]
		}
	}
	return g
}

// jbig2Image decodes JBIG2 data with its global segments (§7.4.7) as a
// grey image of the dictionary's size, 0 black.
func jbig2Image(r *pdf.Reader, d pdf.Dict, data []byte, parms pdf.Dict, w, h int) *image.Gray {
	var globals []byte
	if gs := r.Stream(parms["JBIG2Globals"]); gs != nil {
		res, err := r.DecodeStream(gs)
		if err != nil && len(res.Data) == 0 {
			return nil
		}
		globals = res.Data
	}
	// The page is the image: allow some slack over its declared size.
	bm, err := jbig2.Decode(data, globals, max(2*w*h, 1<<20))
	if err != nil {
		return nil
	}
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for y := 0; y < h && y < bm.H; y++ {
		row := g.Pix[y*g.Stride:]
		for x := 0; x < w && x < bm.W; x++ {
			if bm.At(x, y) == 1 {
				row[x] = 0
			}
		}
	}
	// /Decode [1 0] inverts.
	if dec := r.Numbers(d["Decode"]); len(dec) >= 2 && dec[0] > dec[1] {
		for i := range g.Pix {
			g.Pix[i] = 255 - g.Pix[i]
		}
	}
	return g
}

// jpxImage decodes a JPEG 2000 image by its own colour channels.
func jpxImage(data []byte) (image.Image, error) {
	if w, h, _, err := jpx.Config(data); err != nil || w <= 0 || h <= 0 || w > MaxPixels/h {
		return nil, fmt.Errorf("%w: JPXDecode", ErrUndecodable)
	}
	img, err := jpx.Decode(data, jpx.Options{MaxPixels: MaxPixels})
	if err != nil {
		return nil, err
	}
	rect := image.Rect(0, 0, img.Width, img.Height)
	switch img.Comps {
	case 1, 2:
		g := image.NewGray(rect)
		for i := range g.Pix {
			g.Pix[i] = img.Pix[i*img.Comps]
		}
		return g, nil
	case 3:
		m := image.NewRGBA(rect)
		for i := 0; i < img.Width*img.Height; i++ {
			copy(m.Pix[4*i:4*i+3], img.Pix[3*i:3*i+3])
			m.Pix[4*i+3] = 255
		}
		return m, nil
	default:
		m := image.NewCMYK(rect)
		for i := 0; i < img.Width*img.Height; i++ {
			copy(m.Pix[4*i:4*i+4], img.Pix[img.Comps*i:img.Comps*i+4])
		}
		return m, nil
	}
}
