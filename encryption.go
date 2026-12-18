package sarekpdf

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"

	"github.com/Trace-Arc/sarek_pdf/internal/pdf"
)

// Encryption protects a saved file with AES-256 (ISO 32000-2 §7.6.4,
// standard security handler revision 6).
//
// With an empty UserPassword the file opens without a password, and
// Permissions tell readers what they may let the user do: print, copy,
// add comments and so on. Readers that honour permissions enforce them;
// the owner password lifts them. With a UserPassword the file cannot be
// opened at all without a password.
type Encryption struct {
	UserPassword string
	// OwnerPassword gives full access. When empty, a random password is
	// used that nobody knows, so the permissions cannot be lifted.
	OwnerPassword string
	Permissions   Permission
	// Rand is the source of the file key, salts and initialisation
	// vectors; nil means crypto/rand. Set it only to make output
	// reproducible in tests: predictable values weaken the encryption.
	Rand io.Reader
}

// Permission is a set of actions a reader may allow on an encrypted file
// opened with the user password (ISO 32000-2 Table 22).
type Permission uint32

const (
	PermPrint            Permission = 1 << 2  // print (in low quality unless PermPrintHighQuality is also set)
	PermModify           Permission = 1 << 3  // change the document in other ways than those below
	PermCopy             Permission = 1 << 4  // copy or extract text and graphics
	PermAnnotate         Permission = 1 << 5  // add or change comments and fill in forms
	PermFillForms        Permission = 1 << 8  // fill in existing form fields, even without PermAnnotate
	PermAccessibility    Permission = 1 << 9  // extract content for accessibility (readers may always allow this)
	PermAssemble         Permission = 1 << 10 // insert, rotate or delete pages and change bookmarks
	PermPrintHighQuality Permission = 1 << 11 // print at full quality

	// PermNone allows nothing beyond viewing.
	PermNone Permission = 0
	// PermAll allows everything.
	PermAll = PermPrint | PermModify | PermCopy | PermAnnotate | PermFillForms |
		PermAccessibility | PermAssemble | PermPrintHighQuality
)

// SaveOption configures Editor.Save.
type SaveOption func(*saveConfig)

type saveConfig struct {
	enc  *Encryption
	tags *Tags
}

// WithEncryption encrypts the saved file.
func WithEncryption(e Encryption) SaveOption {
	return func(c *saveConfig) { c.enc = &e }
}

// encryptor prepares the encryption of a save.
func (e Encryption) encryptor() (*pdf.Encryptor, error) {
	for _, pw := range []string{e.UserPassword, e.OwnerPassword} {
		if err := checkPassword(pw); err != nil {
			return nil, err
		}
	}
	owner := e.OwnerPassword
	if owner == "" {
		rnd := e.Rand
		if rnd == nil {
			rnd = rand.Reader
		}
		b := make([]byte, 24)
		if _, err := io.ReadFull(rnd, b); err != nil {
			return nil, err
		}
		owner = base64.RawURLEncoding.EncodeToString(b)
	}
	// Bits 1–2 are zero; bits 7–8 and 13–32 are reserved and must be one
	// (Table 22).
	p := int32(uint32(0xFFFFF0C0) | uint32(e.Permissions&PermAll))
	return pdf.NewEncryptor(pdf.EncryptParams{
		UserPassword: []byte(e.UserPassword), OwnerPassword: []byte(owner), P: p, Rand: e.Rand,
	})
}

// checkPassword accepts printable ASCII passwords of up to 127 bytes.
//
// Revision 6 passwords are prepared with SASLprep (RFC 4013), which
// normalises Unicode text; printable ASCII is unchanged by it. Other
// characters are refused rather than prepared differently from how a
// reader prepares what the user types, which would lock the user out.
func checkPassword(pw string) error {
	if len(pw) > 127 {
		return errors.New("sarekpdf: password longer than 127 characters")
	}
	for i := 0; i < len(pw); i++ {
		if pw[i] < 0x20 || pw[i] > 0x7E {
			return errors.New("sarekpdf: passwords may contain printable ASCII characters only, for now")
		}
	}
	return nil
}
