// Package slowkey derives keys from a secret that may be weak, such as a master key a person chose.
package slowkey

import (
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"sync"

	"golang.org/x/crypto/scrypt"
)

// The parameters of scrypt: 32 MiB of memory and some tenths of a second for a guess.
const (
	costN = 1 << 15
	costR = 8
	costP = 3
	size  = 32
)

// Root is what the keys of one purpose are derived from. Who sees a text encrypted with one of them, or an id
// derived beside it, can try guesses of the secret no faster than scrypt runs.
type Root struct{ root []byte }

// made are the roots made so far, by what they are of: one takes long to make.
var made sync.Map

type origin struct{ secret, purpose string }

// New is scrypt(secret, salt purpose). It takes long the first time, so it is for the start of a program. The
// purpose, a constant, keeps the keys of one use from being those of another.
func New(secret, purpose string) (Root, error) {
	if secret == "" {
		return Root{}, errors.New("no secret to derive a key from")
	}
	of := origin{secret, purpose}
	if root, ok := made.Load(of); ok {
		return root.(Root), nil //nolint:errcheck,forcetypeassert // what is stored below
	}
	b, err := scrypt.Key([]byte(secret), []byte(purpose), costN, costR, costP, size)
	if err != nil {
		return Root{}, err
	}
	root := Root{root: b}
	made.Store(of, root)
	return root, nil
}

// Derive is HKDF-SHA256 of the root with salt and info, n bytes long.
func (r Root) Derive(salt []byte, info string, n int) ([]byte, error) {
	return hkdf.Key(sha256.New, r.root, salt, info, n)
}
