package jpx

import (
	"bytes"
	"encoding/binary"
)

// The JP2 file format (Annex I): boxes around the codestream that say
// how its components become colour channels.

var jp2Signature = []byte{0, 0, 0, 12, 'j', 'P', ' ', ' ', 0x0D, 0x0A, 0x87, 0x0A}

type palette struct {
	entries int
	cols    [][]int32 // per column, per entry
	depth   []int
	signed  []bool
}

type cmapEntry struct {
	comp, typ, col int
}

type cdefEntry struct {
	channel, typ, asoc int
}

type jp2Info struct {
	code []byte
	enum int // enumerated colour space, 0 if none
	icc  []byte
	pal  *palette
	cmap []cmapEntry
	cdef []cdefEntry
}

// Enumerated colour spaces (I.5.3.3 and ISO/IEC 15444-2).
const (
	enumCMYK  = 12
	enumSRGB  = 16
	enumGray  = 17
	enumSYCC  = 18
	enumESRGB = 20
	enumROMM  = 21
)

// container finds the codestream and, in a JP2 file, its colour boxes.
func container(b []byte) (*jp2Info, error) {
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0x4F {
		return &jp2Info{code: b}, nil
	}
	if !bytes.HasPrefix(b, jp2Signature) {
		return nil, errFormat
	}
	info := &jp2Info{}
	if err := boxes(b[len(jp2Signature):], info, 0); err != nil {
		return nil, err
	}
	if info.code == nil {
		return nil, errFormat
	}
	return info, nil
}

func boxes(b []byte, info *jp2Info, depth int) error {
	for len(b) >= 8 {
		n := int(binary.BigEndian.Uint32(b))
		typ := string(b[4:8])
		hdr := 8
		switch n {
		case 0:
			n = len(b)
		case 1:
			if len(b) < 16 {
				return errFormat
			}
			x := binary.BigEndian.Uint64(b[8:])
			if x > uint64(len(b)) {
				x = uint64(len(b))
			}
			n, hdr = int(x), 16
		}
		if n < hdr {
			return errFormat
		}
		if n > len(b) {
			n = len(b) // a truncated last box
		}
		body := b[hdr:n]
		switch typ {
		case "jp2c":
			if info.code == nil {
				info.code = body
			}
		case "jp2h":
			if depth == 0 {
				if err := boxes(body, info, depth+1); err != nil {
					return err
				}
			}
		case "colr":
			if len(body) >= 3 && info.enum == 0 && info.icc == nil {
				switch body[0] {
				case 1:
					if len(body) >= 7 {
						info.enum = int(binary.BigEndian.Uint32(body[3:]))
					}
				case 2, 3:
					info.icc = body[3:]
				}
			}
		case "pclr":
			info.pal = readPalette(body)
		case "cmap":
			for i := 0; i+4 <= len(body); i += 4 {
				info.cmap = append(info.cmap, cmapEntry{comp: int(binary.BigEndian.Uint16(body[i:])), typ: int(body[i+2]), col: int(body[i+3])})
			}
		case "cdef":
			if len(body) >= 2 {
				m := int(binary.BigEndian.Uint16(body))
				for i := 0; i < m && 2+6*i+6 <= len(body); i++ {
					e := body[2+6*i:]
					info.cdef = append(info.cdef, cdefEntry{channel: int(binary.BigEndian.Uint16(e)),
						typ: int(binary.BigEndian.Uint16(e[2:])), asoc: int(binary.BigEndian.Uint16(e[4:]))})
				}
			}
		}
		b = b[n:]
	}
	return nil
}

func readPalette(b []byte) *palette {
	if len(b) < 3 {
		return nil
	}
	ne, nc := int(binary.BigEndian.Uint16(b)), int(b[2])
	if ne == 0 || ne > 1024 || nc == 0 || len(b) < 3+nc {
		return nil
	}
	p := &palette{entries: ne, cols: make([][]int32, nc), depth: make([]int, nc), signed: make([]bool, nc)}
	size := 0
	for i := 0; i < nc; i++ {
		p.depth[i] = int(b[3+i]&0x7F) + 1
		p.signed[i] = b[3+i]&0x80 != 0
		if p.depth[i] > 32 {
			return nil
		}
		size += (p.depth[i] + 7) / 8
	}
	data := b[3+nc:]
	if len(data) < ne*size {
		return nil
	}
	for i := range p.cols {
		p.cols[i] = make([]int32, ne)
	}
	pos := 0
	for e := 0; e < ne; e++ {
		for i := 0; i < nc; i++ {
			var v uint32
			for k := 0; k < (p.depth[i]+7)/8; k++ {
				v = v<<8 | uint32(data[pos])
				pos++
			}
			p.cols[i][e] = int32(v)
		}
	}
	return p
}

// channel is one output channel before colour conversion.
type channel struct {
	pl   *plane
	comp component
	pal  []byte // palette column at 8 bits, indexed by the sample
}

// assemble turns the decoded component planes into the image: palette
// lookup, channel order, upsampling of subsampled components, opacity.
func assemble(h *header, info *jp2Info, planes []*plane, W, H, d int) (*Image, error) {
	var chans []channel
	switch {
	case info.pal != nil:
		maps := info.cmap
		if maps == nil {
			for i := range info.pal.cols {
				maps = append(maps, cmapEntry{comp: 0, typ: 1, col: i})
			}
		}
		for _, m := range maps {
			if m.comp >= len(planes) {
				return nil, errFormat
			}
			ch := channel{pl: planes[m.comp], comp: h.comps[m.comp]}
			if m.typ == 1 {
				if m.col >= len(info.pal.cols) {
					return nil, errFormat
				}
				ch.pal = paletteColumn(info.pal, m.col)
			}
			chans = append(chans, ch)
		}
	default:
		for i, p := range planes {
			chans = append(chans, channel{pl: p, comp: h.comps[i]})
		}
	}
	// Channel roles: colour channels in their association order, then
	// opacity.
	colour := make([]int, 0, len(chans))
	alpha, premul := -1, false
	if len(info.cdef) > 0 {
		byAsoc := map[int]int{}
		for _, e := range info.cdef {
			if e.channel >= len(chans) {
				continue
			}
			switch e.typ {
			case 0:
				if e.asoc >= 1 && e.asoc < 65535 {
					byAsoc[e.asoc] = e.channel
				}
			case 1, 2:
				if alpha < 0 {
					alpha, premul = e.channel, e.typ == 2
				}
			}
		}
		for a := 1; a <= len(chans); a++ {
			if c, ok := byAsoc[a]; ok {
				colour = append(colour, c)
			}
		}
	}
	if len(colour) == 0 {
		for i := range chans {
			if i != alpha {
				colour = append(colour, i)
			}
		}
	}
	space := SpaceUnknown
	switch info.enum {
	case enumGray:
		space = SpaceGray
	case enumSRGB, enumESRGB, enumROMM, enumSYCC:
		space = SpaceRGB
	case enumCMYK:
		space = SpaceCMYK
	}
	if info.icc != nil {
		space = SpaceICC
	}
	img := &Image{Width: W, Height: H, Comps: len(colour), Space: space, ICC: info.icc, Reduced: d, Premultiplied: premul}
	img.Pix = make([]byte, W*H*len(colour))
	gx0, gy0 := ceilShift(ceilDiv(h.x0, h.gdx), d), ceilShift(ceilDiv(h.y0, h.gdy), d)
	line := make([]byte, W)
	for k, ci := range colour {
		for y := 0; y < H; y++ {
			chans[ci].row(h, gx0, gy0, d, y, line)
			o := y*W*len(colour) + k
			for x, v := range line {
				img.Pix[o+x*len(colour)] = v
			}
		}
	}
	if alpha >= 0 {
		img.Alpha = make([]byte, W*H)
		for y := 0; y < H; y++ {
			chans[alpha].row(h, gx0, gy0, d, y, img.Alpha[y*W:y*W+W])
		}
	}
	if info.enum == enumSYCC && img.Comps == 3 {
		syccToRGB(img.Pix)
	}
	return img, nil
}

// row reads output row y of a channel: the component's samples at each
// image position, repeated where the component is subsampled.
func (c channel) row(h *header, gx0, gy0, d, y int, dst []byte) {
	p, comp := c.pl, c.comp
	// Reference-grid row of this output row, then the component sample.
	ry := (gy0 + y) << d * h.gdy
	sy := (ry/comp.dy)>>d - p.y0
	sy = max(0, min(sy, p.h-1))
	src := p.pix[sy*p.w : sy*p.w+p.w]
	for x := range dst {
		rx := (gx0 + x) << d * h.gdx
		sx := (rx/comp.dx)>>d - p.x0
		sx = max(0, min(sx, p.w-1))
		v := src[sx]
		if c.pal != nil {
			v = c.pal[min(int(v), len(c.pal)-1)]
		}
		dst[x] = v
	}
}

// paletteColumn returns a palette column at 8 bits.
func paletteColumn(p *palette, col int) []byte {
	out := make([]byte, p.entries)
	depth := p.depth[col]
	maxv := int64(1)<<depth - 1
	for e, v := range p.cols[col] {
		x := int64(v)
		if p.signed[col] {
			x += 1 << (depth - 1)
		}
		out[e] = byte(max(0, min(255, (x*255+maxv/2)/maxv)))
	}
	return out
}

// syccToRGB converts sYCC samples (chroma offset by half the range) to
// RGB in place.
func syccToRGB(pix []byte) {
	for i := 0; i+2 < len(pix); i += 3 {
		y := float32(pix[i])
		cb := float32(pix[i+1]) - 128
		cr := float32(pix[i+2]) - 128
		pix[i] = clamp8(y + 1.402*cr)
		pix[i+1] = clamp8(y - 0.344136*cb - 0.714136*cr)
		pix[i+2] = clamp8(y + 1.772*cb)
	}
}

func clamp8(v float32) byte {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return byte(v + 0.5)
}
