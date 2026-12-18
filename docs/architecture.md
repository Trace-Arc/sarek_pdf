# sarek_pdf architecture

This document describes how sarek_pdf is structured, how a page flows through the
pipeline, and the public interfaces each package exposes. The binding rules that
shape these choices are in [CONSTITUTION.md](../CONSTITUTION.md).

- [1. Layers and packages](#1-layers-and-packages)
- [2. Page extraction pipeline](#2-page-extraction-pipeline)
- [3. Public interfaces](#3-public-interfaces)
- [4. Pluggable modules (OCR and language model)](#4-pluggable-modules-ocr-and-language-model)
- [5. Concurrency model](#5-concurrency-model)
- [6. Cross-language interface (C ABI)](#6-cross-language-interface-c-abi)

---

## 1. Layers and packages

Dependencies point downwards only. Everything under `internal/` is an implementation
detail; applications use the root package `sarekpdf`, `model`, the exporters and the
pluggable modules.

```mermaid
flowchart TB
    subgraph Hosts["Host applications"]
        GOAPP["Go application"]
        PY["Python<br/>bindings/python (ctypes)"]
        NET[".NET<br/>bindings/dotnet (P/Invoke)"]
        CLI["cmd/sarekpdf (CLI)"]
    end

    CAPI["capi<br/>C ABI: libsarekpdf.so / .dylib / .dll"]

    subgraph Public["Public Go API"]
        ROOT["sarekpdf (root)<br/>Open* · Document · Extract · Search<br/>Headings · Outline · WriteHighlighted · ExtractPages<br/>RenderPage"]
        MODEL["model<br/>Document · Page · Block · Paragraph<br/>Table · Drawing · Image · Span · Source"]
        DOCX["export/docx"]
        XML["export/xmlexport"]
        MD["export/markdown"]
    end

    subgraph Plug["Pluggable modules (interfaces)"]
        OCRI["ocr<br/>Engine interface · Mode"]
        PADDLE["ocr/paddle<br/>PaddleOCR on ONNX Runtime<br/>(build tag onnx)"]
        MATHOCR["ocr/mathocr<br/>PP-DocLayoutV3 + Pix2Text-MFR<br/>formulas in images (build tag onnx)"]
        CORR["correct<br/>Corrector · Verify · Rules"]
        LLM["correct/llm<br/>Engine interface · Corrector"]
        OAI["correct/llm/openai<br/>OpenAI-compatible HTTP"]
        LCPP["correct/llm/llamacpp<br/>in-process llama.cpp<br/>(build tag llamacpp)"]
    end

    subgraph Internal["internal/ (implementation)"]
        LAYOUT["layout<br/>fragments · lines · XY-cut columns<br/>paragraphs · headings · tables<br/>formulas · drawings · bidi · OCR lines"]
        CONTENT["content<br/>content-stream interpreter<br/>glyphs · paths · image placements"]
        FONT["font<br/>encodings · CMaps · ToUnicode<br/>TrueType cmap · widths"]
        IMAGES["images<br/>JPEG/PNG export<br/>rasterise for OCR"]
        CODECS["jpx · jbig2 · ccitt · mq<br/>JPEG 2000 · JBIG2 · CCITT G3/G4<br/>arithmetic decoder"]
        TEXTNORM["textnorm<br/>ligatures · CJK/Arabic<br/>compatibility forms"]
        PDF["pdf<br/>lexer · parser · xref/objstm · repair<br/>filters · RC4/AES · writer"]
        ORT["ort<br/>ONNX Runtime binding<br/>(build tag onnx)"]
        TYPESET["typeset (generation)<br/>styled tree · line breaking · bidi<br/>tables · images · streaming pagination"]
        IMGENC["imgenc (generation)<br/>JPEG pass-through · PNG predictors<br/>soft masks · Exif orientation"]
        SFNT["sfnt · shape · bidi (generation)<br/>TrueType subsetting · OpenType Layout<br/>Arabic joining · UAX #9"]
        RENDER["render (rendering)<br/>painting interpreter · colour spaces<br/>glyph outlines · images · shadings · patterns"]
        RASTER["raster (rendering)<br/>anti-aliased coverage · strokes · dashes<br/>clip masks · blend modes · group layers · PNG"]
        CFF["cff · type1 (rendering)<br/>CFF and Type 1 font programs<br/>Type 2 and Type 1 charstrings"]
    end

    GOAPP --> ROOT
    CLI --> ROOT
    PY --> CAPI
    NET --> CAPI
    CAPI --> ROOT
    CAPI --> DOCX
    CAPI --> XML
    CAPI --> MD

    ROOT --> MODEL
    DOCX --> MODEL
    XML --> MODEL
    MD --> MODEL
    ROOT --> OCRI
    ROOT --> CORR
    PADDLE -. implements .-> OCRI
    MATHOCR -. implements .-> OCRI
    LLM -. implements .-> CORR
    OAI -. implements .-> LLM
    LCPP -. implements .-> LLM

    ROOT --> LAYOUT
    ROOT --> CONTENT
    ROOT --> IMAGES
    LAYOUT --> MODEL
    LAYOUT --> TEXTNORM
    CONTENT --> FONT
    CONTENT --> PDF
    FONT --> PDF
    IMAGES --> PDF
    IMAGES --> CODECS
    ROOT --> TYPESET
    ROOT --> IMGENC
    ROOT --> SFNT
    IMGENC --> PDF
    ROOT --> RENDER
    RENDER --> RASTER
    RENDER --> FONT
    RENDER --> SFNT
    RENDER --> CFF
    RENDER --> IMAGES
    RENDER --> CODECS
    RENDER --> PDF
    MATHOCR --> ORT
```

| Package | Responsibility |
|---|---|
| `internal/pdf` | Zero-copy lexer and parser (decimals parsed exactly, so a rewrite reproduces them), cross-reference tables and streams, object streams, hybrid files, automatic repair of broken files, stream filters (Flate, LZW, ASCII85, ASCIIHex, RunLength, predictors), standard security handler (RC4, AES-128, AES-256 R5/R6), object writer for incremental updates and page extraction, compact writer (object streams, cross-reference stream) for complete rewrites. |
| `internal/font` | Simple and composite fonts: standard encodings, `Differences`, ToUnicode and CID CMaps, Unicode recovery from embedded TrueType/OpenType `cmap` tables, glyph widths. |
| `internal/content` | Executes content streams (text, paths, images, form XObjects, inline images) into positioned glyphs, vector paths and image placements in display coordinates. |
| `internal/layout` | Turns glyphs into words, lines and paragraphs; recursive XY-cut reading order (any number of columns); headings, lists, alignment; ruled, rule-delimited and borderless tables; formula recognition from glyph geometry (display and inline); super/subscripts; vector drawings; right-to-left reordering; layout of OCR lines. |
| `internal/typeset` | PDF generation, layout core: a flat tree of styled elements, text and tables is laid out into pages of positioned text runs and boxes. Block flow with collapsing margins, padding, borders and backgrounds (split boxes lose their border at the break), white space processing, line breaking at UAX #14 opportunities, paragraph direction and line reordering by the Unicode Bidirectional Algorithm (UAX #9), alignment and justification, text-indent, tab stops, page breaks with orphans, widows and forced breaks. Tables in the separated borders model: columns in points, percent or sized by content, column spans, right-to-left column order, vertical alignment, rows that move to the next page or split between lines when taller than a page, header rows repeated on every page. Text is measured through a `Face` interface (shaped widths, cached per word). Streams one page at a time; a warm layout allocates a constant few bytes whatever the document length. |
| `internal/bidi` | The Unicode Bidirectional Algorithm (UAX #9) for one paragraph on one line: explicit embeddings, overrides and isolates, weak and neutral types, paired brackets, line levels and visual order. Tables generated from the Unicode Character Database (`gen_tables.go`); checked against all 91,707 cases of `BidiCharacterTest.txt` (a sample is in `testdata`). |
| `internal/imgenc` | Raster images for embedding: JPEG files kept as they are (DCTDecode; frame header, Adobe colour transform and Exif orientation read; metadata segments dropped), PNG files whose samples PDF takes directly kept compressed (FlateDecode with PNG predictors, indexed colour, colour-key transparency), others decoded to 8-bit gray or RGB with a soft mask for transparency. Bounded sizes; fuzzed. |
| `internal/shape` | Script rules of shaping: Arabic joining types and forms, Arabic presentation forms and lam-alef ligatures for fonts without substitution rules; the Indic syllabic and positional categories and the vowel signs written in parts. Tables generated from the Unicode Character Database (`gen_tables.go`). |
| `internal/sfnt` | TrueType font files for embedding, and OpenType Layout (GSUB, GPOS, GDEF, the `kern` table) for shaping: table directory (single fonts and `.ttc` collections), `cmap` formats 4 and 12, metrics, names, `OS/2` embedding permissions, and subsetting that keeps glyph indices (composite components followed). For rendering, glyph outlines (simple and composite) from fonts embedded in PDF files, which often lack the tables an installed font has, and `cmap` lookup by platform and encoding (formats 0, 4, 6 and 12). Bounds-checked and fuzzed. |
| `internal/render` | Page rendering: interprets a page's content (ISO 32000-2 §8, §9) and paints it with `internal/raster`. Graphics state, paths, clipping (including text clipping modes), every colour space (Device, CalGray/CalRGB, ICCBased by its alternate, Lab, Indexed, Separation, DeviceN) with sampled, exponential, stitching and PostScript calculator functions; text with embedded TrueType outlines (simple and composite glyphs, `cmap` and `CIDToGIDMap` lookup), CFF and Type 1 outlines (glyphs by the encoding's names, the program's built-in encoding or CID, `.notdef` for a code without a glyph), Type 3 glyph procedures, and caller-supplied fallback fonts stretched to the PDF's widths for fonts not embedded; images of every bit depth with Decode arrays, soft masks (pre-blended ones un-blended from their Matte colour, §11.6.5.3), stencil, explicit and colour-key masks, JPEG, JPEG 2000, JBIG2 and CCITT, read a row at a time and averaged down to the size shown, axis-aligned images snapped outwards to whole pixels; axial, radial, function and mesh shadings; tiling and shading patterns; form XObjects; blend modes and luminosity and alpha soft masks (the mask's group drawn on its own canvas, at a lower resolution when very large); transparency groups drawn on a layer of their own and composited as a whole when their opacity, blend mode or soft mask applies to them as a whole, when they are knockout groups, or when they are isolated and blend within (§11.4); JPEG 2000 images decoded at the resolution shown, with the image dictionary's colour space or the file's own and the file's opacity channel for SMaskInData; overprinting simulated in PDF/X documents or on request (§8.6.7, §11.7.4.3: DeviceCMYK in overprint mode 1 keeps the colourants it sets to zero, Separation and DeviceN set only the process colourants they name and lay spot inks over what is beneath), the colourants under a pixel taken back from its RGB; pages drawn at their true size when UserUnit enlarges their units; optional content; annotation appearances, and appearances built for form fields that have none or when the form sets NeedAppearances (§12.7.4.3: the value laid out in the default appearance string's font, size and colour, by quadding, wrapped in multiline fields, one character a cell in comb fields, hidden in password fields; combo boxes showing the chosen option's text, list boxes with the selection highlighted; check box, radio and push-button marks and captions; MK backgrounds and borders, rotation); a standard font without widths advanced by its program's own. Bounded operators, nesting, tiles, images and mesh sizes; fuzzed. |
| `internal/cff` | Compact Font Format programs (version 1), as PDF files embed them (FontFile3 `/Type1C`, `/CIDFontType0C`) and as OpenType fonts with PostScript outlines carry them: INDEX and DICT structures, name-keyed fonts with their charset and built-in encoding, CID-keyed fonts with FDArray, FDSelect and per-dictionary font matrices; glyph outlines from Type 2 charstrings (hints skipped with the stems counted, flex, subroutines, the arithmetic and storage operators, accented characters). Bounded stack, nesting and operator counts; fuzzed. |
| `internal/type1` | Type 1 font programs (FontFile): clear text and the eexec-encrypted part in binary, hexadecimal or PFB segments; FontMatrix, the built-in encoding, Subrs and CharStrings; glyph outlines from Type 1 charstrings with flex and hint replacement through the standard other subroutines, accented characters, and multiple master blending at the font's WeightVector. Bounded and fuzzed. |
| `internal/raster` | Scan conversion: exact-area anti-aliased coverage per cell (non-zero and even-odd), curve flattening, a stroker that traces each subpath as one outline (butt, round and square caps; miter, round and bevel joins; dashes, with those outside the visible area skipped), a minimum device line width, rectangular and mask clips, an RGB canvas with opacity, per-pixel shaders, backdrop-dependent colours for overprinting and the separable and non-separable blend modes, layers for transparency groups (isolated, non-isolated with the backdrop removed again, knockout) composited at an opacity, blend mode and soft mask, and a streaming PNG writer. |
| `internal/images` | Image export (JPEG and JPEG 2000 data as embedded, PNG for raw samples, CCITT and JBIG2), rasterisation of page images for OCR. |
| `internal/jpx` | JPEG 2000 decoding (ISO/IEC 15444-1): bare codestreams and the JP2 format (colour specification, palette, component mapping, channel definitions with opacity); tiles, every progression order and progression order changes, precincts, packed packet headers, SOP and EPH markers, every code-block style, region-of-interest shifts, the reversible 5-3 and irreversible 9-7 transforms and component transforms, subsampled components. Decodes only the resolution levels a caller needs and lowers the resolution to stay within a memory bound; a truncated codestream keeps what arrived. Bounded; fuzzed. |
| `internal/jbig2` | JBIG2 decoding (ITU-T T.88) as PDF embeds it, with global segments: generic regions (arithmetic with every template, the extended template and typical prediction, or MMR), refinement regions with typical prediction, symbol dictionaries and text regions in both arithmetic and Huffman coding (the standard tables, code table segments, run-coded symbol IDs, collective bitmaps MMR-coded or stored, refinement and aggregation; strips, reference corners, transposition), pattern dictionaries and halftone regions, page composition and striped pages. Bounded; fuzzed. |
| `internal/ccitt` | CCITT Group 3 and Group 4 fax decoding (ITU-T T.4, T.6), for CCITTFaxDecode and JBIG2's MMR coding. |
| `internal/mq` | The adaptive binary arithmetic decoder JPEG 2000 and JBIG2 share. |
| `internal/textnorm` | Deterministic normalisation tables (generated from the Unicode Character Database). |
| `sarekpdf` (root) | Public API: opening, parallel extraction, page cache, search, headings, outline, highlighting, page extraction, page rendering (`RenderPage`), OCR and correction orchestration. |
| `model` | Plain-data result types shared by all exporters and bindings. |
| `export/docx`, `export/xmlexport`, `export/markdown` | Writers for DOCX, XML and Markdown. |
| `ocr`, `ocr/paddle`, `ocr/mathocr` | OCR module interfaces (`Engine` for text, `FormulaEngine` for formulas in images) and their ONNX engines. |
| `internal/ort` | Minimal ONNX Runtime binding for multi-input models (build tag `onnx`). |
| `correct`, `correct/llm/...` | Correction interface, zero-hallucination guard and language-model engines. |
| `capi`, `bindings/*`, `cmd/sarekpdf` | C ABI, Python and .NET bindings, command-line tool. |

---

## 2. Page extraction pipeline

`Document.Extract` distributes pages over a bounded worker pool. Each page runs the
pipeline below independently; results are cached per page.

```mermaid
sequenceDiagram
    autonumber
    participant App as Application
    participant Doc as sarekpdf.Document
    participant Pool as Worker pool
    participant CI as content.Interpreter
    participant OCR as ocr.Engine (optional)
    participant LA as layout.Analyze
    participant COR as correct.Corrector (optional)

    App->>Doc: Extract(ctx, pages...)
    Doc->>Pool: one job per page (WithWorkers)
    loop every page, in parallel
        Pool->>CI: RunPage(page)
        CI-->>Pool: glyphs, paths, image placements
        alt no usable text layer and OCR configured
            Pool->>OCR: Recognize(page image)
            OCR-->>Pool: text lines + confidence
            Note over Pool: lines mapped to page coordinates,<br/>marked Source = OCR
        else scanned page without OCR engine
            Note over Pool: Page.NoTextLayer = true
        end
        Pool->>LA: Analyze(glyphs, paths, images, OCR lines)
        LA-->>Pool: blocks in reading order
        opt corrector configured
            Pool->>COR: Correct(paragraph texts)
            COR-->>Pool: proposals
            Note over Pool: correct.Verify accepts only local repairs,<br/>original kept in Paragraph.Original
        end
    end
    Pool-->>Doc: pages
    Doc->>Doc: mark running headers and footers
    Doc->>Doc: link tables continued across pages
    Doc-->>App: *model.Document
```

Layout steps inside `layout.Analyze`:

```mermaid
flowchart LR
    G["glyphs"] --> F["fragments<br/>(words and runs on a baseline)"]
    O["OCR lines"] --> F
    P["paths"] --> T["ruled and rule-delimited tables"]
    F --> T
    P --> D["drawings<br/>(clustered paths + labels)"]
    F --> D
    T --> X["XY-cut reading order<br/>columns, bands, borderless tables"]
    D --> X
    I["images"] --> X
    F --> X
    X --> L["lines → bidi reorder"]
    L --> PA["paragraphs, headings, lists, alignment"]
    PA --> B["ordered blocks"]
```

---

## 3. Public interfaces

### 3.1 Root package `sarekpdf`

```mermaid
classDiagram
    direction LR
    class Document {
        +NumPages() int
        +Version() string
        +Encrypted() bool
        +PageSize(n int) (w, h float64, err)
        +Metadata() model.Metadata
        +Outline() []model.OutlineItem
        +Attachments() []Attachment
        +Page(ctx, n int) (*model.Page, error)
        +Extract(ctx, pages ...int) (*model.Document, error)
        +Stream(ctx, pages []int, fn func(*model.Page) error) error
        +Text(ctx, pages ...int) (string, error)
        +Paragraphs(ctx, pages ...int) ([]ParagraphRef, error)
        +Headings(ctx, pages ...int) ([]Heading, error)
        +Search(ctx, query string, SearchOptions) ([]Match, error)
        +WriteHighlighted(w io.Writer, []Highlight) error
        +ExtractPages(w io.Writer, pages []int) error
        +RenderPage(ctx, n int, RenderOptions) (*PageImage, error)
        +Edit() *Editor
        +Close() error
    }
    class Editor {
        +PageCount() int
        +Page(n int) (*EditPage, error)
        +AddPage(width, height float64) (*EditPage, error)
        +AddFlow(ctx, *Flow, PageLayout) (int, error)
        +RemoveAnnotations(match func(Annotation) bool)
        +Attach(NewAttachment) error
        +Save(ctx, w io.Writer, ...SaveOption) error
    }
    class Attachment {
        +Name, Description, MIME string
        +Size, Page int
        +Created, Modified, Relationship string
        +Data() ([]byte, error)
    }
    class Encryption {
        +UserPassword string
        +OwnerPassword string
        +Permissions Permission
        +Rand io.Reader
    }
    class EditPage {
        +Number() int
        +Size() (width, height float64)
        +Draw(Overlay) error
        +DrawCanvas(*Canvas) error
        +AddNote(Note) (NoteRef, error)
        +AddLink(Link) error
    }
    class Note {
        +At model.Point
        +Contents, Author, Subject, Name string
        +Color model.Color
        +Opacity float64
        +Icon NoteIcon
        +Open, Locked bool
        +Created, Modified time.Time
        +ReplyTo NoteRef
    }
    class Link {
        +Rect model.Rect
        +URL string
        +Page int
        +At model.Point
    }
    class Canvas {
        +Save() / Restore()
        +Transform / Translate / Scale / Rotate
        +SetStrokeColor / SetFillColor(model.Color)
        +SetLineWidth / SetLineCap / SetLineJoin / SetMiterLimit / SetDash
        +SetOpacity(stroke, fill float64)
        +MoveTo / LineTo / CurveTo / QuadTo / ClosePath
        +Rect / RoundedRect / Ellipse / Circle / Arc / Polyline / Polygon
        +Stroke() / Fill(FillRule) / FillStroke(FillRule) / Clip(FillRule)
        +SetFont(size float64, fonts ...*Font)
        +SetTextDirection(TextDirection)
        +FillText(x, y float64, s string)
        +DrawImage(*Image, x, y, w, h float64)
        +MeasureText(s string) float64
        +Overlay() (Overlay, error)
        +Err() error
    }
    class Flow {
        +NewFlow(Style) *Flow
        +Root() Node
        +Block(parent Node, Style) Node
        +Span(parent Node, Style) Node
        +Text(parent Node, s string)
        +Table(parent Node, Style, ...ColumnWidth) Node
        +Image(parent Node, *Image, Style, w, h float64) Node
        +Row / HeaderRow(table Node, Style) Node
        +Cell(row Node, Style) Node
        +Track(n Node)
        +Err() error
    }
    class Style {
        +Fonts []*Font
        +Size, LineHeight float64
        +Color, Background *model.Color
        +Align TextAlign
        +Direction TextDirection
        +WhiteSpace WhiteSpace
        +OverflowWrap OverflowWrap
        +Margin, Padding Edges
        +Border Border
        +Indent float64
        +PageBreakBefore, PageBreakAfter, KeepTogether bool
        +Orphans, Widows int
        +ColSpan int
        +VerticalAlign VerticalAlign
        +CellSpacing float64
        +Role Role
        +Alt, Lang string
    }
    class PageLayout {
        +Width, Height float64
        +Margin Edges
        +Decorate func(page int, c *Canvas)
        +Located func(n Node, page int, box model.Rect)
    }
    class Generation {
        <<functions>>
        +WriteFlow(ctx, w io.Writer, *Flow, PageLayout, ...SaveOption) (int, error)
        +WithTags(Tags) SaveOption
    }
    class Image {
        <<immutable>>
        +LoadImage(data) (*Image, error)
        +NewImage(image.Image) (*Image, error)
        +LoadImageScaled(data, maxSide) (*Image, error)
        +Size() (width, height int)
    }
    class Font {
        <<immutable>>
        +LoadFont(data) (*Font, error)
        +LoadFontAt(data, index) (*Font, error)
        +Name() string
        +Has(r rune) bool
    }
    class Overlay {
        +Ops []byte
        +Fonts map[string]StandardFont
        +Opacity map[string]Opacity
    }
    class Annotation {
        +Page int
        +Subtype, Title, Subject string
        +Name, Contents string
    }
    class Opening {
        <<functions>>
        +Open(path, ...Option) (*Document, error)
        +OpenBytes(data, ...Option) (*Document, error)
        +OpenReader(io.Reader, ...Option) (*Document, error)
        +OpenReaderAt(io.ReaderAt, size, ...Option) (*Document, error)
        +OpenURL(ctx, url, ...Option) (*Document, error)
        +ParsePageRanges(spec string, n int) ([]int, error)
        +HighlightMatches([]Match, model.Color) []Highlight
    }
    class Option {
        <<func(*config)>>
        WithPassword(string)
        WithWorkers(int)
        WithTables(bool) / WithDrawings(bool)
        WithImages(bool) / WithImageData(bool)
        WithPageCache(bool) / WithNormalization(bool)
        WithMaxSize(int64) / WithHTTPClient(*http.Client)
        WithCIDToUnicode(collection, cmap)
        WithOCR(ocr.Engine, ocr.Mode)
        WithOCRMinConfidence(float64)
        WithTextOnly(bool)
        WithFormulaOCR(ocr.FormulaEngine)
        WithCorrector(correct.Corrector)
        WithCorrectTables(bool)
    }
    class SearchOptions {
        +CaseSensitive bool
        +WholeWord bool
        +Regexp bool
        +Pages []int
        +MaxResults int
    }
    class Match {
        +Page int
        +Text string
        +Rects []model.Rect
        +Source model.Source
    }
    class Highlight {
        +Page int
        +Rects []model.Rect
        +Color model.Color
        +Note string
        +Author string
    }
    class Heading {
        +Level int
        +Text string
        +Page int
        +BBox model.Rect
    }
    class ParagraphRef {
        +Page int
        +Paragraph *model.Paragraph
    }
    class RenderOptions {
        +Scale float64
        +MaxPixels int
        +MinLineWidth float64
        +Annotations bool
        +Fonts *FallbackFonts
    }
    class FallbackFonts {
        +Sans, Serif, Mono [4]*Font
    }
    class PageImage {
        +Width, Height int
        +Scale float64
        +Omitted []string
        +WritePNG(w io.Writer) error
        +Image() *image.RGBA
        +RGB() []byte
    }
    Opening ..> Document : creates
    Opening ..> Option : accepts
    Document ..> SearchOptions
    Document ..> Match : returns
    Document ..> Highlight : accepts
    Document ..> Heading : returns
    Document ..> ParagraphRef : returns
    Document ..> RenderOptions : accepts
    Document ..> PageImage : renders
    RenderOptions ..> FallbackFonts
    FallbackFonts ..> Font
    Document ..> Editor : creates
    Editor ..> EditPage : returns
    Editor ..> Annotation : offers to match
    EditPage ..> Overlay : accepts
    EditPage ..> Canvas : accepts
    Canvas ..> Overlay : produces
    Canvas ..> Font : uses
    EditPage ..> Note : accepts
    EditPage ..> Link : accepts
    Editor ..> Encryption : WithEncryption
    Editor ..> Flow : AddFlow
    Generation ..> Flow : writes
    Generation ..> PageLayout
    Flow ..> Style
    Flow ..> Font : uses
    Flow ..> Image : places
    Canvas ..> Image : draws
    PageLayout ..> Canvas : Decorate
```

`Editor` writes a complete new file and never changes the `Document` or its
bytes. Only objects the new file still uses are copied, in a deterministic
order, with numbers written exactly as read. Each `Overlay` is painted as its
own form XObject in display space (top-left origin, y down, rotation and crop
box applied), after the page's own content has been enclosed in a measured,
balanced `q … Q`, so neither can disturb the other. Output uses object streams
and a cross-reference stream (`internal/pdf.CompactWriter`).

`Canvas` is the drawing interface over `Overlay`: colours, line styles, dashes,
opacity, transformations, paths and shapes (rounded rectangles, ellipses, arcs
as cubic Béziers within 0.03 % of the true circle), filling, stroking and
clipping, in the same display space. Style applies when a path is painted;
transformations and `Save`/`Restore` must come between paths. Errors are sticky
and reported by `Overlay`.

`AddNote` writes a sticky note (text annotation) with its pop-up, its own drawn
icon (so every reader shows the same one), Unicode author and contents, optional
dates, opacity, lock flags and replies (`IRT`/`RT`). The icon's top-left corner
is anchored at the given point and stays upright and unscaled on rotated or
zoomed pages. `AddLink` writes a link to a URL (non-ASCII percent-encoded as
UTF-8) or to a point on any page of the edited document, added pages included.
Notes written this way are found again by `RemoveAnnotations`.

Text: a `Font` is a TrueType font (`.ttf`, or one font of a `.ttc`), parsed once
by `internal/sfnt` and shared freely. `Canvas.SetFont` takes a fallback chain;
`FillText` picks, per character, the first font that has it, and draws
glyph indices with each font's own advances. At `Save` every font used is
embedded once per document as a Type 0 font (Identity-H) over a CIDFontType2
whose CIDs are glyph indices, with a subset font program (only the glyphs
used, plus composite components; glyph indices unchanged, unused glyphs
empty) and a ToUnicode CMap, so text extracts back exactly. Text is put in display order by
the Unicode Bidirectional Algorithm (`internal/bidi`, UAX #9 for one line: base
direction automatic or set with `SetTextDirection`, mirrored brackets in
right-to-left runs). Each run of one font, direction and script is shaped in
logical order: Arabic letters get their joining forms (`internal/shape`, The
Unicode Standard §9.2), then the font's GSUB features apply in stages (ccmp,
locl; isol, fina, medi, init; rlig; calt, liga, clig) and its GPOS features
(kern, dist, mark, mkmk), with the `kern` table when GPOS has no kerning for the
script (`internal/sfnt`: OpenType Layout, all GSUB lookup types but alternates,
GPOS single, pair, mark-to-base, mark-to-ligature, mark-to-mark and contextual
positioning). Fonts without Arabic substitution rules use the Arabic
presentation forms; marks the font does not position are centred on their
base. Right-to-left runs are then reversed for drawing; every glyph is placed
exactly, with `TJ` adjustments and the text rise (`Ts`) for marks above or
below the baseline. Each distinct pair of glyph and text gets its own character ID
(the glyph index for the first, IDs past the last glyph for others, sent to
the glyph by a CIDToGIDMap), so a glyph shared by different characters, such
as the medial forms of Arabic and Persian yeh or a mirrored bracket, still
extracts as each of them. Ligatures map to all their characters; in
right-to-left runs, glyph texts and marks are written so that reversing the
line, as extraction does, gives reading order.

The Indic scripts (Devanagari, Bengali, Gurmukhi, Gujarati, Oriya, Tamil,
Telugu, Kannada, Malayalam; `indic.go`) are shaped as the OpenType script
development specifications describe, with the Unicode Indic categories:
text is cut into syllables (a sign with no base goes on a dotted circle);
vowel signs written in parts are split; in each syllable the base consonant
is found, from the end, as the first consonant without a below-base,
post-base or pre-base form the font makes (`sfnt.WouldSubstitute`); an
initial Ra and virama that the font turns into a reph, or a reph encoded on
its own (Malayalam), is set aside; consonants before the base are marked
for half forms (not after a virama and ZWNJ), those after it for their
forms, and pre-base vowel signs go first. The basic forms apply one feature
at a time (nukt, akhn, rphf, rkrf, pref, blwf, abvf, half, pstf, vatu,
cjct), each to the glyphs marked for it; then pre-base vowel signs and
pre-base forms move after the last virama left standing before the base,
and the reph after the base, its below-base forms or its post-base forms as
the script places it; then the presentation forms (init, pres, abvs, blws,
psts, haln; calt, clig) and positioning (kern, dist, abvm, blwm, mark,
mkmk). Fonts with only the older script tags (deva, beng, ...) are shaped
the same way. Thai and Lao (`thai.go`) need only SARA AM drawn as its ring
and AA, the ring before the tone marks, and the font's marks.

Text of reordered scripts: left-to-right runs are written in buffer order.
A syllable (or, in other scripts, a cluster of glyphs whose characters
overlap) whose glyphs do not spell its text in order gives all of it to its
first glyph, and readers are given it in an ActualText span (ISO 32000-2
§14.9.4) around its glyphs; a glyph that draws part of a character another
carries (the dots of an Arabic letter drawn apart, SARA AM's ring) has an
empty ToUnicode entry, which the extractor reads as no text, and the word
runs on over it. Checked against an independent shaping engine on the Noto
fonts of the eleven scripts: the same glyphs at the same positions for every
word tried but two with a joiner, which is not drawn; 220,000 random strings
read back exactly. Line breaking (`internal/typeset`) breaks Thai and Lao,
which separate no words, before leading vowels and, when a stretch is still
too long, between characters, never before a mark or a vowel written after
its consonant (no dictionary is used).

Not yet handled: cursive attachment (GPOS type 3, used by Nastaliq fonts);
marks attached inside a ligature (vowelled "الله") extract after the
ligature. Scripts whose shaping is not implemented yet (Syriac, Sinhala,
Tibetan, Myanmar, Khmer and others) are refused with an error; CFF-outline
fonts are reported as unsupported; fonts whose licence forbids embedding are
refused, and those that forbid subsetting are embedded whole.

Generation: a `Flow` is document content built as a tree: blocks, spans
for styling part of a paragraph, text, and tables of rows and cells. Text
properties (fonts with fallbacks, size, line height, colour, alignment,
direction, white space) are inherited when left unset; box properties
(margins, padding, borders, background, indent, page breaks, orphans and
widows) apply to their element. The flow becomes a `typeset.Tree` as it is
built, each list of fonts a `Face` that measures words by shaping them as
`FillText` does. `WriteFlow` lays the tree out with `internal/typeset` and
writes each page as soon as it is laid out: boxes are painted, then each
text run is drawn by the canvas text path in its direction (justification
widens the spaces through `TJ` adjustments), then `PageLayout.Decorate`
draws headers, footers or page numbers. Character IDs are given as glyphs
first appear, so a page's content stream is final when written; the fonts
follow the last page. Memory is bounded by one page plus the fonts' glyph
sets. Images are blocks of their own (in a block or a cell), shrunk to
fit their container's width and the page's height with their
proportions kept, and moved to the next page rather than split.
With `WithTags`, `WriteFlow` writes a tagged PDF (ISO 32000-2 §14.7,
§14.8): each element becomes a structure element by its `Style.Role` or
its kind (tables, rows, header and body cells, figures with their `Alt`
text, blocks as paragraphs or divisions; spans only when given a role),
its text runs and images are wrapped in marked-content sequences whose
identifiers the page's parent tree entry maps back to the element, and
backgrounds, borders, `Decorate` output and header rows repeated on later
pages are marked as artifacts. Elements are made when their first content
is painted and ordered among their siblings by the order of the flow's
nodes, so the structure is in reading order whatever the painting order.
The catalog gets `MarkInfo`, the structure tree root, `Lang`, and the
title with `DisplayDocTitle`.
`Editor.AddFlow` lays out the same way onto pages appended to an
edited document. `Flow.Track` marks elements whose boxes
`PageLayout.Located` reports, page by page, so callers can link to them
or from them (for example from a marker on a drawing to a table row).
`OverflowWrap: WrapAnywhere` lets a word too long for its line break
between characters (never before a mark), so addresses stay in their
cell. Every word given to a flow extracts back from the output
(tested), and output is deterministic. Generating dense A4 pages of
justified text takes about 0.6 ms and 115 allocations a page; a test
enforces the allocation budget. Not yet supported: images within lines
of text, links and underlines in flows, hyphenation, and cells spanning
rows.

Images: an `Image` is loaded once (`LoadImage` for JPEG and PNG files,
`NewImage` for decoded pixels) and embedded once per document however
often it is drawn; image XObjects are written in a reproducible order.
`Canvas.DrawImage` maps the image's unit square onto a rectangle in
display space through a matrix that also applies the Exif orientation, so
photographs stored sideways appear upright. JPEG data is embedded without
recompression and without its metadata (Exif, which may hold a location,
comments, colour profiles); `Size` reports the displayed size.
`LoadImageScaled` reduces an image larger than a given size before it is
embedded (averaging the pixels it covers; JPEG stays JPEG and keeps its
orientation), for thumbnails, and reads GIF files.

`WithEncryption` saves with AES-256 (standard security handler, revision 6):
a random file key, unlocked by the user and the owner password (a random owner
password when none is given), permissions protected by `Perms`, metadata
encrypted. `internal/pdf.Encryptor` encrypts each stream and each object
stream as a whole; the encryption dictionary and cross-reference stream stay
unencrypted, as required. PDF 1.7 output declares the matching extension
level. Passwords are limited to printable ASCII until SASLprep (Unicode
normalisation) is implemented, so a password is never prepared differently
from how a reader prepares it.

### 3.2 Result model (`model`)

```mermaid
classDiagram
    direction TB
    class Document {
        +Version string
        +Metadata Metadata
        +Outline []OutlineItem
        +Pages []*Page
        +Text() string
        +TextWithNotices() string
    }
    class Page {
        +Number int
        +Width, Height float64
        +Blocks []Block
        +OCR *OCRInfo
        +NoTextLayer bool
        +Text() string
        +Paragraphs(withTables bool) []*Paragraph
        +OCRNotice() string
    }
    class Block {
        <<interface>>
        +Bounds() Rect
    }
    class Paragraph {
        +BBox Rect
        +Role Role
        +Level int
        +Align Align
        +RTL bool
        +Lines []Line
        +Runs []Run
        +Original string
        +Text() string
        +Source() Source
        +Confidence() float64
    }
    class Table {
        +BBox Rect
        +Ruled bool
        +ColX, RowY []float64
        +Cells []*Cell
        +Prev, Next *Table
        +HeaderRows int
        +NumRows() int
        +NumCols() int
        +Grid() [][]string
        +Rows() [][]string
        +Merged() *Table
    }
    class Cell {
        +Row, Col, RowSpan, ColSpan int
        +Paragraphs []*Paragraph
        +Fill *Color
    }
    class Drawing {
        +BBox Rect
        +Paths []Path
        +Labels []Line
    }
    class Image {
        +BBox Rect
        +Width, Height int
        +Format string
        +Data []byte
        +OCRSource bool
    }
    class Formula {
        +BBox Rect
        +Root *MathNode
        +Number string
        +Source Source
        +Confidence float64
        +Raw string
        +LaTeX() string
        +MathML() string
        +Text() string
    }
    class MathNode {
        +Kind MathKind
        +Text string
        +Upright bool
        +Children []*MathNode
        +LaTeX() string
        +MathML() string
        +Linear() string
    }
    class Line {
        +BBox Rect
        +Baseline float64
        +Spans []Span
    }
    class Span {
        +Text string
        +BBox Rect
        +Style Style
        +Edges []float64
        +Invisible bool
        +Source Source
        +Confidence float64
        +Script Script
        +Math bool
        +Formula *MathNode
    }
    class Source {
        <<enum>>
        SourceTextLayer
        SourceOCR
    }
    class OCRInfo {
        +Engine string
        +Reason string
        +Lines int
        +Confidence float64
        +Errors []string
    }
    Document "1" *-- "n" Page
    Page "1" *-- "n" Block
    Page o-- OCRInfo
    Block <|.. Paragraph
    Block <|.. Table
    Block <|.. Drawing
    Block <|.. Image
    Block <|.. Formula
    Formula --> MathNode
    Table "1" *-- "n" Cell
    Table --> Table : Next (continued on next page)
    Cell "1" *-- "n" Paragraph
    Paragraph "1" *-- "n" Line
    Drawing "1" *-- "n" Line : labels
    Line "1" *-- "n" Span
    Span --> Source
```

### 3.3 Exporters

Tables that continue across a page break are linked (`Table.Prev` / `Table.Next`)
when the table ending one page and the table starting the next have the same columns
and ruling; a repeated header row is recorded in `HeaderRows`. Each part keeps its own
page geometry (XML reports the links as `continued-from-page` / `continues-on-page`);
DOCX and Markdown write the whole table once via `Table.Merged()`.

```mermaid
classDiagram
    class docx {
        <<package export/docx>>
        +Write(w io.Writer, doc *model.Document, o Options) error
        +SVG(d *model.Drawing) string
    }
    class docxOptions["docx.Options"] {
        +SkipHeadersFooters bool
        +NoPageBreaks bool
        +NoDrawings bool
        +NoImages bool
        +KeepOCRImages bool
    }
    class xmlexport {
        <<package export/xmlexport>>
        +Write(w io.Writer, doc *model.Document, o Options) error
        +DefaultOptions() Options
        +PathData(p *model.Path, ox, oy float64) string
    }
    class xmlOptions["xmlexport.Options"] {
        +Geometry bool
        +EmbedImages bool
        +Paths bool
    }
    class markdown {
        <<package export/markdown>>
        +Write(w io.Writer, doc *model.Document, o Options) error
        +DefaultOptions() Options
    }
    class mdOptions["markdown.Options"] {
        +PageMarkers bool
        +SkipHeadersFooters bool
        +Assets func(name, data) (link, error)
        +EmbedImages bool
        +NoDrawings bool
        +NoImages bool
    }
    docx ..> docxOptions
    xmlexport ..> xmlOptions
    markdown ..> mdOptions
```

---

## 4. Pluggable modules (OCR and language model)

Both modules are interfaces. The core never depends on a concrete engine, so an
engine or model can be replaced without touching the library.

```mermaid
classDiagram
    direction LR
    class OCREngine["ocr.Engine"] {
        <<interface>>
        +Recognize(ctx, img image.Image) ([]ocr.Line, error)
        +Name() string
    }
    class OCRLine["ocr.Line"] {
        +Text string
        +Quad [4]image.Point
        +Confidence float64
    }
    class FormulaEngine["ocr.FormulaEngine"] {
        <<interface>>
        +Formulas(ctx, img image.Image) ([]ocr.Formula, error)
        +Name() string
    }
    class OCRFormula["ocr.Formula"] {
        +Quad [4]image.Point
        +LaTeX string
        +Confidence float64
        +Display bool
        +Number *[4]image.Point
    }
    class MathOCR["mathocr.Engine"] {
        +New(mathocr.Options) (*Engine, error)
        +FromDir(dir string) Options
        +Close()
    }
    FormulaEngine <|.. MathOCR
    FormulaEngine ..> OCRFormula
    class OCRMode["ocr.Mode"] {
        <<enum>>
        Auto
        Always
        Never
    }
    class PaddleEngine["paddle.Engine"] {
        +New(paddle.Options) (*Engine, error)
        +FromDir(dir, lang string) Options
        +Close()
    }
    OCREngine <|.. PaddleEngine
    OCREngine ..> OCRLine

    class Corrector["correct.Corrector"] {
        <<interface>>
        +Correct(ctx, paragraphs []string) ([]string, error)
    }
    class Verify["correct.Verify"] {
        <<func>>
        Verify(orig, corrected string) ([]int, bool)
    }
    class Rules["correct.Rules"] {
        +Apply(s string) string
    }
    class LLMEngine["llm.Engine"] {
        <<interface>>
        +Complete(ctx, system, user string, maxTokens int) (string, error)
    }
    class LLMCorrector["llm.Corrector"] {
        +Engine llm.Engine
        +Concurrency int
        +MinWords int
        +MaxChars int
    }
    class OpenAI["openai.Engine"] {
        +New(baseURL, model string) *Engine
    }
    class LlamaCpp["llamacpp.Engine"] {
        +New(llamacpp.Options) (*Engine, error)
        +Close()
    }
    Corrector <|.. Rules
    Corrector <|.. LLMCorrector
    LLMCorrector --> LLMEngine
    LLMCorrector ..> Verify : every proposal
    LLMEngine <|.. OpenAI
    LLMEngine <|.. LlamaCpp
```

Guarantees enforced by the library, independent of the engine:

| Module | Guarantee |
|---|---|
| Formula OCR | Runs only when configured (`WithFormulaOCR`) on OCR'd page images. Only displayed formulas are used; each is `Source = OCR` with a confidence and verbatim LaTeX; formulas below `WithFormulaMinConfidence` are dropped and their text OCR kept. |
| OCR | Runs only when configured (`WithOCR`). In `Auto` mode only on pages without a usable text layer. Every OCR span has `Source = SourceOCR` and a confidence; lines below `WithOCRMinConfidence` are dropped and reported; `Page.OCR` records engine, reason and mean confidence; exporters label OCR text. |
| Language model | Off by default. A proposal is accepted only if `correct.Verify` proves it is a local extraction repair (merge/split words, case, diacritics, hyphens, ligatures, `rn↔m`, `cl↔d`, `vv↔w`, `I↔l`; identical digits; no added, removed or reordered words). The original text is kept in `Paragraph.Original`. |

---

## 5. Concurrency model

```mermaid
flowchart LR
    subgraph Shared["Shared per Document (thread-safe)"]
        R["pdf.Reader<br/>sharded object cache (64 RW-locked shards)<br/>object-stream cache"]
        FL["font.Loader<br/>font cache"]
        FC["content.FormCache<br/>decoded form XObjects (bounded)"]
        PC["page cache<br/>per-page mutex"]
    end
    subgraph Workers["Worker pool (WithWorkers, default GOMAXPROCS)"]
        W1["worker 1<br/>interpreter + layout"]
        W2["worker 2"]
        WN["worker n"]
    end
    GP["sync.Pool<br/>glyph buffers"]
    W1 --> R & FL & FC & PC & GP
    W2 --> R & FL & FC & PC & GP
    WN --> R & FL & FC & PC & GP
```

- A `*Document` may be used by any number of goroutines at once; parsed objects are
  immutable after loading.
- Per-page state (interpreter, layout) is goroutine-local; glyph buffers are recycled
  through a `sync.Pool`.
- OCR and language-model engines must be safe for concurrent use; the provided ones are.
- All long operations take a `context.Context` and stop on cancellation.
- `Document.Stream` delivers pages in order with bounded memory: a worker pool extracts
  pages, a window of ±12 pages is kept for document-level analysis (running headers/footers,
  tables continued across pages), and each page is released after delivery.

---

## 6. Cross-language interface (C ABI)

```mermaid
sequenceDiagram
    participant Host as Python / .NET
    participant ABI as libsarekpdf (capi)
    participant Go as sarekpdf
    Host->>ABI: sarek_open_file(path, options_json)
    ABI->>Go: Open(path, options...)
    ABI-->>Host: handle (uint64)
    Host->>ABI: sarek_call(handle, "search", args_json)
    ABI->>Go: doc.Search(...)
    ABI-->>Host: JSON bytes (free with sarek_free)
    Host->>ABI: sarek_call(handle, "docx", args_json)
    ABI-->>Host: DOCX bytes
    Host->>ABI: sarek_close(handle)
```

| C function | Purpose |
|---|---|
| `sarek_open_file`, `sarek_open_bytes`, `sarek_open_url` | Open a document; return a handle. Options JSON: `password`, `workers`, `tables`, `drawings`, `images`, `ocr {models, lang, mode}`, `llm {url, model, concurrency}`. |
| `sarek_call(handle, op, args_json, &out, &len, &err)` | Operations: `info`, `text`, `xml`, `docx`, `markdown`, `paragraphs`, `headings`, `formulas`, `search`, `highlight`, `extract_pages`. |
| `sarek_close`, `sarek_free`, `sarek_version` | Release a handle, free returned buffers, report version. |

All functions are thread-safe, convert panics into errors, and copy input buffers so
the caller may free them immediately.
