// Package imgenc prepares raster images for embedding in PDF files as
// image XObjects (ISO 32000-2 §8.9.5).
//
// JPEG files are embedded as they are, with the DCTDecode filter, so they
// lose no quality and cost no decoding; only metadata segments are
// dropped. PNG files whose samples PDF can take as they are (no alpha
// channel, not interlaced) are embedded without decoding too: their
// compressed data is a FlateDecode stream with the PNG predictors
// (§7.4.4.4). Other PNG files, and images given as image.Image, are
// decoded and stored as 8-bit samples, with any transparency in a soft
// mask (§11.6.5.3).
package imgenc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif" // for DecodeScaled
	"image/jpeg"
	"image/png"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// MaxPixels bounds the size of an image (width × height). Images that
// must be decoded are bounded by MaxDecoded, as decoding takes four
// bytes a pixel.
const (
	MaxPixels  = 100_000_000
	MaxDecoded = 40_000_000
)

// Image is an image ready to embed.
type Image struct {
	Width, Height int // stored pixels, before Orientation
	// Orientation is the EXIF orientation (1 to 8): how the stored pixels
	// are turned and flipped for display.
	Orientation int

	dict pdf.Dict // the XObject dictionary, without Length
	data []byte
	mask *Image // soft mask, 8-bit gray
}

// Stream returns the image XObject, with smask the reference of its
// soft mask when it has one.
func (im *Image) Stream(smask pdf.Ref) *pdf.Stream {
	d := pdf.Dict{}
	for k, v := range im.dict {
		d[k] = v
	}
	if im.mask != nil {
		d["SMask"] = smask
	}
	return &pdf.Stream{Dict: d, Raw: im.data}
}

// Mask returns the soft mask, or nil.
func (im *Image) Mask() *Image { return im.mask }

// Format names the stored encoding: "jpeg", "png" (samples taken from
// the PNG file) or "raw" (decoded samples).
func (im *Image) Format() string {
	switch {
	case im.dict["Filter"] == pdf.Name("DCTDecode"):
		return "jpeg"
	case im.dict["DecodeParms"] != nil:
		return "png"
	}
	return "raw"
}

// Decode prepares a JPEG or PNG file.
func Decode(data []byte) (*Image, error) {
	switch {
	case len(data) > 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return fromJPEG(data)
	case len(data) > 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n":
		return fromPNG(data)
	}
	return nil, errors.New("imgenc: not a JPEG or PNG file")
}

func checkSize(w, h int) error {
	if w <= 0 || h <= 0 || w > 1<<20 || h > 1<<20 || w*h > MaxPixels {
		return fmt.Errorf("imgenc: unsupported image size %dx%d", w, h)
	}
	return nil
}

func baseDict(w, h, bpc int, cs pdf.Object) pdf.Dict {
	return pdf.Dict{"Type": pdf.Name("XObject"), "Subtype": pdf.Name("Image"),
		"Width": pdf.Integer(w), "Height": pdf.Integer(h), "BitsPerComponent": pdf.Integer(bpc),
		"ColorSpace": cs}
}

// ---- JPEG ----

// fromJPEG reads the frame header and the markers that decide how the
// samples are interpreted (ITU-T T.81 Annex B), and keeps the entropy
// coded data as it is.
func fromJPEG(data []byte) (*Image, error) {
	var (
		w, h, comps, bpc int
		adobe, adobeT    = false, -1
		orientation      = 1
		out              = make([]byte, 0, len(data))
	)
	out = append(out, 0xFF, 0xD8)
	i := 2
	for {
		// Markers may be preceded by fill bytes 0xFF.
		for i < len(data) && data[i] == 0xFF && i+1 < len(data) && data[i+1] == 0xFF {
			i++
		}
		if i+4 > len(data) || data[i] != 0xFF {
			return nil, errors.New("imgenc: JPEG: no frame header")
		}
		m := data[i+1]
		n := int(binary.BigEndian.Uint16(data[i+2:]))
		if n < 2 || i+2+n > len(data) {
			return nil, errors.New("imgenc: JPEG: truncated segment")
		}
		seg := data[i+4 : i+2+n]
		keep := true
		switch {
		case m == 0xC0 || m == 0xC1 || m == 0xC2: // baseline, extended, progressive (Huffman)
			if len(seg) < 6 {
				return nil, errors.New("imgenc: JPEG: short frame header")
			}
			bpc = int(seg[0])
			h = int(binary.BigEndian.Uint16(seg[1:]))
			w = int(binary.BigEndian.Uint16(seg[3:]))
			comps = int(seg[5])
		case m >= 0xC3 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC:
			return nil, fmt.Errorf("imgenc: JPEG: lossless, hierarchical or arithmetic-coded frames (marker %X) are not supported", m)
		case m == 0xE1: // APP1: Exif, or XMP
			if len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
				orientation = exifOrientation(seg[6:])
			}
			keep = false // metadata, possibly a location: not embedded
		case m == 0xEE: // APP14: Adobe, says how components are coded
			if len(seg) >= 12 && string(seg[:5]) == "Adobe" {
				adobe, adobeT = true, int(seg[11])
			}
		case m >= 0xE2 && m <= 0xEF, m == 0xFE: // other application data, comments
			keep = false
		}
		if keep {
			out = append(out, data[i:i+2+n]...)
		}
		i += 2 + n
		if bpc != 0 {
			break
		}
	}
	out = append(out, data[i:]...) // the rest: tables, scans, end of image
	if err := checkSize(w, h); err != nil {
		return nil, err
	}
	if bpc != 8 {
		return nil, fmt.Errorf("imgenc: JPEG: %d-bit samples are not supported", bpc)
	}
	var cs pdf.Name
	switch comps {
	case 1:
		cs = "DeviceGray"
	case 3:
		cs = "DeviceRGB"
	case 4:
		cs = "DeviceCMYK"
	default:
		return nil, fmt.Errorf("imgenc: JPEG: %d components", comps)
	}
	d := baseDict(w, h, 8, cs)
	d["Filter"] = pdf.Name("DCTDecode")
	switch {
	case comps == 4 && adobe:
		// Adobe applications store CMYK JPEG samples inverted.
		d["Decode"] = pdf.Array{pdf.Integer(1), pdf.Integer(0), pdf.Integer(1), pdf.Integer(0),
			pdf.Integer(1), pdf.Integer(0), pdf.Integer(1), pdf.Integer(0)}
		if adobeT == 2 {
			d["DecodeParms"] = pdf.Dict{"ColorTransform": pdf.Integer(1)}
		}
	case comps == 3 && adobe && adobeT == 0:
		d["DecodeParms"] = pdf.Dict{"ColorTransform": pdf.Integer(0)} // stored as RGB
	}
	if orientation < 1 || orientation > 8 {
		orientation = 1
	}
	return &Image{Width: w, Height: h, Orientation: orientation, dict: d, data: out}, nil
}

// exifOrientation reads tag 0x0112 of the first image file directory of
// Exif data (a TIFF structure).
func exifOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	off := int(bo.Uint32(t[4:]))
	if off < 8 || off+2 > len(t) {
		return 1
	}
	n := int(bo.Uint16(t[off:]))
	for k := 0; k < n; k++ {
		e := off + 2 + 12*k
		if e+12 > len(t) {
			break
		}
		if bo.Uint16(t[e:]) == 0x0112 && bo.Uint16(t[e+2:]) == 3 { // SHORT
			return int(bo.Uint16(t[e+8:]))
		}
	}
	return 1
}

// ---- PNG ----

// fromPNG reads the chunks of a PNG file (ISO/IEC 15948). Images PDF can
// take as they are keep their compressed data; others are decoded.
func fromPNG(data []byte) (*Image, error) {
	var (
		w, h                   int
		depth, ctype, interlce byte
		plte, trns             []byte
		idat                   bytes.Buffer
		seenIHDR               bool
	)
	for i := 8; ; {
		if i+12 > len(data) {
			return nil, errors.New("imgenc: PNG: truncated")
		}
		n := int(binary.BigEndian.Uint32(data[i:]))
		if n < 0 || n > len(data)-i-12 {
			return nil, errors.New("imgenc: PNG: truncated chunk")
		}
		typ := string(data[i+4 : i+8])
		body := data[i+8 : i+8+n]
		if crc32.ChecksumIEEE(data[i+4:i+8+n]) != binary.BigEndian.Uint32(data[i+8+n:]) {
			return nil, fmt.Errorf("imgenc: PNG: bad checksum in %q chunk", typ)
		}
		i += 12 + n
		switch typ {
		case "IHDR":
			if n != 13 {
				return nil, errors.New("imgenc: PNG: bad header")
			}
			w, h = int(binary.BigEndian.Uint32(body)), int(binary.BigEndian.Uint32(body[4:]))
			depth, ctype, interlce = body[8], body[9], body[12]
			seenIHDR = true
		case "PLTE":
			plte = body
		case "tRNS":
			trns = body
		case "IDAT":
			idat.Write(body)
		}
		if typ == "IEND" {
			break
		}
	}
	if !seenIHDR {
		return nil, errors.New("imgenc: PNG: no header")
	}
	if err := checkSize(w, h); err != nil {
		return nil, err
	}
	colors := map[byte]int{0: 1, 2: 3, 3: 1}[ctype]
	validDepth := map[byte]bool{1: true, 2: true, 4: true, 8: true, 16: true}[depth] &&
		(ctype != 2 || depth >= 8) && (ctype != 3 || depth <= 8)
	direct := colors > 0 && validDepth && interlce == 0 && idat.Len() > 0 &&
		(ctype != 3 || (len(plte) >= 3 && len(plte)%3 == 0 && trns == nil))
	if !direct {
		if w*h > MaxDecoded {
			return nil, fmt.Errorf("imgenc: PNG: %dx%d is too large to decode", w, h)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("imgenc: PNG: %w", err)
		}
		return FromImage(img)
	}
	var cs pdf.Object
	switch ctype {
	case 0:
		cs = pdf.Name("DeviceGray")
	case 2:
		cs = pdf.Name("DeviceRGB")
	case 3:
		cs = pdf.Array{pdf.Name("Indexed"), pdf.Name("DeviceRGB"), pdf.Integer(len(plte)/3 - 1), pdf.String(plte)}
	}
	d := baseDict(w, h, int(depth), cs)
	d["Filter"] = pdf.Name("FlateDecode")
	d["DecodeParms"] = pdf.Dict{"Predictor": pdf.Integer(15), "Colors": pdf.Integer(colors),
		"BitsPerComponent": pdf.Integer(depth), "Columns": pdf.Integer(w)}
	// A transparent colour key in a gray or RGB image becomes a colour
	// key mask (§8.9.6.4).
	if trns != nil && ctype != 3 && len(trns) == 2*colors {
		var key pdf.Array
		for c := 0; c < colors; c++ {
			v := pdf.Integer(binary.BigEndian.Uint16(trns[2*c:]))
			key = append(key, v, v)
		}
		d["Mask"] = key
	}
	return &Image{Width: w, Height: h, Orientation: 1, dict: d, data: idat.Bytes()}, nil
}

// ---- decoded images ----

// FromImage stores the samples of img: gray or RGB, 8 bits per
// component, with a soft mask if any pixel is not opaque.
func FromImage(img image.Image) (*Image, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if err := checkSize(w, h); err != nil {
		return nil, err
	}
	gray := false
	switch img.ColorModel() {
	case color.GrayModel, color.Gray16Model:
		gray = true
	}
	comps := 3
	if gray {
		comps = 1
	}
	samples := make([]byte, 0, w*h*comps)
	alpha := make([]byte, 0, w*h)
	opaque := true
	switch m := img.(type) {
	case *image.NRGBA: // what PNG files with an alpha channel decode to
		for y := b.Min.Y; y < b.Max.Y; y++ {
			row := m.Pix[m.PixOffset(b.Min.X, y):][:4*w]
			for k := 0; k < len(row); k += 4 {
				samples = append(samples, row[k], row[k+1], row[k+2])
				alpha = append(alpha, row[k+3])
				opaque = opaque && row[k+3] == 0xFF
			}
		}
	case *image.Gray:
		for y := b.Min.Y; y < b.Max.Y; y++ {
			samples = append(samples, m.Pix[m.PixOffset(b.Min.X, y):][:w]...)
		}
	default:
		samples, alpha, opaque = generic(img, gray, samples, alpha)
	}
	cs := pdf.Name("DeviceRGB")
	if gray {
		cs = "DeviceGray"
	}
	d := baseDict(w, h, 8, cs)
	d["Filter"] = pdf.Name("FlateDecode")
	im := &Image{Width: w, Height: h, Orientation: 1, dict: d, data: pdf.Deflate(samples)}
	if !opaque {
		md := baseDict(w, h, 8, pdf.Name("DeviceGray"))
		md["Filter"] = pdf.Name("FlateDecode")
		im.mask = &Image{Width: w, Height: h, Orientation: 1, dict: md, data: pdf.Deflate(alpha)}
	}
	return im, nil
}

// generic reads the pixels of any image through its colour model.
func generic(img image.Image, gray bool, samples, alpha []byte) ([]byte, []byte, bool) {
	b := img.Bounds()
	opaque := true
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if gray {
				samples = append(samples, c.R)
			} else {
				samples = append(samples, c.R, c.G, c.B)
			}
			alpha = append(alpha, c.A)
			opaque = opaque && c.A == 0xFF
		}
	}
	return samples, alpha, opaque
}

// DecodeScaled is Decode for an image shown at most maxSide pixels on its
// longer side: a larger one is decoded, reduced by averaging, and stored
// again (JPEG as JPEG, keeping its orientation; others as samples with
// any transparency). GIF files are read too (their first frame).
func DecodeScaled(data []byte, maxSide int) (*Image, error) {
	isGIF := len(data) > 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a")
	var im *Image
	if !isGIF {
		var err error
		if im, err = Decode(data); err != nil {
			return nil, err
		}
		if maxSide <= 0 || max(im.Width, im.Height) <= maxSide {
			return im, nil
		}
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("imgenc: %w", err)
	}
	if err := checkSize(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	if cfg.Width*cfg.Height > MaxDecoded {
		return nil, fmt.Errorf("imgenc: %dx%d is too large to decode", cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("imgenc: %s: %w", format, err)
	}
	if maxSide > 0 && max(cfg.Width, cfg.Height) > maxSide {
		src = shrink(src, maxSide)
	}
	if format != "jpeg" {
		return FromImage(src)
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, src, &jpeg.Options{Quality: 90}); err != nil {
		return nil, fmt.Errorf("imgenc: %w", err)
	}
	out, err := Decode(b.Bytes())
	if err != nil {
		return nil, err
	}
	out.Orientation = im.Orientation
	return out, nil
}

// shrink reduces img so its longer side is maxSide pixels, each new pixel
// the average of the source pixels it covers (alpha-weighted, so
// transparent pixels lend no colour).
func shrink(img image.Image, maxSide int) *image.NRGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	scale := float64(maxSide) / float64(max(w, h))
	nw, nh := max(1, int(float64(w)*scale+0.5)), max(1, int(float64(h)*scale+0.5))
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(src, src.Bounds(), img, b.Min, draw.Src)
	out := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		y0, y1 := y*h/nh, max((y+1)*h/nh, y*h/nh+1)
		for x := 0; x < nw; x++ {
			x0, x1 := x*w/nw, max((x+1)*w/nw, x*w/nw+1)
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				row := src.Pix[sy*src.Stride:]
				for sx := x0; sx < x1; sx++ {
					p := row[4*sx:]
					pa := uint64(p[3])
					r, g, bl, a = r+uint64(p[0])*pa, g+uint64(p[1])*pa, bl+uint64(p[2])*pa, a+pa
					n++
				}
			}
			o := out.Pix[y*out.Stride+4*x:]
			if a > 0 {
				o[0], o[1], o[2] = uint8(r/a), uint8(g/a), uint8(bl/a)
			}
			o[3] = uint8(a / n)
		}
	}
	return out
}
