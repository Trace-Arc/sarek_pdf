package pdf

import (
	"bytes"
	"compress/zlib"
	"crypto/md5"
	"strconv"
	"sync"
)

// CompactWriter writes a complete PDF file in the compact form of
// ISO 32000-2 §7.5.7 and §7.5.8: objects other than streams are packed
// into compressed object streams, and the cross-reference table is itself
// a compressed stream. Files with many small objects (fonts, annotations,
// page dictionaries) shrink considerably.
//
// Objects are written as they arrive; only the current object stream
// (at most objStmMax objects) is held in memory.
type CompactWriter struct {
	fw      *FileWriter
	alloc   func() Ref
	entries []xrefOut // by object number

	enc *Encryptor // nil: not encrypted

	stmRef Ref    // object stream being filled
	stmHdr []byte // "num offset" pairs
	stmBuf []byte // the objects
	stmN   int
}

type xrefOut struct {
	typ   uint8  // 1: at a file offset, 2: in an object stream
	field uint64 // offset, or object stream number
	index uint32 // index within the object stream
}

const (
	objStmMax   = 200
	objStmBytes = 64 << 10
)

// NewCompactWriter starts a file with the given header version (at least
// 1.5, which object streams require). alloc hands out object numbers; the
// writer uses it for its object streams and the cross-reference stream.
func NewCompactWriter(w interface{ Write([]byte) (int, error) }, version string, alloc func() Ref) *CompactWriter {
	if version < "1.5" {
		version = "1.5"
	}
	fw := NewFileWriter(w, 0)
	fw.sum = md5.New()
	fw.Raw([]byte("%PDF-" + version + "\n%\xE2\xE3\xCF\xD3\n"))
	return &CompactWriter{fw: fw, alloc: alloc}
}

func (cw *CompactWriter) set(num uint32, e xrefOut) {
	for uint32(len(cw.entries)) <= num {
		cw.entries = append(cw.entries, xrefOut{})
	}
	cw.entries[num] = e
}

// Encrypt makes the writer encrypt everything it writes from now on with
// e, and record the encryption dictionary in the trailer. Call it before
// the first Write.
func (cw *CompactWriter) Encrypt(e *Encryptor) { cw.enc = e }

// Write writes object o as ref. Streams are written directly; any other
// object goes into an object stream.
func (cw *CompactWriter) Write(ref Ref, o Object) {
	if s, ok := o.(*Stream); ok {
		cw.set(ref.Num, xrefOut{typ: 1, field: uint64(cw.fw.Offset())})
		if cw.enc != nil {
			s = cw.enc.Object(s).(*Stream)
		}
		cw.fw.WriteObject(Ref{Num: ref.Num}, s)
		return
	}
	// In an encrypted file the document catalog stays out of object
	// streams: a PDF 1.7 file declares AES-256 in the catalog (its
	// Extensions), and strict readers (Adobe's, Apple's) read that before
	// they can decrypt anything, an encrypted object stream included.
	if d, ok := o.(Dict); ok && cw.enc != nil && d["Type"] == Name("Catalog") {
		cw.set(ref.Num, xrefOut{typ: 1, field: uint64(cw.fw.Offset())})
		cw.fw.WriteObject(ref, cw.enc.Object(o))
		return
	}
	// Objects inside an object stream are not encrypted one by one: the
	// object stream is encrypted as a whole (ISO 32000-2 §7.6.2).
	if cw.stmN == 0 {
		cw.stmRef = cw.alloc()
	}
	cw.stmHdr = strconv.AppendUint(cw.stmHdr, uint64(ref.Num), 10)
	cw.stmHdr = append(cw.stmHdr, ' ')
	cw.stmHdr = strconv.AppendInt(cw.stmHdr, int64(len(cw.stmBuf)), 10)
	cw.stmHdr = append(cw.stmHdr, ' ')
	cw.stmBuf = AppendObject(cw.stmBuf, o)
	cw.stmBuf = append(cw.stmBuf, '\n')
	cw.set(ref.Num, xrefOut{typ: 2, field: uint64(cw.stmRef.Num), index: uint32(cw.stmN)})
	if cw.stmN++; cw.stmN >= objStmMax || len(cw.stmBuf) >= objStmBytes {
		cw.flushStm()
	}
}

func (cw *CompactWriter) flushStm() {
	if cw.stmN == 0 {
		return
	}
	first := len(cw.stmHdr)
	data := append(cw.stmHdr, cw.stmBuf...)
	cw.set(cw.stmRef.Num, xrefOut{typ: 1, field: uint64(cw.fw.Offset())})
	raw := Deflate(data)
	if cw.enc != nil {
		raw = cw.enc.encrypt(raw)
	}
	cw.fw.WriteObject(cw.stmRef, &Stream{Dict: Dict{
		"Type": Name("ObjStm"), "N": Integer(cw.stmN), "First": Integer(first),
		"Filter": Name("FlateDecode"),
	}, Raw: raw})
	cw.stmHdr, cw.stmBuf, cw.stmN = data[:0], cw.stmBuf[:0], 0
}

// Finish writes the cross-reference stream and the file trailer, then
// flushes. trailer carries Root and optionally Info; Size and the
// cross-reference keys are added. When trailer has no ID, the file
// identifier is derived from the bytes written, so identical output
// always carries the identical ID.
func (cw *CompactWriter) Finish(trailer Dict) error {
	cw.flushStm()
	if cw.enc != nil {
		if err := cw.enc.Err(); err != nil {
			return err
		}
		// The encryption dictionary is itself never encrypted, and is not
		// kept in an object stream.
		ref := cw.alloc()
		cw.set(ref.Num, xrefOut{typ: 1, field: uint64(cw.fw.Offset())})
		cw.fw.WriteObject(ref, cw.enc.Dict())
		trailer["Encrypt"] = ref
	}
	xref := cw.alloc()
	cw.set(xref.Num, xrefOut{typ: 1, field: uint64(cw.fw.Offset())})

	var maxField uint64
	for _, e := range cw.entries {
		maxField = max(maxField, e.field)
	}
	w2 := 1
	for maxField >= 1<<(8*w2) {
		w2++
	}
	data := make([]byte, 0, len(cw.entries)*(3+w2))
	for i, e := range cw.entries {
		typ, field, third := e.typ, e.field, uint64(e.index)
		if i == 0 || typ == 0 {
			typ, field, third = 0, 0, 0xFFFF // free; object 0 heads the free list
		}
		data = append(data, typ)
		for k := w2 - 1; k >= 0; k-- {
			data = append(data, byte(field>>(8*k)))
		}
		data = append(data, byte(third>>8), byte(third))
	}
	d := Dict{}
	for k, v := range trailer {
		d[k] = v
	}
	if _, ok := d["ID"]; !ok {
		id := String(cw.fw.sum.Sum(nil))
		d["ID"] = Array{id, id}
	}
	d["Type"] = Name("XRef")
	d["Size"] = Integer(len(cw.entries))
	d["W"] = Array{Integer(1), Integer(w2), Integer(2)}
	d["Filter"] = Name("FlateDecode")
	start := cw.fw.Offset()
	cw.fw.WriteObject(xref, &Stream{Dict: d, Raw: Deflate(data)})
	cw.fw.Raw([]byte("startxref\n" + strconv.FormatInt(start, 10) + "\n%%EOF\n"))
	return cw.fw.Flush()
}

// Sum returns the MD5 of the bytes written so far.
func (cw *CompactWriter) Sum() []byte { return cw.fw.sum.Sum(nil) }

var zlibWriters = sync.Pool{New: func() any {
	w, _ := zlib.NewWriterLevel(nil, zlib.DefaultCompression)
	return w
}}

// Deflate compresses b for the FlateDecode filter (ISO 32000-2 §7.4.4).
func Deflate(b []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(b)/3 + 64)
	zw := zlibWriters.Get().(*zlib.Writer)
	zw.Reset(&out)
	zw.Write(b)
	zw.Close()
	zlibWriters.Put(zw)
	return out.Bytes()
}
