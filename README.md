# sarek_pdf

High-performance, dependency-free PDF extraction for Go, Python and .NET.

* **Text, paragraphs, headings, lists** in reading order (1, 2, 3+ columns, RTL, CJK)
* **OCR fallback** for scanned pages (pluggable engine; OCR text is always marked as OCR)
* **Tables** with structure (ruled grids incl. merged cells, borderless and rule-delimited tables),
  including tables **continued across pages** (linked, merged on export, repeated headers removed)
* **Formulas**: display and inline mathematics rebuilt from glyph geometry (fractions, roots,
  sub/superscripts, large operators with limits, equation numbers) → LaTeX, MathML and native
  Word equations; superscripts/subscripts in ordinary text (x², H₂O, footnote marks)
* **Drawings** (vector paths → SVG / DOCX) and **images** (JPEG pass-through, PNG)
* **Search** (plain / regex / whole-word) with match rectangles, **highlighting** (incremental update)
* **Page extraction**, page count, metadata, outline/bookmarks
* **Attachments**: embedded files, file attachment annotations and associated files listed and
  read; files attached when a document is saved
* **Export** to **DOCX**, **Markdown** and **XML**
* PDF 1.0–2.0 structures: xref streams, object streams, hybrid files, broken-xref repair,
  encryption (RC4 40/128, AES-128, AES-256 R5/R6)
* **Generation**: lay out paragraphs, styled text and tables into new PDF pages, or append
  them to an existing PDF: line breaking, justification, orphans and widows, tables whose rows
  move or split across pages with repeated header rows; images (JPEG embedded without
  recompression, PNG with transparency, photo orientation applied); right-to-left and mixed text,
  Arabic, the Indic scripts, Thai and Lao shaped with embedded TrueType fonts; streamed page by page;
  optionally **tagged** for accessibility (`WithTags`): headings, paragraphs, lists, tables with
  header cells and figures with alternative text in a structure tree, decoration marked as such
* Optional, **constrained** language-model correction — off by default, with a guard that
  rejects any change that is not a local extraction repair (zero hallucination)

> **Architecture:** diagrams of the layers, the extraction pipeline and every public
> interface are in **[docs/architecture.md](docs/architecture.md)**.
>
> **Rules:** the project's binding requirements are in [CONSTITUTION.md](CONSTITUTION.md).

## Getting started

### Go

Requires Go 1.22+. There are no other dependencies.

```bash
go get github.com/Trace-Arc/sarek_pdf
```

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
	"github.com/Trace-Arc/sarek_pdf/export/docx"
	"github.com/Trace-Arc/sarek_pdf/model"
)

func main() {
	ctx := context.Background()

	doc, err := sarekpdf.Open("report.pdf") // or OpenBytes, OpenReader, OpenReaderAt, OpenURL
	if err != nil {
		log.Fatal(err)
	}
	defer doc.Close()
	fmt.Println("pages:", doc.NumPages())

	// Headings and paragraphs in reading order.
	headings, _ := doc.Headings(ctx)
	for _, h := range headings {
		fmt.Printf("H%d %s (page %d)\n", h.Level, h.Text, h.Page)
	}
	paras, _ := doc.Paragraphs(ctx)
	for _, p := range paras {
		fmt.Printf("p%d [%s] %s\n", p.Page, p.Paragraph.Role, p.Paragraph.Text())
	}

	// Search, then write a copy with the hits highlighted.
	hits, _ := doc.Search(ctx, "revenue", sarekpdf.SearchOptions{})
	hl, _ := os.Create("highlighted.pdf")
	defer hl.Close()
	if err := doc.WriteHighlighted(hl, sarekpdf.HighlightMatches(hits, model.Color{})); err != nil {
		log.Fatal(err)
	}

	// Full structure (paragraphs, tables, drawings, images); export to DOCX
	// (markdown.Write works the same way for GitHub-flavoured Markdown).
	res, err := doc.Extract(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, page := range res.Pages {
		for _, b := range page.Blocks {
			if t, ok := b.(*model.Table); ok {
				fmt.Println("table:", t.Grid())
			}
		}
	}
	out, _ := os.Create("report.docx")
	defer out.Close()
	if err := docx.Write(out, res, docx.Options{}); err != nil {
		log.Fatal(err)
	}
}
```

A `*Document` is safe for concurrent use. Pages are extracted by a bounded worker pool
(`WithWorkers`) and cached (`WithPageCache(false)` for one-pass streaming).

#### Generating documents

```go
regular, _ := os.ReadFile("NotoSans-Regular.ttf")
font, _ := sarekpdf.LoadFont(regular)

f := sarekpdf.NewFlow(sarekpdf.Style{Fonts: []*sarekpdf.Font{font}, Size: 10})
f.Text(f.Block(f.Root(), sarekpdf.Style{Size: 16, Margin: sarekpdf.Edges{Bottom: 8}}), "Inspection report")
f.Text(f.Block(f.Root(), sarekpdf.Style{Align: sarekpdf.AlignJustify}), "Paragraphs wrap and paginate…")

cell := sarekpdf.Style{Padding: sarekpdf.Edges{Top: 3, Right: 4, Bottom: 3, Left: 4},
	Border: sarekpdf.Border{Width: sarekpdf.Edges{Bottom: 0.5}}}
tb := f.Table(f.Root(), sarekpdf.Style{}, sarekpdf.Points(40), sarekpdf.AutoWidth)
head := f.HeaderRow(tb, sarekpdf.Style{}) // repeated on every page the table continues on
f.Text(f.Cell(head, cell), "No")
f.Text(f.Cell(head, cell), "Finding")
row := f.Row(tb, sarekpdf.Style{})
f.Text(f.Cell(row, cell), "1")
f.Text(f.Cell(row, cell), "Surface finish within tolerance.")

out, _ := os.Create("report.pdf")
defer out.Close()
pages, err := sarekpdf.WriteFlow(ctx, out, f, sarekpdf.PageLayout{
	Width: sarekpdf.A4Width, Height: sarekpdf.A4Height,
	Margin: sarekpdf.Edges{Top: 56, Right: 50, Bottom: 56, Left: 50},
})
```

Images go in a flow with `f.Image(parent, img, style, width, height)` (`img` from
`sarekpdf.LoadImage`), or on any page with `Canvas.DrawImage`. `Editor.AddFlow` appends the
same content to an existing PDF being edited. A complete example, with page numbers,
photographs and an Arabic paragraph, is in `examples/flow`.

#### Rendering pages to images

```go
doc, _ := sarekpdf.Open("drawing.pdf")
img, err := doc.RenderPage(ctx, 1, sarekpdf.RenderOptions{
	Scale:        4,    // pixels per point: 288 dpi
	MaxPixels:    8000, // the longest side, the scale reduced to fit
	MinLineWidth: 1.5,  // hairlines stay visible on large sheets
	Annotations:  true,
})
if err != nil {
	return err
}
out, _ := os.Create("page-1.png")
defer out.Close()
err = img.WritePNG(out) // or img.Image() for an *image.RGBA
```

Pages are drawn with exact-area anti-aliasing, in RGB on white. Text is drawn from the fonts
a PDF embeds: TrueType, OpenType, CFF (name-keyed and CID-keyed), Type 1 (including multiple
master instances) and Type 3. Fonts a PDF does not embed are drawn with the fonts given in
`RenderOptions.Fonts` (sans-serif, serif and monospaced, in four styles), each glyph stretched
to the width the PDF gives it; without them such text is left out. Images are decoded in
every PDF image format: raw samples, JPEG, JPEG 2000 (only the resolution levels the page
needs), JBIG2 and CCITT fax. Blend modes, soft masks and transparency groups (isolated,
non-isolated and knockout, composited as a whole at their opacity) are applied. Overprinting is
shown in PDF/X documents, as readers show it (`RenderOptions.Overprint` turns it on or off for
every document), and a page whose `UserUnit` enlarges its units is drawn at its true size. Form
fields that come without an appearance (or all text and choice fields, when the form asks
readers to build them) are drawn from their values: text, multiline, comb and password fields,
combo and list boxes, check boxes, radio buttons and push-buttons, with their borders and
backgrounds. What a page
has that cannot be drawn (an image that could not be decoded, text with no font to draw it)
is listed in `PageImage.Omitted`. Large images are read a row at a time and averaged down to
the size they are shown at, so a page costs about its own pixels in memory. Rendering pages
of one document at once is safe.

### Python

Build the native library once (needs Go 1.22+ and a C compiler). The binding itself
uses only the Python standard library:

```bash
git clone https://github.com/Trace-Arc/sarek_pdf && cd sarek_pdf
make lib                                   # → build/libsarekpdf.dylib (.so on Linux, .dll on Windows)
export SAREK_PDF_LIB=$PWD/build/libsarekpdf.dylib
export PYTHONPATH=$PWD/bindings/python
```

```python
from sarek_pdf import Document

with Document.open("report.pdf") as doc:          # also Document.from_bytes(data) and http(s) URLs
    print("pages:", doc.page_count)

    for h in doc.headings():
        print("  " * (h["level"] - 1) + h["text"], f"(page {h['page']})")

    for p in doc.paragraphs(pages="1-3"):
        print(p["page"], p["source"], p["text"][:80])   # source: "text-layer" or "ocr"

    for f in doc.formulas():                     # LaTeX, MathML and plain text
        print(f["page"], f["number"], f["latex"])

    for hit in doc.search("revenue"):
        print("found on page", hit["page"], hit["rects"])

    doc.highlight("revenue", "highlighted.pdf")
    doc.extract_pages("1-2", "first-two-pages.pdf")
    doc.save_docx("report.docx")
    md = doc.to_markdown()                       # GitHub-flavoured Markdown
    xml = doc.to_xml()
```

A `Document` can be shared between threads.

### CLI

```bash
go install github.com/Trace-Arc/sarek_pdf/cmd/sarekpdf@latest
sarekpdf info report.pdf
sarekpdf convert -f docx -o report.docx report.pdf
sarekpdf convert -f md   -o report.md   report.pdf          # images → report_assets/
sarekpdf convert -f xml  -o report.xml  https://example.com/report.pdf
sarekpdf search -q "revenue" report.pdf
sarekpdf highlight -q "revenue" -o highlighted.pdf report.pdf
sarekpdf pages -p 1-3,7 -o subset.pdf report.pdf
sarekpdf headings report.pdf
```

### .NET

Uses the same native library (C ABI documented in [capi/main.go](capi/main.go)):

```csharp
using var doc = SarekPdf.Document.Open("report.pdf");   // bindings/dotnet
foreach (var hit in doc.Search("revenue")) Console.WriteLine($"{hit.Page} {hit.Source}");
File.WriteAllBytes("report.docx", doc.ToDocx());
```

## Quality and speed

Measured against MuPDF 1.28.6 (`mutool draw -F txt`, used only as a local benchmark) on an
Apple M-series machine; word recall/precision against Apple PDFKit:

| Workload | MuPDF | sarek_pdf full analysis, 1 core | text-only, 1 core | full, all cores |
|---|---|---|---|---|
| 72 Latin-script documents | 1.67 s · 99.5 % / 99.3 % | 1.73 s · 99.2 % / 99.8 % | 1.39 s | 0.77 s |
| 1,000-page document | 0.31 s · 8 MB | 0.28 s · 28 MB | 0.27 s | 0.06 s |
| 1,794 real-world PDFs (robustness) | 12.6 s · 0 failures | 11.2 s · 0 failures | 10.2 s | — |

Where the texts differ from PDFKit, sarek_pdf is often the one that is right: it recovers
ligatures missing from Word PDFs (e.g. "Fictional" instead of "Fic onal"), removes glyphs drawn
twice (CAD labels, fake bold) and keeps right-to-left text in reading order. MuPDF is ahead on
Japanese/Korean fonts without Unicode maps (see limitations) and on CAD-heavy pages under full
analysis. Formulas, tables and document structure are only produced by sarek_pdf.

### Modes

* **Full analysis (default)**: tables, drawings, images, formulas, headings, columns.
* **Text only** (`WithTextOnly(true)`, CLI `-text-only`, Python `text_only=True`): skips vector
  graphics, images, tables, drawings and formulas for maximum speed; reading order, paragraphs,
  headings, right-to-left text and running headers/footers are kept, and no text is lost.
* **Streaming** (`Document.Stream`, used by the CLI): pages are extracted in parallel and handed
  over in order while only a window of pages is kept in memory; running headers/footers and tables
  continued across pages are still recognised within the window. The exporters have page-by-page
  writers (`markdown.NewWriter`, `xmlexport.NewWriter`, `docx.NewWriter`).

## Formulas

Mathematics in born-digital PDFs (LaTeX, Word equations, …) is rebuilt from the positions of
its glyphs and of the rules drawn as fraction and radical bars, so nothing is guessed:

| PDF content | Result |
|---|---|
| Displayed formula | `model.Formula` block with a structure tree (`Root`), `LaTeX()`, `MathML()`, `Text()` and equation `Number` |
| Inline fraction or root in a sentence | kept in place in the paragraph as an inline formula (`Run.Formula`) |
| Other inline math (math fonts, symbols) | `Run.Math`; scripts as `Run.Script` |
| Superscript / subscript text | `Span.Script` / `Run.Script` (x², H₂O, footnote markers) |

Exports: Markdown `$$…$$` / `$…$` (with `\tag{n}`), DOCX native editable equations (OMML)
and `w:vertAlign` for scripts, XML `<formula>` with `<latex>`, `<text>` and MathML.

On "Attention Is All You Need" (arXiv:1706.03762) all six displayed formulas and the inline
fractions/roots are recovered, e.g. `\mathrm{Attention}(Q,K,V) = \mathrm{softmax}(\frac{QK^{T}}{\sqrt{d_{k}}})V`.
No formulas were reported on the 1,800 non-mathematical test documents.

Limits: matrices and multi-line alignments are output row by row; a line that starts with prose
("where …") stays text.

### Formulas in scanned pages

Formulas in page images are recognised by a pluggable `ocr.FormulaEngine`. The included engine
(`ocr/mathocr`, build tag `onnx`) runs **PP-DocLayoutV3** (Apache-2.0) to find formula regions and
**Pix2Text-MFR 1.5** (MIT) to transcribe them into LaTeX, on ONNX Runtime (MIT).

```bash
mkdir formula-models && cd formula-models
curl -L -o layout.onnx https://huggingface.co/alex-dinh/PP-DocLayoutV3-ONNX/resolve/main/PP-DocLayoutV3.onnx
for f in encoder_model.onnx decoder_model.onnx tokenizer.json; do
  curl -L -O https://huggingface.co/breezedeus/pix2text-mfr-1.5/resolve/main/$f
done
cd .. && make cli-ocr ORT_DIR=/path/to/onnxruntime
build/sarekpdf convert -f md -o out.md -ocr-models /path/to/paddleocr-onnx -formula-models formula-models scan.pdf
```

```go
mathEng, _ := mathocr.New(mathocr.FromDir("formula-models"))
doc, _ := sarekpdf.Open("scan.pdf", sarekpdf.WithOCR(textEng, ocr.Auto), sarekpdf.WithFormulaOCR(mathEng))
```

```python
doc = Document.open("scan.pdf", ocr={"models": "paddleocr-onnx", "formulas": "formula-models"})
```

Recognition models can be wrong, so their output is handled conservatively:

* every recognised formula is `Source = OCR` with a `Confidence`, and its LaTeX is kept verbatim
  (`Formula.Raw`, whitespace-normalised only); XML marks it `source="ocr"`, Markdown adds a
  comment with the confidence, DOCX uses the "OCR Text" style;
* formulas below `WithFormulaMinConfidence` (default 0.6) are not used — the text OCR of that
  region is kept and the drop is reported in `Page.OCR.Errors`;
* only displayed formulas are taken from the formula engine; inline math in scanned text stays
  with the text OCR;
* the text-OCR lines a formula covers are replaced (no duplicates); its equation number comes from
  the text OCR.

On a 200 dpi scan of the paper's pages 4–5, all four displayed formulas were recognised exactly,
with equation numbers (1) and (2), at ≈ 4–5 s per page on CPU (text and formula OCR together).

## OCR fallback for scanned pages

OCR is a pluggable module (`ocr.Engine`). The included engine runs PaddleOCR PP-OCRv5
models (Apache-2.0) on ONNX Runtime (MIT) and is compiled with the `onnx` build tag.

```bash
# 1. ONNX Runtime: download a release from github.com/microsoft/onnxruntime/releases
# 2. Models: huggingface.co/monkt/paddleocr-onnx (detection/v5 + languages/<lang>)
make cli-ocr ORT_DIR=/path/to/onnxruntime       # or: make lib-ocr for Python/.NET
build/sarekpdf convert -f docx -o out.docx -ocr-models /path/to/paddleocr-onnx scan.pdf
```

```go
eng, err := paddle.New(paddle.FromDir("/path/to/paddleocr-onnx", "english")) // or "latin", "eslav", …
doc, err := sarekpdf.Open("scan.pdf", sarekpdf.WithOCR(eng, ocr.Auto))
```

```python
doc = Document.open("scan.pdf", ocr={"models": "/path/to/paddleocr-onnx", "lang": "english"})
```

In `ocr.Auto` mode OCR runs only on pages without a usable text layer. **OCR output is
always labelled**:

| Output | How OCR text is marked |
|---|---|
| Go model | `Span.Source == model.SourceOCR`, `Span.Confidence`; `Paragraph.Source()`; `Page.OCR` (engine, reason, mean confidence, errors) |
| Text | `[page N: text recognised by OCR (engine), mean confidence 99.2%; not from the PDF text layer]` |
| XML | `<page ocr="true">`, `<ocr engine reason lines confidence/>`, `source="ocr" confidence="…"` on paragraphs and spans |
| DOCX | "OCR Text" paragraph style (orange bar) and a Word comment per OCR page |
| Markdown | a `> page N: text recognised by OCR …` notice before the page |
| Search / JSON | `Match.Source`, `"source": "ocr"` |

Scanned pages processed **without** an OCR engine are flagged `Page.NoTextLayer` and
announced in text output, so missing text is never silent. Lines below the confidence
threshold (`WithOCRMinConfidence`, default 0.5) are dropped and reported in `Page.OCR.Errors`.

## Language-model correction (optional)

The model is a replaceable module behind `llm.Engine` (one method). Engines included:

* `correct/llm/openai` — any OpenAI-compatible server, e.g. llama.cpp's `llama-server` (MIT). Pure Go.
* `correct/llm/llamacpp` — in-process llama.cpp via cgo, build tag `llamacpp`.

```go
eng := openai.New("http://127.0.0.1:8080/v1", "qwen3-1.7b")
doc, _ := sarekpdf.Open("scan.pdf", sarekpdf.WithCorrector(&llm.Corrector{Engine: eng, Concurrency: 4}))
```

Every proposal passes `correct.Verify`: words may only be merged, split, or changed by known
extraction artefacts (case, diacritics, hyphens, ligatures, `rn↔m`, `cl↔d`, `vv↔w`, `I↔l`);
digits must be identical; no word may be added, removed or reordered. Rejected proposals keep
the original text, and `Paragraph.Original` always holds the uncorrected text.

Recommended permissively licensed models (check the license of the exact checkpoint you use):

| Model | Size | License | Notes |
|---|---|---|---|
| Qwen3-1.7B | 1.7 B | Apache-2.0 | good default; fast on CPU (Q4_K_M ≈ 1.1 GB) |
| Qwen2.5-1.5B-Instruct | 1.5 B | Apache-2.0 | (note: Qwen2.5-**3B** is *not* Apache-2.0) |
| Phi-4-mini-instruct | 3.8 B | MIT | higher accuracy, slower |
| SmolLM2-1.7B-Instruct | 1.7 B | Apache-2.0 | smallest footprint |

Gemma and Llama models carry custom licenses and are not recommended under the constitution.

## Known limitations

* CJK fonts that are bare CID-keyed CFF with **no** ToUnicode map (some Japanese/Korean PDFs)
  cannot be decoded exactly without Adobe's CID tables, which are BSD-licensed and therefore
  not shipped. Such characters are emitted as U+FFFD. Callers may supply tables at runtime with
  `WithCIDToUnicode` after checking their license. Embedded TrueType/OpenType fonts are decoded
  from the font's own `cmap`. Such pages can also be OCR'd with `ocr.Always`.
* OCR handles upright pages; rotated scans need the optional orientation model (not yet wired in).
* The cgo llama.cpp engine is written against the 2025 llama.cpp C API and must be compiled
  against a pinned llama.cpp version.
* A transparency group larger than 96 MB of pixels is drawn straight onto the page rather than
  composited apart. Text in composite fonts whose encoding is a predefined CJK CMap other than
  Identity (not shipped, as above) is drawn from its Unicode text with the fallback fonts.
  ICC-based colours are converted through the profile's alternate colour space, and CMYK without
  a profile.

## Development

```bash
make test                         # go vet + go test -race ./...
make fuzz                         # 60 s fuzzing of the parser/extractor
make bench
make test-ocr ORT_DIR=…           # real OCR test; needs SAREK_OCR_MODELS and SAREK_SCAN
```

qpdf (Apache-2.0) is used by some tests as an external oracle; those tests skip when it is
not installed. It is never linked or shipped.

## License

[MIT](LICENSE). Third-party notices for the Go runtime and optional components are in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
