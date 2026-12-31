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
	"slices"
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
	if len(parts) != 3 || parts[0] != version || parts[1] != s.salt {
		return Texts{}, errSealed
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(b) < s.aead.NonceSize() {
		return Texts{}, errSealed
	}
	nonce, sealed := b[:s.aead.NonceSize()], b[s.aead.NonceSize():]
	plain, err := s.aead.Open(nil, nonce, sealed, boundTo(row, s.salt))
	if err != nil {
		return Texts{}, errSealed
	}
	var out Texts
	if err := json.Unmarshal(plain, &out); err != nil {
		return Texts{}, errSealed
	}
	return out, nil
}

// salt is that of the sealed text.
func salt(t *testing.T, sealed string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(strings.Split(sealed, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// quick derives keys from the secret it is, at once.
type quick string

func (q quick) Derive(salt []byte, info string, n int) ([]byte, error) {
	return hkdf.Key(sha256.New, []byte(q), salt, info, n)
}

func sealer(t *testing.T, secret string) *Sealer {
	t.Helper()
	s, err := NewSealer(func(salt []byte) (Keys, error) { return quick(secret + string(salt)), nil })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call() Call {
	return Call{ID: "call-1", At: time.Date(2026, 1, 2, 3, 4, 5, 6789, time.FixedZone("", 3600)), ExpiresAt: time.Date(2026, 2, 2, 3, 4, 5, 6789, time.UTC), KeyHash: "h", KeyAlias: "a", UserID: "u",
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

// Nobody can prepare guesses of a secret: every process has a salt of its own, which its rows say.
func TestSealerHasASalt(t *testing.T) {
	t.Parallel()
	var salts [2][]byte
	for i := range salts {
		row, err := sealer(t, "sk-1").Seal("row-1", call(), Texts{})
		if err != nil {
			t.Fatal(err)
		}
		salts[i] = salt(t, row.Sealed)
	}
	if len(salts[0]) != 16 || bytes.Equal(salts[0], salts[1]) {
		t.Errorf("salts %x", salts)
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
	another := sealer(t, "sk-2")
	another.salt = s.salt
	if _, err := another.open(row); err == nil {
		t.Error("opened with another key")
	}
	for name, change := range map[string]func(*Row){
		"swapped":   func(r *Row) { r.Sealed = other.Sealed },
		"id":        func(r *Row) { r.ID = "row-2" },
		"call":      func(r *Row) { r.Call.ID = "x" },
		"time":      func(r *Row) { r.At = r.At.Add(time.Microsecond) },
		"expiry":    func(r *Row) { r.ExpiresAt = r.ExpiresAt.Add(time.Microsecond) },
		"no expiry": func(r *Row) { r.ExpiresAt = time.Time{} },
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
	if want := time.Date(2026, 2, 2, 3, 4, 5, 6000, time.UTC); !got.ExpiresAt.Equal(want) {
		t.Errorf("until %v", got.ExpiresAt)
	}
	c.ExpiresAt = time.Time{}
	if got := c.stored(); !got.ExpiresAt.IsZero() {
		t.Errorf("until %v", got.ExpiresAt)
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
	s := sealer(t, "sk-1")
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
	letters := strings.Repeat("a", MaxBytes)
	for name, texts := range map[string]Texts{
		"long number":        {Refused: []string{"first"}, Request: []any{json.Number("0." + strings.Repeat("1", MaxBytes))}},
		"long numbers":       {Refused: []string{"first"}, Request: slices.Repeat([]any{json.Number("0." + strings.Repeat("1", 1000))}, 5000)},
		"numbers":            {Refused: []string{"first"}, Request: slices.Repeat([]any{-1.2345678901234567e-300}, MaxBytes)},
		"empty texts":        {Refused: append([]string{"first"}, make([]string, MaxBytes)...)},
		"HTML":               {Refused: []string{"first", strings.Repeat("<>&", MaxBytes)}},
		"control characters": {Refused: []string{"first", strings.Repeat("\x01\n\"\\", MaxBytes)}},
		"line separators":    {Refused: []string{"first", strings.Repeat("\u2028", MaxBytes)}},
		"no UTF-8":           {Refused: []string{"first", strings.Repeat("\xff", MaxBytes)}},
		"names":              {Refused: []string{"first"}, Request: slices.Repeat([]any{map[string]any{"\x01": false, "\x02": map[string]any{}}}, MaxBytes)},
		"long name":          {Refused: []string{"first"}, Request: map[string]any{letters: letters}},
		"long text":          {Refused: []string{"first", long, "last"}, Request: []any{long}},
		"long request":       {Refused: []string{"first"}, Request: []any{map[string]any{"content": long}}},
		"many values":        {Refused: []string{"first"}, Request: many},
		"deep":               {Refused: []string{"first"}, Request: nested},
	} {
		got, _ := texts.Bounded()
		row, err := s.Seal("row-1", call(), got)
		if err != nil {
			t.Fatal(err)
		}
		size := base64.RawURLEncoding.DecodedLen(len(row.Sealed)) - len(row.Call.ID)
		if opened, err := s.open(row); err != nil || !got.Truncated || opened.Refused[0] != "first" || size > MaxBytes+128 {
			t.Errorf("%s: %d bytes, truncated %v, %v", name, size, got.Truncated, err)
		}
		if fits := name != "deep" && name != "long number"; fits && size < MaxBytes/4 {
			t.Errorf("%s: only %d bytes", name, size)
		}
	}
}
