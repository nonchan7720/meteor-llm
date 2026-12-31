// Package logseal encrypts the parts of the process's own output (standard output and standard error) that
// may hold a text of a client or a model: its log (Handler) and the spans printed to the console. What is
// written as it is, is listed; every other value is encrypted.
//
// An encrypted value, which docs/callbacks.md describes, is
//
//	enc:v1:<base64url of slow salt (16 bytes)>:<base64url of salt (16 bytes) || nonce (12 bytes) || ciphertext || tag (16 bytes)>
//
// base64url is unpadded. It is AES-256-GCM, whose key is HKDF-SHA256(root, salt, keyInfo) and whose associated data is
// what stands before the last part, with root = scrypt(secret, slow salt, N=32768, r=8, p=3, 32 bytes). The slow salt is
// random for each process, so that no table of guesses made in advance helps, and scrypt makes each guess slow.
package logseal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/slowkey"
)

const (
	prefix    = "enc:v1:"
	keyInfo   = "meteor-llm/stdout-log/v1/aes-256-gcm"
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
	current atomic.Pointer[salted]
}

// salted is the key of one salt.
type salted struct {
	root slowkey.Root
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
// names the secret is read. It takes some tenths of a second.
func (s *Sealer) SetSecret(secret string) {
	if secret == "" {
		s.current.Store(nil)
		return
	}
	slow, err := slowSalt()
	if err != nil {
		s.current.Store(nil)
		return
	}
	root, err := slowkey.New(secret, string(slow))
	if err != nil {
		s.current.Store(nil)
		return
	}
	s.current.Store(newSalted(root, prefix+base64.RawURLEncoding.EncodeToString(slow)+":"))
}

// slowSalt is scrypt's salt of this process: one for all its Sealers, as each takes long.
var slowSalt = sync.OnceValues(func() ([]byte, error) {
	salt := make([]byte, saltSize)
	_, err := rand.Read(salt)
	return salt, err
})

// newSalted is a key of its own derived from root, nil if it cannot be derived.
func newSalted(root slowkey.Root, bound string) *salted {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil
	}
	aead, err := newAEAD(root, salt)
	if err != nil {
		return nil
	}
	return &salted{root: root, aead: aead, bound: bound, salt: salt}
}

func newAEAD(root slowkey.Root, salt []byte) (cipher.AEAD, error) {
	key, err := root.Derive(salt, keyInfo, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal is text encrypted, or Unsealed if it cannot be: never the text.
func (s *Sealer) Seal(text string) string {
	k := s.current.Load()
	if k == nil {
		return Unsealed
	}
	if k.used.Add(1) > valuesPerSalt {
		next := newSalted(k.root, k.bound)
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
	secrets []string
	// aeads are the keys derived so far, one for each secret, by the slow salt and the salt
	aeads map[string][]cipher.AEAD
}

// NewOpener returns an Opener with secrets, of which the empty ones are left out.
func NewOpener(secrets ...string) (*Opener, error) {
	o := &Opener{aeads: map[string][]cipher.AEAD{}}
	for _, secret := range secrets {
		if secret != "" && !slices.Contains(o.secrets, secret) {
			o.secrets = append(o.secrets, secret)
		}
	}
	if len(o.secrets) == 0 {
		return nil, errors.New("no key to decrypt the log with")
	}
	return o, nil
}

// errNotOpened says nothing of the value: it is one of another key, or was changed.
var errNotOpened = errors.New("the value was not encrypted with one of the keys")

// Open is the text of an encrypted value. The first one of a process takes some tenths of a second for each secret.
func (o *Opener) Open(value string) (string, error) {
	end := strings.LastIndexByte(value, ':') + 1
	slow, ok := strings.CutPrefix(value[:end], prefix)
	if !ok {
		return "", errNotOpened
	}
	slowSalt, err := base64.RawURLEncoding.DecodeString(strings.TrimSuffix(slow, ":"))
	if err != nil || len(slowSalt) != saltSize {
		return "", errNotOpened
	}
	sealed, err := base64.RawURLEncoding.DecodeString(value[end:])
	if err != nil || len(sealed) < saltSize+nonceSize {
		return "", errNotOpened
	}
	aeads, err := o.keys(slowSalt, sealed[:saltSize])
	if err != nil {
		return "", err
	}
	for _, aead := range aeads {
		if text, err := aead.Open(nil, sealed[saltSize:saltSize+nonceSize], sealed[saltSize+nonceSize:], []byte(value[:end])); err == nil {
			return string(text), nil
		}
	}
	return "", errNotOpened
}

// keys are those of the secrets with the salts.
func (o *Opener) keys(slowSalt, salt []byte) ([]cipher.AEAD, error) {
	of := string(slowSalt) + string(salt)
	if aeads, ok := o.aeads[of]; ok {
		return aeads, nil
	}
	var aeads []cipher.AEAD
	for _, secret := range o.secrets {
		root, err := slowkey.New(secret, string(slowSalt))
		if err != nil {
			return nil, err
		}
		aead, err := newAEAD(root, salt)
		if err != nil {
			return nil, err
		}
		aeads = append(aeads, aead)
	}
	if len(o.aeads) >= maxSalts {
		// a log of made-up salts does not fill the memory
		clear(o.aeads)
	}
	o.aeads[of] = aeads
	return aeads, nil
}

// maxSalts is how many pairs of salts an Opener keeps the keys of.
const maxSalts = 1024
