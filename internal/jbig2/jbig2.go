package jbig2

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/Trace-Arc/sarek_pdf/internal/mq"
)

// Segment types (7.3).
const (
	segSymbolDict      = 0
	segTextInter       = 4
	segTextImm         = 6
	segTextImmLossless = 7
	segPatternDict     = 16
	segHalftoneInter   = 20
	segHalftoneImm     = 22
	segHalftoneImmLL   = 23
	segGenericInter    = 36
	segGenericImm      = 38
	segGenericImmLL    = 39
	segRefineInter     = 40
	segRefineImm       = 42
	segRefineImmLL     = 43
	segPageInfo        = 48
	segEndOfPage       = 49
	segEndOfStripe     = 50
	segEndOfFile       = 51
	segTables          = 53
	unknownLength      = 0xFFFFFFFF
	maxSegments        = 1 << 20
	maxSymbols         = 1 << 20
	maxRegionInstances = 1 << 20
	maxRegionPixels    = 1 << 28
)

// segment is one segment's header, data and what decoding it produced.
type segment struct {
	num  int
	typ  int
	refs []int
	page int
	data []byte

	syms  []*Bitmap  // a symbol dictionary's exported symbols
	table *huffTable // a code table
	pats  []*Bitmap  // a pattern dictionary's patterns

	region *Bitmap // an intermediate region
	info   regionInfo

	// Contexts a symbol dictionary keeps for the next one.
	gbcx, grcx []mq.Context
	sdTemplate int
	sdRefTmpl  int
	retained   bool
}

// regionInfo is the region segment information field (7.4.1).
type regionInfo struct {
	w, h, x, y int
	op         int
}

func readRegionInfo(b []byte) (regionInfo, []byte, error) {
	if len(b) < 17 {
		return regionInfo{}, nil, errFormat
	}
	ri := regionInfo{
		w:  int(binary.BigEndian.Uint32(b)),
		h:  int(binary.BigEndian.Uint32(b[4:])),
		x:  int(int32(binary.BigEndian.Uint32(b[8:]))),
		y:  int(int32(binary.BigEndian.Uint32(b[12:]))),
		op: int(b[16] & 7),
	}
	if b[16]&8 != 0 {
		// A colour-extended region (6.2.7) has a transparent
		// background: in one colour, its foreground is drawn over.
		ri.op = opOr
	}
	if ri.w > 1<<24 || (ri.h > 1<<24 && uint32(ri.h) != unknownLength) {
		return ri, nil, errFormat
	}
	return ri, b[17:], nil
}

// readSegments splits data in the sequential organisation (7.2) into
// segments.
func readSegments(b []byte) ([]*segment, error) {
	var out []*segment
	p := 0
	for p < len(b) {
		if len(out) >= maxSegments || len(b)-p < 11 {
			if len(out) > 0 {
				break // trailing bytes
			}
			return nil, errFormat
		}
		s := &segment{num: int(binary.BigEndian.Uint32(b[p:]))}
		flags := b[p+4]
		s.typ = int(flags & 0x3F)
		p += 5
		count := int(b[p] >> 5)
		if count == 7 {
			if len(b)-p < 4 {
				return nil, errFormat
			}
			count = int(binary.BigEndian.Uint32(b[p:]) & 0x1FFFFFFF)
			if count > maxSegments {
				return nil, errFormat
			}
			p += 4 + (count+8)/8
		} else {
			p++
		}
		size := 1
		if s.num > 65536 {
			size = 4
		} else if s.num > 256 {
			size = 2
		}
		if len(b)-p < count*size {
			return nil, errFormat
		}
		for i := 0; i < count; i++ {
			var r int
			switch size {
			case 1:
				r = int(b[p])
			case 2:
				r = int(binary.BigEndian.Uint16(b[p:]))
			default:
				r = int(binary.BigEndian.Uint32(b[p:]))
			}
			s.refs = append(s.refs, r)
			p += size
		}
		if flags&0x40 != 0 {
			if len(b)-p < 4 {
				return nil, errFormat
			}
			s.page = int(binary.BigEndian.Uint32(b[p:]))
			p += 4
		} else {
			if len(b)-p < 1 {
				return nil, errFormat
			}
			s.page = int(b[p])
			p++
		}
		if len(b)-p < 4 {
			return nil, errFormat
		}
		n := binary.BigEndian.Uint32(b[p:])
		p += 4
		if n == unknownLength {
			if s.typ != segGenericImm && s.typ != segGenericImmLL {
				return nil, errFormat
			}
			end, err := genericEnd(b[p:])
			if err != nil {
				return nil, err
			}
			n = uint32(end)
		}
		if uint64(n) > uint64(len(b)-p) {
			// A truncated last segment keeps what it has.
			n = uint32(len(b) - p)
		}
		s.data = b[p : p+int(n)]
		p += int(n)
		out = append(out, s)
		if s.typ == segEndOfFile {
			break
		}
	}
	return out, nil
}

// genericEnd finds the end of an immediate generic region of unknown
// length (7.2.7): its data ends with a marker and a row count.
func genericEnd(b []byte) (int, error) {
	if len(b) < 18 {
		return 0, errFormat
	}
	marker := []byte{0xFF, 0xAC}
	if b[17]&1 != 0 {
		marker = []byte{0x00, 0x00}
	}
	i := bytes.Index(b[18:], marker)
	if i < 0 || 18+i+2+4 > len(b) {
		return 0, errFormat
	}
	return 18 + i + 2 + 4, nil
}

// page is the page being composed.
type page struct {
	bm       *Bitmap
	defPixel int
	defOp    int
	grows    bool // height unknown: striped, grows as regions arrive
}

// Decode decodes the page a JBIG2 stream holds, with the global
// segments of a JBIG2Globals stream if there are any. Pixels are 1 for
// black. A page larger than maxPixels is refused: the work decoding
// takes is bounded by the page's size.
func Decode(data, globals []byte, maxPixels int) (*Bitmap, error) {
	var segs []*segment
	if len(globals) > 0 {
		g, err := readSegments(globals)
		if err != nil {
			return nil, err
		}
		segs = g
	}
	s, err := readSegments(data)
	if err != nil {
		return nil, err
	}
	return decodeSegments(append(segs, s...), maxPixels)
}

// decodeSegments decodes the first page the segments describe.
func decodeSegments(segs []*segment, maxPixels int) (*Bitmap, error) {
	d := &decoder{byNum: map[int]*segment{}, segs: segs, maxPixels: min(maxPixels, maxPixelsAll)}
	hasPage := false
	for _, sg := range segs {
		d.byNum[sg.num] = sg
		if sg.typ == segPageInfo && !hasPage && len(sg.data) >= 8 {
			hasPage = true
			w, h := int(binary.BigEndian.Uint32(sg.data)), int(binary.BigEndian.Uint32(sg.data[4:]))
			if uint32(h) == unknownLength {
				h = 1 << 16
			}
			if w <= 1<<24 && h <= 1<<24 {
				d.pagePixels = min(w*h, maxPixels)
			}
		}
	}
	if !hasPage {
		return nil, errFormat // nothing would be drawn
	}
	for _, sg := range segs {
		if err := d.segment(sg); err != nil {
			if d.pg != nil && d.pg.bm != nil && err != ErrUnsupported {
				// A damaged segment ends the page with what it has.
				break
			}
			return nil, err
		}
		if sg.typ == segEndOfPage || sg.typ == segEndOfFile {
			break
		}
	}
	if d.pg == nil || d.pg.bm == nil {
		return nil, errFormat
	}
	return d.pg.bm, nil
}

type decoder struct {
	byNum map[int]*segment
	segs  []*segment // in stream order
	pg    *page
	work  int
	// pagePixels is the size the page information declares, known
	// before the global segments are decoded.
	pagePixels int
	maxPixels  int
}

// errBudget ends decoding data that asks for far more work than a page
// of its size takes.
var errBudget = errors.New("jbig2: too much work for the page")

// spend counts work, a unit a pixel decoded or composed: up to a fixed
// amount and four times the page's pixels.
func (d *decoder) spend(n int) error {
	d.work += n
	if n < 0 || d.work > 1<<25+4*d.pagePixels {
		return errBudget
	}
	return nil
}

// referred returns the segments s refers to that are of one of the
// given types.
func (d *decoder) referred(s *segment, types ...int) []*segment {
	var out []*segment
	for _, r := range s.refs {
		t, ok := d.byNum[r]
		if !ok {
			continue
		}
		for _, ty := range types {
			if t.typ == ty {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

func (d *decoder) segment(s *segment) error {
	switch s.typ {
	case segPageInfo:
		return d.pageInfo(s)
	case segEndOfStripe:
		if d.pg != nil && d.pg.grows && len(s.data) >= 4 {
			d.grow(int(binary.BigEndian.Uint32(s.data)) + 1)
		}
		return nil
	case segTables:
		// A malformed table fails the segments that use it.
		s.table, _ = readCodeTable(s.data)
		return nil
	case segSymbolDict:
		return d.symbolDict(s)
	case segPatternDict:
		return d.patternDict(s)
	case segTextInter, segTextImm, segTextImmLossless:
		return d.regionSegment(s, d.textRegion)
	case segHalftoneInter, segHalftoneImm, segHalftoneImmLL:
		return d.regionSegment(s, d.halftoneRegion)
	case segGenericInter, segGenericImm, segGenericImmLL:
		return d.regionSegment(s, d.genericRegion)
	case segRefineInter, segRefineImm, segRefineImmLL:
		return d.regionSegment(s, d.refineRegion)
	}
	return nil
}

func (d *decoder) pageInfo(s *segment) error {
	b := s.data
	if len(b) < 19 {
		return errFormat
	}
	w := binary.BigEndian.Uint32(b)
	h := binary.BigEndian.Uint32(b[4:])
	flags := b[16]
	pg := &page{defPixel: int(flags>>2) & 1, defOp: int(flags>>3) & 3}
	if h == unknownLength {
		pg.grows = true
		h = 0
	}
	if w > 1<<24 || h > 1<<24 || int(w)*int(h) > d.maxPixels {
		return ErrUnsupported
	}
	bm, err := newBitmap(int(w), int(h))
	if err != nil {
		return err
	}
	bm.fill(pg.defPixel)
	pg.bm = bm
	d.pg = pg
	return nil
}

// grow extends a striped page of unknown height to h rows.
func (d *decoder) grow(h int) {
	bm := d.pg.bm
	if h <= bm.H || h > 1<<24 || (h > 0 && bm.W > d.maxPixels/h) {
		return
	}
	extra := make([]byte, (h-bm.H)*bm.Stride)
	if d.pg.defPixel != 0 {
		for i := range extra {
			extra[i] = 0xFF
		}
	}
	bm.Data = append(bm.Data, extra...)
	bm.H = h
}

// regionSegment decodes a region segment and either composes it onto
// the page (immediate regions) or keeps it (intermediate ones).
func (d *decoder) regionSegment(s *segment, decode func(*segment, regionInfo, []byte) (*Bitmap, error)) error {
	ri, rest, err := readRegionInfo(s.data)
	if err != nil {
		return err
	}
	// Regions belong to a page and are bounded by it: arithmetic data
	// can describe any area, however short it is.
	if d.pg == nil {
		return errFormat
	}
	pw, ph := d.pg.bm.W, d.pg.bm.H
	if d.pg.grows {
		ph = max(ph, ri.y+min(ri.h, 1<<16))
	}
	if uint32(ri.h) != unknownLength && ri.w*ri.h > 2*pw*ph+1<<16 {
		return errFormat
	}
	bm, err := decode(s, ri, rest)
	if err != nil {
		return err
	}
	s.info = ri
	switch s.typ {
	case segTextInter, segHalftoneInter, segGenericInter, segRefineInter:
		s.region = bm
		return nil
	}
	if d.pg.grows {
		d.grow(ri.y + bm.H)
	}
	d.pg.bm.compose(bm, ri.x, ri.y, ri.op)
	return nil
}

// genericRegion decodes a generic region segment (7.4.6).
func (d *decoder) genericRegion(s *segment, ri regionInfo, b []byte) (*Bitmap, error) {
	if len(b) < 1 {
		return nil, errFormat
	}
	flags := b[0]
	b = b[1:]
	p := &genericParams{mmr: flags&1 != 0, template: int(flags>>1) & 3, tpgdon: flags&8 != 0, w: ri.w, h: ri.h}
	if flags&0x10 != 0 && !p.mmr {
		if p.template != 0 {
			return nil, errFormat
		}
		p.template = templateExt
	}
	if !p.mmr {
		n := 1
		switch p.template {
		case 0:
			n = 4
		case templateExt:
			n = 12
		}
		if len(b) < 2*n {
			return nil, errFormat
		}
		for i := 0; i < n; i++ {
			q := point{int(int8(b[2*i])), int(int8(b[2*i+1]))}
			if p.template == templateExt {
				p.extAT[i] = q
			} else {
				p.at[i] = q
			}
		}
		b = b[2*n:]
	}
	if uint32(ri.h) == unknownLength {
		// The row count follows the two-byte end marker.
		if len(b) < 6 {
			return nil, errFormat
		}
		p.h = int(binary.BigEndian.Uint32(b[len(b)-4:]))
		b = b[:len(b)-6]
		if p.h > 1<<24 || p.w*p.h > maxRegionPixels {
			return nil, errFormat
		}
	}
	if err := d.spend(p.w * p.h); err != nil {
		return nil, err
	}
	if p.mmr {
		bm, _, err := decodeMMR(b, p.w, p.h)
		return bm, err
	}
	cx := make([]mq.Context, genericContexts[p.template])
	return decodeGeneric(p, mq.NewDecoder(b), cx)
}

// refineRegion decodes a generic refinement region segment (7.4.7).
func (d *decoder) refineRegion(s *segment, ri regionInfo, b []byte) (*Bitmap, error) {
	if len(b) < 1 {
		return nil, errFormat
	}
	flags := b[0]
	b = b[1:]
	p := &refineParams{w: ri.w, h: ri.h, template: int(flags & 1), tpgron: flags&2 != 0}
	if p.template == 0 {
		if len(b) < 4 {
			return nil, errFormat
		}
		p.at = [2]point{{int(int8(b[0])), int(int8(b[1]))}, {int(int8(b[2])), int(int8(b[3]))}}
		b = b[4:]
	}
	// The reference is the intermediate region it refers to, or the page
	// under the region.
	if refs := d.referred(s, segTextInter, segHalftoneInter, segGenericInter, segRefineInter); len(refs) > 0 && refs[0].region != nil {
		p.ref = refs[0].region
	} else {
		if d.pg == nil {
			return nil, errFormat
		}
		ref, err := newBitmap(ri.w, ri.h)
		if err != nil {
			return nil, err
		}
		ref.compose(d.pg.bm, -ri.x, -ri.y, opReplace)
		p.ref = ref
	}
	if err := d.spend(2 * p.w * p.h); err != nil {
		return nil, err
	}
	cx := make([]mq.Context, refineContexts[p.template])
	return decodeRefine(p, mq.NewDecoder(b), cx)
}
