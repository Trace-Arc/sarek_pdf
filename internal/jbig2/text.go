package jbig2

import (
	"encoding/binary"

	"github.com/Trace-Arc/sarek_pdf/internal/mq"
)

// Reference corners of a text region (7.4.3.1.1).
const (
	cornerBottomLeft = iota
	cornerTopLeft
	cornerBottomRight
	cornerTopRight
)

// textParams are the parameters of the text region decoding procedure
// (6.4.2).
type textParams struct {
	spend      func(int) error
	w, h       int
	numInst    int
	strips     int
	refcorner  int
	transposed bool
	op         int
	defPixel   int
	dsOffset   int
	refine     bool
	rtemplate  int
	rat        [2]point
	syms       []*Bitmap
}

// textCoder reads the coded fields of a text region (6.4.6 to 6.4.11),
// arithmetic or Huffman coded.
type textCoder interface {
	stripT() (int, error)
	firstS() (int, error)
	// nextS is false at the end of a strip.
	nextS() (int, bool, error)
	instT() (int, error)
	symbolID() (int, error)
	refined() (bool, error)
	// refinement decodes a refined instance of bitmap ref.
	refinement(ref *Bitmap, p *textParams) (*Bitmap, error)
}

// refineInstance decodes a symbol instance's refinement (6.4.11, Table
// 12).
func refineInstance(ref *Bitmap, rdw, rdh, rdx, rdy int, p *textParams, dec *mq.Decoder, cx []mq.Context) (*Bitmap, error) {
	w, h := ref.W+rdw, ref.H+rdh
	if w < 0 || h < 0 || w > 1<<16 || h > 1<<16 {
		return nil, errFormat
	}
	if err := p.spend(2 * w * h); err != nil {
		return nil, err
	}
	return decodeRefine(&refineParams{w: w, h: h, template: p.rtemplate,
		ref: ref, dx: rdw>>1 + rdx, dy: rdh>>1 + rdy, at: p.rat}, dec, cx)
}

// arithText reads arithmetic-coded fields with the integer decoders of
// Annex A.
type arithText struct {
	dec  *mq.Decoder
	td   *textDecoders
	grcx []mq.Context
}

func (a *arithText) value(d *intDecoder) (int, error) {
	v, ok := d.decode(a.dec)
	if !ok {
		return 0, errFormat
	}
	return v, nil
}

func (a *arithText) stripT() (int, error) { return a.value(&a.td.iadt) }
func (a *arithText) firstS() (int, error) { return a.value(&a.td.iafs) }

func (a *arithText) nextS() (int, bool, error) {
	v, ok := a.td.iads.decode(a.dec)
	return v, ok, nil
}

func (a *arithText) instT() (int, error) {
	v, _ := a.td.iait.decode(a.dec)
	return v, nil
}

func (a *arithText) symbolID() (int, error) { return a.td.iaid.decode(a.dec), nil }

func (a *arithText) refined() (bool, error) {
	v, _ := a.td.iari.decode(a.dec)
	return v != 0, nil
}

func (a *arithText) refinement(ref *Bitmap, p *textParams) (*Bitmap, error) {
	rdw, _ := a.td.iardw.decode(a.dec)
	rdh, _ := a.td.iardh.decode(a.dec)
	rdx, _ := a.td.iardx.decode(a.dec)
	rdy, _ := a.td.iardy.decode(a.dec)
	return refineInstance(ref, rdw, rdh, rdx, rdy, p, a.dec, a.grcx)
}

// huffText reads Huffman-coded fields (Annex B). A refined instance's
// bitmap is arithmetic coded in the bytes its size field gives.
type huffText struct {
	r                                     *bitReader
	fs, ds, dt, rdw, rdh, rdx, rdy, rsize *huffTable
	ids                                   *huffTable // nil: IDs are idBits-bit numbers
	idBits, logStrips                     int
	grcx                                  []mq.Context
}

func (h *huffText) stripT() (int, error) { return h.dt.value(h.r) }
func (h *huffText) firstS() (int, error) { return h.fs.value(h.r) }

func (h *huffText) nextS() (int, bool, error) { return h.ds.decode(h.r) }

func (h *huffText) instT() (int, error) {
	v, err := h.r.bits(h.logStrips)
	return int(v), err
}

func (h *huffText) symbolID() (int, error) {
	if h.ids != nil {
		return h.ids.value(h.r)
	}
	v, err := h.r.bits(h.idBits)
	return int(v), err
}

func (h *huffText) refined() (bool, error) {
	v, err := h.r.bit()
	return v != 0, err
}

func (h *huffText) refinement(ref *Bitmap, p *textParams) (*Bitmap, error) {
	var v [5]int
	for i, t := range [5]*huffTable{h.rdw, h.rdh, h.rdx, h.rdy, h.rsize} {
		var err error
		if v[i], err = t.value(h.r); err != nil {
			return nil, err
		}
	}
	data, err := h.bitmapData(v[4])
	if err != nil {
		return nil, err
	}
	return refineInstance(ref, v[0], v[1], v[2], v[3], p, mq.NewDecoder(data), h.grcx)
}

// bitmapData returns the n bytes of a coded bitmap that start at the
// next byte boundary, and moves past them.
func (h *huffText) bitmapData(n int) ([]byte, error) {
	h.r.align()
	off := h.r.offset()
	if err := h.r.skip(n); err != nil {
		return nil, err
	}
	return h.r.b[off : off+n], nil
}

// decodeText runs the text region decoding procedure (6.4.5).
func decodeText(p *textParams, c textCoder) (*Bitmap, error) {
	bm, err := newBitmap(p.w, p.h)
	if err != nil {
		return nil, err
	}
	bm.fill(p.defPixel)
	v, err := c.stripT()
	if err != nil {
		return nil, err
	}
	stript := -v * p.strips
	firsts := 0
	for n := 0; n < p.numInst; {
		dt, err := c.stripT()
		if err != nil {
			return nil, err
		}
		stript += dt * p.strips
		first := true
		curs := 0
		for {
			if first {
				dfs, err := c.firstS()
				if err != nil {
					return nil, err
				}
				firsts += dfs
				curs = firsts
				first = false
			} else {
				ids, ok, err := c.nextS()
				if err != nil {
					return nil, err
				}
				if !ok {
					break // end of the strip
				}
				curs += ids + p.dsOffset
			}
			if n >= maxRegionInstances {
				return nil, errFormat
			}
			if err := p.spend(64); err != nil {
				return nil, err
			}
			curt := 0
			if p.strips != 1 {
				if curt, err = c.instT(); err != nil {
					return nil, err
				}
			}
			t := stript + curt
			id, err := c.symbolID()
			if err != nil {
				return nil, err
			}
			if id < 0 || id >= len(p.syms) {
				return nil, errFormat
			}
			ib := p.syms[id]
			if p.refine {
				ri, err := c.refined()
				if err != nil {
					return nil, err
				}
				if ri {
					if ib, err = c.refinement(ib, p); err != nil {
						return nil, err
					}
				}
			}
			wi, hi := ib.W, ib.H
			right := p.refcorner == cornerTopRight || p.refcorner == cornerBottomRight
			bottom := p.refcorner == cornerBottomLeft || p.refcorner == cornerBottomRight
			if !p.transposed && right {
				curs += wi - 1
			} else if p.transposed && bottom {
				curs += hi - 1
			}
			s := curs
			var x, y int
			if !p.transposed {
				x, y = s, t
				if right {
					x = s - wi + 1
				}
				if bottom {
					y = t - hi + 1
				}
			} else {
				x, y = t, s
				if right {
					x = t - wi + 1
				}
				if bottom {
					y = s - hi + 1
				}
			}
			bm.compose(ib, x, y, p.op)
			if !p.transposed && !right {
				curs += wi - 1
			} else if p.transposed && !bottom {
				curs += hi - 1
			}
			n++
		}
	}
	return bm, nil
}

// tableChooser hands out a segment's Huffman tables: standard ones by
// number, user-supplied ones from the code table segments it refers to,
// in the order it refers to them (7.4.2.1.6, 7.4.3.1.6).
type tableChooser struct {
	custom []*huffTable
}

func (d *decoder) tableChooser(s *segment) *tableChooser {
	c := &tableChooser{}
	for _, t := range d.referred(s, segTables) {
		if t.table != nil {
			c.custom = append(c.custom, t.table)
		}
	}
	return c
}

// pick returns standard table std[sel], or the next user-supplied table
// when sel is 3.
func (c *tableChooser) pick(sel int, std ...int) (*huffTable, error) {
	if sel == 3 {
		if len(c.custom) == 0 {
			return nil, errFormat
		}
		t := c.custom[0]
		c.custom = c.custom[1:]
		return t, nil
	}
	if sel >= len(std) {
		return nil, errFormat
	}
	return stdTables[std[sel]], nil
}

// textRegion decodes a text region segment (7.4.3).
func (d *decoder) textRegion(s *segment, ri regionInfo, b []byte) (*Bitmap, error) {
	if len(b) < 2 {
		return nil, errFormat
	}
	flags := binary.BigEndian.Uint16(b)
	b = b[2:]
	huff := flags&1 != 0
	p := &textParams{spend: d.spend, w: ri.w, h: ri.h,
		refine:     flags&2 != 0,
		strips:     1 << uint(flags>>2&3),
		refcorner:  int(flags>>4) & 3,
		transposed: flags&0x40 != 0,
		op:         int(flags>>7) & 3,
		defPixel:   int(flags>>9) & 1,
		dsOffset:   int(flags>>10) & 0x1F,
		rtemplate:  int(flags>>15) & 1,
	}
	if p.dsOffset >= 16 {
		p.dsOffset -= 32
	}
	var hflags uint16
	if huff {
		if len(b) < 2 {
			return nil, errFormat
		}
		hflags = binary.BigEndian.Uint16(b)
		b = b[2:]
	}
	if p.refine && p.rtemplate == 0 {
		at, rest, err := readAT(b, 2)
		if err != nil {
			return nil, err
		}
		p.rat, b = [2]point{at[0], at[1]}, rest
	}
	if len(b) < 4 {
		return nil, errFormat
	}
	p.numInst = int(binary.BigEndian.Uint32(b))
	b = b[4:]
	if p.numInst > maxRegionInstances {
		return nil, errFormat
	}
	dicts := d.referred(s, segSymbolDict)
	if len(dicts) == 0 {
		// A region that names no dictionary draws with those decoded
		// before it.
		for _, sd := range d.segs {
			if sd.typ == segSymbolDict && sd.num < s.num {
				dicts = append(dicts, sd)
			}
		}
	}
	for _, sd := range dicts {
		p.syms = append(p.syms, sd.syms...)
		if len(p.syms) > maxSymbols {
			return nil, errFormat
		}
	}
	var grcx []mq.Context
	if p.refine {
		grcx = make([]mq.Context, refineContexts[p.rtemplate])
	}
	if !huff {
		td := &textDecoders{iaid: newIDDecoder(codeLen(len(p.syms)))}
		return decodeText(p, &arithText{dec: mq.NewDecoder(b), td: td, grcx: grcx})
	}
	tc := d.tableChooser(s)
	h := &huffText{r: &bitReader{b: b}, logStrips: int(flags>>2) & 3, grcx: grcx}
	var err error
	sel := func(shift int) int { return int(hflags>>uint(shift)) & 3 }
	if h.fs, err = tc.pick(sel(0), 6, 7); err != nil {
		return nil, err
	}
	if h.ds, err = tc.pick(sel(2), 8, 9, 10); err != nil {
		return nil, err
	}
	if h.dt, err = tc.pick(sel(4), 11, 12, 13); err != nil {
		return nil, err
	}
	for i, t := range []**huffTable{&h.rdw, &h.rdh, &h.rdx, &h.rdy} {
		if *t, err = tc.pick(sel(6+2*i), 14, 15); err != nil {
			return nil, err
		}
	}
	if h.rsize, err = tc.pick(int(hflags>>14&1)*3, 1); err != nil {
		return nil, err
	}
	if h.ids, err = readSymbolCodes(h.r, len(p.syms)); err != nil {
		return nil, err
	}
	return decodeText(p, h)
}
