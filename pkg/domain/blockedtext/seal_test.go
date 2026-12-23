package blockedtext

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"
	"weak"
)

var errSealed = errors.New("the blocked text cannot be decrypted")

// open are the texts of row. Only the tests read a row back: the proxy cannot.
func (s *Sealer) open(row Row) (Texts, error) {
	parts := strings.Split(row.Sealed, ".")
	if len(parts) != 3 || parts[0] != version || parts[1] != s.keyID {
		return Texts{}, errSealed
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(b) < s.aead.NonceSize() {
		return Texts{}, errSealed
	}
	nonce, sealed := b[:s.aead.NonceSize()], b[s.aead.NonceSize():]
	plain, err := s.aead.Open(nil, nonce, sealed, boundTo(row, s.keyID))
	if err != nil {
		return Texts{}, errSealed
	}
	var out Texts
	if err := json.Unmarshal(plain, &out); err != nil {
		return Texts{}, errSealed
	}
	return out, nil
}

// quick derives keys from the secret it is, at once.
type quick string

func (q quick) Derive(salt []byte, info string, n int) ([]byte, error) {
	return hkdf.Key(sha256.New, []byte(q), salt, info, n)
}

func sealer(t *testing.T, secret string) *Sealer {
	t.Helper()
	s, err := NewSealer(quick(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call() Call {
	return Call{ID: "call-1", At: time.Date(2026, 1, 2, 3, 4, 5, 6789, time.FixedZone("", 3600)), KeyHash: "h", KeyAlias: "a", UserID: "u",
		TeamID: "t", GuardrailName: "g", Mode: "pre_call", Direction: Input, CallType: "acompletion", Model: "gpt"}
}

func TestSeal(t *testing.T) {
	t.Parallel()
	s := sealer(t, "sk-1")
	texts := Texts{Refused: []string{"the secret plan"}, Request: []any{map[string]any{"role": "user", "content": "the secret plan"}}}
	row, err := s.Seal("row-1", call(), texts)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(row); strings.Contains(string(b), "secret") {
		t.Errorf("in the clear: %s", b)
	}
	if got, err := s.open(row); err != nil || !reflect.DeepEqual(got, texts) {
		t.Errorf("%+v %v", got, err)
	}
	again, err := s.Seal("row-1", call(), texts)
	if err != nil || again.Sealed == row.Sealed {
		t.Errorf("sealed alike twice (%v): the nonce is not random", err)
	}
}

// A text opens with its key and in its row only, and only unchanged.
func TestSealedTextIsBound(t *testing.T) {
	t.Parallel()
	s := sealer(t, "sk-1")
	row, err := s.Seal("row-1", call(), Texts{Refused: []string{"the secret plan"}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Seal("row-2", call(), Texts{Refused: []string{"another"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sealer(t, "sk-2").open(row); err == nil {
		t.Error("opened with another key")
	}
	for name, change := range map[string]func(*Row){
		"swapped":   func(r *Row) { r.Sealed = other.Sealed },
		"id":        func(r *Row) { r.ID = "row-2" },
		"call":      func(r *Row) { r.Call.ID = "x" },
		"time":      func(r *Row) { r.At = r.At.Add(time.Microsecond) },
		"key":       func(r *Row) { r.KeyHash = "x" },
		"alias":     func(r *Row) { r.KeyAlias = "x" },
		"user":      func(r *Row) { r.UserID = "x" },
		"team":      func(r *Row) { r.TeamID = "x" },
		"guardrail": func(r *Row) { r.GuardrailName = "x" },
		"mode":      func(r *Row) { r.Mode = "x" },
		"direction": func(r *Row) { r.Direction = Output },
		"call type": func(r *Row) { r.CallType = "x" },
		"model":     func(r *Row) { r.Model = "x" },
		"moved":     func(r *Row) { r.KeyHash, r.KeyAlias = "ha", "" },
		"version":   func(r *Row) { r.Sealed = "v2" + r.Sealed[2:] },
		"flipped": func(r *Row) {
			i := strings.LastIndex(r.Sealed, ".") + 20
			c := byte('A')
			if r.Sealed[i] == c {
				c = 'B'
			}
			r.Sealed = r.Sealed[:i] + string(c) + r.Sealed[i+1:]
		},
		"cut": func(r *Row) { r.Sealed = r.Sealed[:len(r.Sealed)-4] },
	} {
		changed := row
		change(&changed)
		if _, err := s.open(changed); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
}

// What is stored in the clear is cut to its columns before the text is bound to it.
func TestStored(t *testing.T) {
	t.Parallel()
	c := call()
	c.KeyAlias, c.UserID = strings.Repeat("あ", 300), "a\x00b\xff"
	got := c.stored()
	if utf8.RuneCountInString(got.KeyAlias) != 255 || got.UserID != "a\uFFFDb\uFFFD" {
		t.Errorf("alias of %d, user %q", utf8.RuneCountInString(got.KeyAlias), got.UserID)
	}
	if !got.At.Equal(time.Date(2026, 1, 2, 2, 4, 5, 6000, time.UTC)) || got.At.Location() != time.UTC {
		t.Errorf("at %v", got.At)
	}
}

// body is a text of n bytes, and whether it stays in memory. One collection may find it on a stack that has not
// let go of it yet.
func body(n int) (string, func() bool) {
	b := bytes.Repeat([]byte("a"), n)
	p := weak.Make(&b[0])
	return unsafe.String(&b[0], n), func() bool {
		for range 20 {
			runtime.GC()
			if p.Value() == nil {
				return false
			}
			time.Sleep(time.Millisecond)
		}
		return true
	}
}

// The fields of a stored call do not keep the text they are parts of.
func TestStoredHoldsNoOtherText(t *testing.T) {
	t.Parallel()
	text, held := body(1 << 20)
	c := call()
	c.Model, c.KeyAlias = text[:3], text[:300]
	c = c.stored()
	text = ""
	if held() {
		t.Error("the text is kept by its parts")
	}
	runtime.KeepAlive(&c)
	_ = text
}

func TestBounded(t *testing.T) {
	t.Parallel()
	small := Texts{Refused: []string{"a"}, Request: []any{map[string]any{"role": "user", "content": []any{"a", json.Number("1"), nil, true}}}}
	if got, _ := small.Bounded(); !reflect.DeepEqual(got, small) {
		t.Errorf("a small text became %+v", got)
	}
	long := strings.Repeat("あ", MaxBytes)
	many := make([]any, MaxBytes)
	nested := any("x")
	for range 1000 {
		nested = []any{nested}
	}
	for name, texts := range map[string]Texts{
		"long text":    {Refused: []string{"first", long, "last"}, Request: []any{long}},
		"long request": {Refused: []string{"first"}, Request: []any{map[string]any{"content": long}}},
		"many values":  {Refused: []string{"first"}, Request: many},
		"deep":         {Refused: []string{"first"}, Request: nested},
	} {
		got, _ := texts.Bounded()
		b, err := json.Marshal(got)
		if err != nil || !got.Truncated || got.Refused[0] != "first" || len(b) > MaxBytes+1024 || !utf8.Valid(b) {
			t.Errorf("%s: %d bytes, truncated %v, %v", name, len(b), got.Truncated, err)
		}
	}
}
