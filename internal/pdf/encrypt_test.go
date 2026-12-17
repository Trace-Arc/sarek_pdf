package pdf

import (
	"bytes"
	"crypto/aes"
	"errors"
	"testing"
)

// seq is a predictable byte source for reproducible tests.
type seq struct{ n byte }

func (s *seq) Read(b []byte) (int, error) {
	for i := range b {
		s.n = s.n*31 + 7
		b[i] = s.n
	}
	return len(b), nil
}

// TestEncryptorMatchesDecryption checks the writer against the reader's
// independent implementation of the same algorithms: both passwords
// unlock the file key, wrong ones do not, and strings come back intact.
func TestEncryptorMatchesDecryption(t *testing.T) {
	const p = int32(-3904) // 0xFFFFF0C0: nothing permitted
	for _, user := range []string{"", "open sesame"} {
		enc, err := NewEncryptor(EncryptParams{UserPassword: []byte(user), OwnerPassword: []byte("owner pw"), P: p, Rand: &seq{}})
		if err != nil {
			t.Fatal(err)
		}
		for _, pw := range []string{user, "owner pw"} {
			h, err := newSecurityHandler(enc.Dict(), nil, pw)
			if err != nil {
				t.Fatalf("user %q: password %q rejected: %v", user, pw, err)
			}
			if !bytes.Equal(h.key, enc.key) {
				t.Fatalf("password %q unlocks a different key", pw)
			}
			for _, n := range []int{0, 1, 15, 16, 17, 1000} {
				data := bytes.Repeat([]byte{0xA5}, n)
				if got := h.decrypt(Ref{Num: 7}, cmAESV3, enc.encrypt(data)); !bytes.Equal(got, data) {
					t.Fatalf("%d bytes did not survive encryption", n)
				}
			}
		}
		if _, err := newSecurityHandler(enc.Dict(), nil, "wrong"); !errors.Is(err, ErrEncrypted) {
			t.Errorf("wrong password: %v", err)
		}
		if user != "" {
			if _, err := newSecurityHandler(enc.Dict(), nil, ""); !errors.Is(err, ErrEncrypted) {
				t.Errorf("opened without the user password: %v", err)
			}
		}
		// Perms holds the permissions, encrypted under the file key.
		blk, _ := aes.NewCipher(enc.key)
		perms := []byte(enc.Dict()["Perms"].(String))
		blk.Decrypt(perms, perms)
		if got := int32(uint32(perms[0]) | uint32(perms[1])<<8 | uint32(perms[2])<<16 | uint32(perms[3])<<24); got != p ||
			string(perms[8:12]) != "Tadb" {
			t.Errorf("Perms decrypts to %x", perms)
		}
	}
	if _, err := NewEncryptor(EncryptParams{UserPassword: make([]byte, 128)}); err == nil {
		t.Error("password over 127 bytes accepted")
	}
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func TestEncryptorReportsRandomFailure(t *testing.T) {
	if _, err := NewEncryptor(EncryptParams{Rand: failing{}}); err == nil {
		t.Error("key created without random data")
	}
}
