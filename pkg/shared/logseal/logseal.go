// Package logseal encrypts the parts of the process's own output (standard output and standard error) that
// may hold a text of a client or a model: its log (Handler) and the spans printed to the console. What is
// written as it is, is listed; every other value is encrypted.
//
// An encrypted value, which docs/callbacks.md describes, is
//
//	enc:v1:<key id>:<base64url, unpadded, of salt (16 bytes) || nonce (12 bytes) || ciphertext || tag (16 bytes)>
//
// It is AES-256-GCM, whose key is HKDF-SHA256(secret, salt, keyInfo) and whose associated data is what stands
// before the last part. The key id is HKDF-SHA256(secret, no salt, keyIDInfo): it tells the secrets apart and
// says nothing of them.
package logseal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync/atomic"
)

const (
	prefix    = "enc:v1:"
	keyInfo   = "meteor-llm/stdout-log/v1/aes-256-gcm"
	keyIDInfo = "meteor-llm/stdout-log/v1/key-id"
	keyIDSize = 8
	saltSize  = 16
	nonceSize = 12
)

// Unsealed stands in the output for a value there is no key to encrypt.
const Unsealed = "[left out: no key to encrypt it with]"

// valuesPerSalt is how many values are encrypted with the key of one salt: a random nonce is safe for up to
// 2^32 values a key, which a busy proxy would pass.
const valuesPerSalt = 1 << 30

// Sealer encrypts values for the output. Without a key, as its zero value has none, it gives Unsealed instead.
type Sealer struct {
	secret  atomic.Pointer[string]
	current atomic.Pointer[salted]
}

// salted is the key of one salt.
type salted struct {
	aead cipher.AEAD
	// bound is the associated data, which the encrypted value starts with
	bound string
	salt  []byte
	used  atomic.Int64
}

// New returns a Sealer whose keys are derived from secret; an empty one is no key.
func New(secret string) *Sealer {
	s := &Sealer{}
	s.SetSecret(secret)
	return s
}

// SetSecret gives s the secret its keys are derived from from now on: a log starts before the config that
// names the secret is read.
func (s *Sealer) SetSecret(secret string) {
	s.secret.Store(&secret)
	s.current.Store(newSalted(secret))
}

// newSalted is a key of its own derived from secret, nil if there is none to derive.
func newSalted(secret string) *salted {
	if secret == "" {
		return nil
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil
	}
	aead, err := newAEAD(secret, salt)
	if err != nil {
		return nil
	}
	id, err := keyID(secret)
	if err != nil {
		return nil
	}
	return &salted{aead: aead, bound: prefix + id + ":", salt: salt}
}

func newAEAD(secret string, salt []byte) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, []byte(secret), salt, keyInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func keyID(secret string) (string, error) {
	id, err := hkdf.Key(sha256.New, []byte(secret), nil, keyIDInfo, keyIDSize)
	return hex.EncodeToString(id), err
}

// Seal is text encrypted, or Unsealed if it cannot be: never the text.
func (s *Sealer) Seal(text string) string {
	k := s.current.Load()
	if k == nil {
		return Unsealed
	}
	if k.used.Add(1) > valuesPerSalt {
		next := newSalted(*s.secret.Load())
		if next == nil {
			return Unsealed
		}
		// another value may have replaced it already: either key is a new one
		s.current.CompareAndSwap(k, next)
		k = next
	}
	out := make([]byte, saltSize+nonceSize, saltSize+nonceSize+len(text)+k.aead.Overhead())
	copy(out, k.salt)
	nonce := out[saltSize:]
	if _, err := rand.Read(nonce); err != nil {
		return Unsealed
	}
	out = k.aead.Seal(out, nonce, []byte(text), []byte(k.bound))
	return k.bound + base64.RawURLEncoding.EncodeToString(out)
}

// Opener decrypts what Sealers encrypted with any of its secrets.
type Opener struct {
	secrets map[string]string // by key id
	// aeads are the keys derived so far, by key id and salt
	aeads map[string]cipher.AEAD
}

// NewOpener returns an Opener with secrets, of which the empty ones are left out.
func NewOpener(secrets ...string) (*Opener, error) {
	o := &Opener{secrets: map[string]string{}, aeads: map[string]cipher.AEAD{}}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		id, err := keyID(secret)
		if err != nil {
			return nil, err
		}
		o.secrets[id] = secret
	}
	if len(o.secrets) == 0 {
		return nil, errors.New("no key to decrypt the log with")
	}
	return o, nil
}

// errNotOpened says nothing of the value: it is one of another key, or was changed.
var errNotOpened = errors.New("the value was not encrypted with one of the keys")

// Open is the text of an encrypted value.
func (o *Opener) Open(value string) (string, error) {
	end := strings.LastIndexByte(value, ':') + 1
	id, ok := strings.CutPrefix(value[:end], prefix)
	id = strings.TrimSuffix(id, ":")
	secret, known := o.secrets[id]
	if !ok || !known {
		return "", errNotOpened
	}
	sealed, err := base64.RawURLEncoding.DecodeString(value[end:])
	if err != nil || len(sealed) < saltSize+nonceSize {
		return "", errNotOpened
	}
	salt := sealed[:saltSize]
	aead := o.aeads[id+string(salt)]
	if aead == nil {
		if aead, err = newAEAD(secret, salt); err != nil {
			return "", err
		}
		if len(o.aeads) >= maxSalts {
			// a log of made-up salts does not fill the memory
			clear(o.aeads)
		}
		o.aeads[id+string(salt)] = aead
	}
	text, err := aead.Open(nil, sealed[saltSize:saltSize+nonceSize], sealed[saltSize+nonceSize:], []byte(value[:end]))
	if err != nil {
		return "", errNotOpened
	}
	return string(text), nil
}

// maxSalts is how many keys an Opener keeps.
const maxSalts = 1024
