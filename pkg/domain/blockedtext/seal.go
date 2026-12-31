package blockedtext

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
)

// The format of a sealed text, which docs/guardrails.md describes for whoever decrypts one:
//
//	v1.<base64url of the salt (16 bytes)>.<base64url of nonce (12 bytes) || ciphertext || tag (16 bytes)>
//
// without padding. AES-256-GCM, whose key is HKDF-SHA256(root, no salt, keyInfo) and whose associated data is boundTo,
// with root = scrypt(secret, salt, N=32768, r=8, p=3, 32 bytes). Who reads the table can check a guess of the secret,
// which may be a master key a person chose: scrypt makes each guess slow, and the salt, which every process makes for
// itself, has guesses made in advance or for another proxy be of no use.
const (
	version  = "v1"
	keyInfo  = "meteor-llm/blocked-texts/v1/aes-256-gcm"
	saltSize = 16
)

// Keys derives keys from a secret and a salt, so slowly that guesses of the secret are slow too: slowkey.New.
type Keys interface {
	Derive(salt []byte, info string, n int) ([]byte, error)
}

// Sealer encrypts the texts of refused calls.
type Sealer struct {
	aead cipher.AEAD
	// salt is that of the key, as a sealed text says it
	salt string
}

// NewSealer returns a Sealer with a key that slow makes of its secret and a new salt.
func NewSealer(slow func(salt []byte) (Keys, error)) (*Sealer, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	keys, err := slow(salt)
	if err != nil {
		return nil, err
	}
	key, err := keys.Derive(nil, keyInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead, salt: base64.RawURLEncoding.EncodeToString(salt)}, nil
}

// Seal is the row id of the call c, with its texts encrypted for that row alone.
func (s *Sealer) Seal(id string, c Call, texts Texts) (Row, error) {
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(texts); err != nil {
		// not wrapped: it may quote the text
		return Row{}, errors.New("the blocked text is not JSON")
	}
	row := Row{ID: id, Call: c.stored()}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return Row{}, err
	}
	sealed := s.aead.Seal(nonce, nonce, bytes.TrimSpace(plain.Bytes()), boundTo(row, s.salt))
	row.Sealed = version + "." + s.salt + "." + base64.RawURLEncoding.EncodeToString(sealed)
	return row, nil
}

// boundTo is the associated data of row: the format, the salt and every column in the clear, each as
// "<length in bytes>:<value>,", so that a text opens in the row it was sealed for only, unchanged. The times
// are in microseconds since 1970, that of a row that never expires is empty.
func boundTo(row Row, salt string) []byte {
	expires := ""
	if !row.ExpiresAt.IsZero() {
		expires = strconv.FormatInt(row.ExpiresAt.UnixMicro(), 10)
	}
	var out []byte
	for _, field := range []string{
		version, salt, row.ID, row.Call.ID, strconv.FormatInt(row.At.UnixMicro(), 10), row.KeyHash, row.KeyAlias, row.UserID, row.TeamID,
		row.GuardrailName, row.Mode, string(row.Direction), row.CallType, row.Model, expires,
	} {
		out = strconv.AppendInt(out, int64(len(field)), 10)
		out = append(append(append(out, ':'), field...), ',')
	}
	return out
}
