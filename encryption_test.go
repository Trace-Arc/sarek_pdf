package sarekpdf

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// predictable is a reproducible byte source, for tests only.
type predictable struct{ n byte }

func (s *predictable) Read(b []byte) (int, error) {
	for i := range b {
		s.n = s.n*31 + 7
		b[i] = s.n
	}
	return len(b), nil
}

func saveWith(t *testing.T, e *Editor, opts ...SaveOption) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := e.Save(context.Background(), &buf, opts...); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSaveEncryptedOpensWithoutPassword(t *testing.T) {
	ctx := context.Background()
	src := mustOpen(t, samplePDF(true))
	e := src.Edit()
	p, _ := e.Page(1)
	p.AddNote(Note{Author: "Zoë 张伟", Contents: "Encrypted — مشفر — 暗号化"})
	perms := PermPrint | PermPrintHighQuality | PermCopy | PermAccessibility
	out := mustOpen(t, saveWith(t, e, WithEncryption(Encryption{Permissions: perms})))

	if !out.Encrypted() {
		t.Fatal("output is not encrypted")
	}
	want, _ := src.Text(ctx)
	if got, _ := out.Text(ctx); got != want {
		t.Error("text changed by encryption")
	}
	// Strings inside object streams and in streams decrypt correctly.
	note := annots(out, 1)[0]
	if text(out, note["T"]) != "Zoë 张伟" || text(out, note["Contents"]) != "Encrypted — مشفر — 暗号化" {
		t.Errorf("note reads %q / %q", text(out, note["T"]), text(out, note["Contents"]))
	}
	if out.Metadata().Title != src.Metadata().Title {
		t.Errorf("title %q", out.Metadata().Title)
	}
	enc := out.r.Dict(out.r.Trailer["Encrypt"])
	if p := out.r.Int(enc["P"], 0); p != int(int32(uint32(0xFFFFF0C0)|uint32(perms))) {
		t.Errorf("P = %d", p)
	}
	if out.r.Int(enc["R"], 0) != 6 || out.r.Int(enc["V"], 0) != 5 {
		t.Errorf("security handler V%v R%v", enc["V"], enc["R"])
	}
	ext := out.r.Dict(out.r.Dict(out.r.Catalog()["Extensions"])["ADBE"])
	if out.r.Int(ext["ExtensionLevel"], 0) != 8 {
		t.Error("PDF 1.7 output does not declare the AES-256 extension level")
	}
}

func TestSaveEncryptedWithPasswords(t *testing.T) {
	e := mustOpen(t, samplePDF(false)).Edit()
	data := saveWith(t, e, WithEncryption(Encryption{UserPassword: "open sesame", OwnerPassword: "owner", Permissions: PermAll}))
	if _, err := OpenBytes(data); !errors.Is(err, pdf.ErrEncrypted) {
		t.Fatalf("opened without a password: %v", err)
	}
	for _, pw := range []string{"open sesame", "owner"} {
		if _, err := OpenBytes(data, WithPassword(pw)); err != nil {
			t.Errorf("password %q: %v", pw, err)
		}
	}
	// An encrypted source can be edited and saved with new passwords.
	src, _ := OpenBytes(data, WithPassword("open sesame"))
	again := saveWith(t, src.Edit(), WithEncryption(Encryption{UserPassword: "new"}))
	if _, err := OpenBytes(again, WithPassword("open sesame")); err == nil {
		t.Error("old password still opens the re-encrypted file")
	}
	if _, err := OpenBytes(again, WithPassword("new")); err != nil {
		t.Errorf("new password: %v", err)
	}
	// Without WithEncryption the output is not encrypted.
	if plain := mustOpen(t, save(t, src.Edit())); plain.Encrypted() {
		t.Error("output encrypted without being asked")
	}
}

func TestSaveEncryptedReproducibleOnlyWithRand(t *testing.T) {
	build := func(enc Encryption) []byte {
		e := mustOpen(t, onePage("", "BT /F1 12 Tf 72 700 Td (x) Tj ET")).Edit()
		p, _ := e.Page(1)
		_, err := p.AddNote(Note{Contents: "note"})
		must(t, err)
		return saveWith(t, e, WithEncryption(enc))
	}
	if !bytes.Equal(build(Encryption{Rand: &predictable{}}), build(Encryption{Rand: &predictable{}})) {
		t.Error("same random source, different bytes")
	}
	if bytes.Equal(build(Encryption{}), build(Encryption{})) {
		t.Error("two encryptions with fresh keys produced the same bytes")
	}
}

func TestEncryptionValidation(t *testing.T) {
	e := mustOpen(t, onePage("", "")).Edit()
	for name, enc := range map[string]Encryption{
		"non-ASCII user":  {UserPassword: "pässword"},
		"non-ASCII owner": {OwnerPassword: "密码"},
		"control char":    {UserPassword: "a\tb"},
		"too long":        {OwnerPassword: string(bytes.Repeat([]byte("x"), 128))},
	} {
		if err := e.Save(context.Background(), &bytes.Buffer{}, WithEncryption(enc)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// TestEncryptedRandomFailureIsAnError: a broken random source must fail
// the save, never produce weakly encrypted output.
func TestEncryptedRandomFailureIsAnError(t *testing.T) {
	e := mustOpen(t, onePage("", "")).Edit()
	p, _ := e.Page(1)
	p.DrawCanvas(func() *Canvas { c := NewCanvas(); c.Rect(0, 0, 1, 1); c.Fill(NonZero); return c }())
	if err := e.Save(context.Background(), &bytes.Buffer{}, WithEncryption(Encryption{Rand: &limited{n: 120}})); err == nil {
		t.Fatal("save succeeded with a failing random source")
	}
}

// limited gives n predictable bytes, then fails.
type limited struct{ n int }

func (l *limited) Read(b []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("random source exhausted")
	}
	k := min(len(b), l.n)
	for i := 0; i < k; i++ {
		b[i] = byte(i * 7)
	}
	l.n -= k
	if k < len(b) {
		return k, errors.New("random source exhausted")
	}
	return k, nil
}

// TestEncryptedCatalogReadableBeforeDecryption: strict readers (Adobe's,
// Apple's) read the catalog, whose Extensions declare AES-256 in a PDF 1.7
// file, before they can decrypt anything, so an encrypted file keeps it
// out of the (encrypted) object streams.
func TestEncryptedCatalogReadableBeforeDecryption(t *testing.T) {
	enc := WithEncryption(Encryption{Permissions: PermPrint})
	edited := saveWith(t, mustOpen(t, samplePDF(false)).Edit(), enc)
	f := NewFlow(Style{Fonts: []*Font{latinFont(t)}, Size: 10})
	f.Text(f.Root(), "Hello")
	written, _ := writeFlow(t, f, testPage, enc)
	for name, data := range map[string][]byte{"edited": edited, "generated": written} {
		cat := bytes.Index(data, []byte("/Type /Catalog"))
		if cat < 0 || !bytes.Contains(data[max(0, cat-200):cat], []byte("/ExtensionLevel 8")) {
			t.Errorf("%s: catalog with its Extensions not readable without decrypting", name)
		}
		if _, err := OpenBytes(data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
