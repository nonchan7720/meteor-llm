package blockedtext

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/nonchan7720/meteor-llm/pkg/shared/slowkey"
)

// The format of a sealed text, which docs/guardrails.md describes for whoever decrypts one:
//
//	v1.<key id>.<base64url, unpadded, of nonce (12 bytes) || ciphertext || tag (16 bytes)>
//
// AES-256-GCM, whose key is HKDF-SHA256(root, no salt, keyInfo) and whose associated data is boundTo, with
// root = scrypt(secret, salt purpose, N=32768, r=8, p=3, 32 bytes). The key id is HKDF-SHA256(root, no salt,
// keyIDInfo): it tells the keys apart. Both let who reads the table check a guess of the secret, which may be a
// master key a person chose: scrypt makes each guess slow.
const (
	version   = "v1"
	purpose   = "meteor-llm/blocked-texts/v1"
	keyInfo   = "meteor-llm/blocked-texts/v1/aes-256-gcm"
	keyIDInfo = "meteor-llm/blocked-texts/v1/key-id"
	keyIDSize = 8
)

// Sealer encrypts the texts of refused calls.
type Sealer struct {
	aead  cipher.AEAD
	keyID string
}

// NewSealer returns a Sealer whose key is derived from secret, which takes some tenths of a second.
func NewSealer(secret string) (*Sealer, error) {
	if secret == "" {
		return nil, errors.New("blocked texts are encrypted with a key that is not empty")
	}
	root, err := slowkey.New(secret, purpose)
	if err != nil {
		return nil, err
	}
	key, err := root.Derive(nil, keyInfo, 32)
	if err != nil {
		return nil, err
	}
	id, err := root.Derive(nil, keyIDInfo, keyIDSize)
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
	return &Sealer{aead: aead, keyID: hex.EncodeToString(id)}, nil
}

// Seal is the row id of the call c, with its texts encrypted for that row alone.
func (s *Sealer) Seal(id string, c Call, texts Texts) (Row, error) {
	plain, err := json.Marshal(texts)
	if err != nil {
		// not wrapped: it may quote the text
		return Row{}, errors.New("the blocked text is not JSON")
	}
	row := Row{ID: id, Call: c.stored()}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return Row{}, err
	}
	sealed := s.aead.Seal(nonce, nonce, plain, boundTo(row, s.keyID))
	row.Sealed = version + "." + s.keyID + "." + base64.RawURLEncoding.EncodeToString(sealed)
	return row, nil
}

// boundTo is the associated data of row: the format, the key and every column in the clear, each as
// "<length in bytes>:<value>,", so that a text opens in the row it was sealed for only, unchanged. The time
// is in microseconds since 1970.
func boundTo(row Row, keyID string) []byte {
	var out []byte
	for _, field := range []string{
		version, keyID, row.ID, row.Call.ID, strconv.FormatInt(row.At.UnixMicro(), 10), row.KeyHash, row.KeyAlias, row.UserID, row.TeamID,
		row.GuardrailName, row.Mode, string(row.Direction), row.CallType, row.Model,
	} {
		out = strconv.AppendInt(out, int64(len(field)), 10)
		out = append(append(append(out, ':'), field...), ',')
	}
	return out
}
