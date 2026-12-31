package responseid

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/nacl/secretbox"
)

// gcmPrefix marks what is encrypted with AES-256-GCM (V2_GCM_PREFIX).
const gcmPrefix = "v2:gcm:"

// ownKeyContext and itemKeyContext are what the keys of a signing key are derived for.
const (
	ownKeyContext  = "meteor-llm response id with escaped owner"
	itemKeyContext = "meteor-llm response item id"
)

// keyed is the HMAC-SHA256 of text.
func keyed(key []byte, text string) [sha256.Size]byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(text))
	return [sha256.Size]byte(mac.Sum(nil))
}

// nonceSize is XSalsa20-Poly1305's.
const nonceSize = 24

// sealer encrypts text as LiteLLM's encrypt_value_helper does (proxy/common_utils/encrypt_decrypt_utils.py).
type sealer struct {
	// keys are the SHA-256 digests of the signing keys, as LiteLLM's
	keys [][sha256.Size]byte
	// ownKeys are derived from the signing keys for what LiteLLM must not read or write
	ownKeys [][sha256.Size]byte
	// itemKeys are derived from the signing keys to hash the ids of items (see Item)
	itemKeys [][sha256.Size]byte
	aesGCM   bool
	// random fills a nonce
	random func([]byte)
}

// newSealer returns the sealer of the signing keys. An empty one is dropped: anyone can encrypt with it.
func newSealer(signingKeys []string, aesGCM bool) sealer {
	s := sealer{aesGCM: aesGCM, random: func(b []byte) { _, _ = rand.Read(b) }}
	for _, k := range signingKeys {
		if k != "" {
			s.keys = append(s.keys, sha256.Sum256([]byte(k)))
			s.ownKeys = append(s.ownKeys, keyed([]byte(k), ownKeyContext))
			s.itemKeys = append(s.itemKeys, keyed([]byte(k), itemKeyContext))
		}
	}
	return s
}

func (s sealer) ready() bool { return len(s.keys) > 0 }

// seal encrypts text with the first signing key, or the one derived from it, to what has no idPrefix in it:
// LiteLLM would read up to there.
func (s sealer) seal(text string, own bool) string {
	key := s.keys[0]
	if own {
		key = s.ownKeys[0]
	}
	for {
		if sealed := s.sealOnce(text, key); !strings.Contains(sealed, idPrefix) {
			return sealed
		}
	}
}

func (s sealer) sealOnce(text string, key [sha256.Size]byte) string {
	if s.aesGCM {
		aead := gcm(key)
		nonce := make([]byte, aead.NonceSize())
		s.random(nonce)
		return gcmPrefix + base64.URLEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(text), nil))
	}
	var nonce [nonceSize]byte
	s.random(nonce[:])
	return base64.URLEncoding.EncodeToString(secretbox.Seal(nonce[:], []byte(text), &nonce, &key))
}

// open decrypts what seal, or LiteLLM, encrypted with one of the keys; own is whether that is a derived one,
// and ok is false for anything else.
func (s sealer) open(sealed string) (text string, own, ok bool) {
	encoded, isGCM := strings.CutPrefix(sealed, gcmPrefix)
	raw, ok := decodeBase64(encoded)
	if !ok {
		return "", false, false
	}
	decrypt := openBox
	if isGCM {
		decrypt = openGCM
	}
	for i := range s.keys {
		if plain, ok := decrypt(s.keys[i], raw); ok && utf8.Valid(plain) {
			return string(plain), false, true
		}
		if plain, ok := decrypt(s.ownKeys[i], raw); ok && utf8.Valid(plain) {
			return string(plain), true, true
		}
	}
	return "", false, false
}

func gcm(key [sha256.Size]byte) cipher.AEAD {
	// neither fails for a key of 32 bytes
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)
	return aead
}

func openGCM(key [sha256.Size]byte, raw []byte) ([]byte, bool) {
	aead := gcm(key)
	if len(raw) < aead.NonceSize() {
		return nil, false
	}
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], nil)
	return plain, err == nil
}

func openBox(key [sha256.Size]byte, raw []byte) ([]byte, bool) {
	if len(raw) < nonceSize {
		return nil, false
	}
	return secretbox.Open(nil, raw[nonceSize:], (*[nonceSize]byte)(raw), &key)
}

// decodeBase64 is Python's base64.urlsafe_b64decode, which reads both alphabets, skips the characters
// of neither, and stops at the padding.
func decodeBase64(s string) ([]byte, bool) {
	var digits strings.Builder
	padding := 0
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= utf8.RuneSelf:
			return nil, false
		case c == '=':
			if n := digits.Len() % 4; n >= 2 {
				if padding++; n+padding == 4 {
					out, err := base64.RawStdEncoding.DecodeString(digits.String())
					return out, err == nil
				}
			}
			continue
		case c == '-':
			c = '+'
		case c == '_':
			c = '/'
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '+', c == '/':
		default:
			continue
		}
		padding = 0
		digits.WriteByte(c)
	}
	out, err := base64.StdEncoding.DecodeString(digits.String())
	return out, err == nil
}
