package pdf

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io"
)

// Encryptor encrypts a file being written with the standard security
// handler, AES-256, revision 6 (ISO 32000-2 §7.6.4): every string and
// stream is encrypted with AES-256 in CBC mode under one random file key,
// which the user and owner passwords each unlock.
type Encryptor struct {
	key  []byte
	blk  cipher.Block
	rand io.Reader
	dict Dict
	err  error // a failure of the random source, reported by Err
}

// EncryptParams are the inputs of NewEncryptor. Passwords are the
// prepared bytes (at most 127).
type EncryptParams struct {
	UserPassword  []byte
	OwnerPassword []byte
	P             int32     // permission flags, ISO 32000-2 Table 22
	Rand          io.Reader // source of keys, salts and IVs; nil means crypto/rand
}

// NewEncryptor creates the file key and the encryption dictionary
// (Algorithms 8, 9 and 10).
func NewEncryptor(p EncryptParams) (*Encryptor, error) {
	if len(p.UserPassword) > 127 || len(p.OwnerPassword) > 127 {
		return nil, errors.New("pdf: password longer than 127 bytes")
	}
	rnd := p.Rand
	if rnd == nil {
		rnd = rand.Reader
	}
	random := func(n int) ([]byte, error) {
		b := make([]byte, n)
		_, err := io.ReadFull(rnd, b)
		return b, err
	}
	// File key, then validation and key salts for user and owner.
	buf, err := random(32 + 4*8 + 4)
	if err != nil {
		return nil, err
	}
	key, uv, uk, ov, ok, tail := buf[:32], buf[32:40], buf[40:48], buf[48:56], buf[56:64], buf[64:68]
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	// Algorithm 8: U and UE.
	u := append(append(hash2B(p.UserPassword, uv, nil), uv...), uk...)
	ue := wrapKey(hash2B(p.UserPassword, uk, nil), key)
	// Algorithm 9: O and OE, which also cover U.
	o := append(append(hash2B(p.OwnerPassword, ov, u), ov...), ok...)
	oe := wrapKey(hash2B(p.OwnerPassword, ok, u), key)
	// Algorithm 10: Perms, the permissions encrypted under the file key
	// so they cannot be changed without it. Metadata is always encrypted.
	perms := []byte{byte(p.P), byte(p.P >> 8), byte(p.P >> 16), byte(p.P >> 24),
		0xFF, 0xFF, 0xFF, 0xFF, 'T', 'a', 'd', 'b', tail[0], tail[1], tail[2], tail[3]}
	blk.Encrypt(perms, perms)

	return &Encryptor{key: key, blk: blk, rand: rnd, dict: Dict{
		"Filter": Name("Standard"), "V": Integer(5), "R": Integer(6), "Length": Integer(256),
		"CF": Dict{"StdCF": Dict{"Type": Name("CryptFilter"), "AuthEvent": Name("DocOpen"),
			"CFM": Name("AESV3"), "Length": Integer(32)}},
		"StmF": Name("StdCF"), "StrF": Name("StdCF"),
		"U": String(u), "UE": String(ue), "O": String(o), "OE": String(oe),
		"P": Integer(p.P), "Perms": String(perms), "EncryptMetadata": Boolean(true),
	}}, nil
}

// wrapKey encrypts the 32-byte file key under k: AES-256, CBC, zero
// initialisation vector, no padding.
func wrapKey(k, fileKey []byte) []byte {
	blk, _ := aes.NewCipher(k)
	out := make([]byte, 32)
	cipher.NewCBCEncrypter(blk, make([]byte, 16)).CryptBlocks(out, fileKey)
	return out
}

// Err reports a failure of the random source. Output written after one
// must be discarded.
func (e *Encryptor) Err() error { return e.err }

// Dict returns the encryption dictionary, to be written unencrypted and
// outside any object stream.
func (e *Encryptor) Dict() Dict { return e.dict }

// encrypt returns a random 16-byte initialisation vector followed by data
// encrypted with AES-256-CBC, padded as in RFC 8018 §6.1.1 (§7.6.3).
func (e *Encryptor) encrypt(data []byte) []byte {
	pad := 16 - len(data)%16
	out := make([]byte, 16+len(data)+pad)
	if _, err := io.ReadFull(e.rand, out[:16]); err != nil && e.err == nil {
		e.err = errors.New("pdf: no random data for encryption: " + err.Error())
	}
	copy(out[16:], data)
	for i := 16 + len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	cipher.NewCBCEncrypter(e.blk, out[:16]).CryptBlocks(out[16:], out[16:])
	return out
}

// Object returns o with every string, and the data of a stream,
// encrypted. o itself is not modified.
func (e *Encryptor) Object(o Object) Object {
	switch v := o.(type) {
	case String:
		return String(e.encrypt([]byte(v)))
	case Array:
		out := make(Array, len(v))
		for i, x := range v {
			out[i] = e.Object(x)
		}
		return out
	case Dict:
		out := make(Dict, len(v))
		for k, x := range v {
			out[k] = e.Object(x)
		}
		return out
	case *Stream:
		return &Stream{Dict: e.Object(v.Dict).(Dict), Raw: e.encrypt(v.Raw), Ref: v.Ref}
	}
	return o
}
