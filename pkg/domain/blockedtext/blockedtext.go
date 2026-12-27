// Package blockedtext keeps the texts of the calls a guardrail refused: they are in no log, and stored
// encrypted in the database instead. They are only stored: nothing in the proxy reads them back.
package blockedtext

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

// Call is a call that a guardrail refused, as it is stored in the clear: who made it and what refused it,
// but nothing of what was written in it.
type Call struct {
	// ID is the one the call's log names (see callback.CallID): never one that a client wrote a text in.
	ID string
	At time.Time
	// ExpiresAt is when it is no longer to be kept, zero for never.
	ExpiresAt time.Time
	// KeyHash is the virtual key's; never that of a master key.
	KeyHash, KeyAlias string
	UserID, TeamID    string
	GuardrailName     string
	// Mode is when the guardrail ran: pre_call, during_call, post_call or logging_only.
	Mode string
	// Direction is what was refused: Input or Output.
	Direction Direction
	CallType  string
	// Model is the model group the client asked for.
	Model string
}

// Direction is the side of a call.
type Direction string

// The directions.
const (
	Input  Direction = "input"
	Output Direction = "output"
)

// Texts are what is encrypted of a refused call.
type Texts struct {
	// Refused are the texts the guardrail refused, as it was given them.
	Refused []string `json:"texts"`
	// Request is the conversation of the request.
	Request any `json:"request,omitempty"`
	// Truncated is whether something of them was too long to be stored (see MaxBytes).
	Truncated bool `json:"truncated,omitempty"`
}

// MaxBytes is how much of a call's texts is stored, in bytes of the JSON that is encrypted: the refused texts first,
// then the request.
const MaxBytes = 1 << 20

// maxDepth is how deep a request is stored.
const maxDepth = 64

// Bounded are the texts within MaxBytes, and how many bytes they are. The strings are shared, not copied.
func (t Texts) Bounded() (Texts, int) {
	b := bounds{left: MaxBytes}
	out := Texts{Refused: make([]string, 0, len(t.Refused))}
	for _, text := range t.Refused {
		if b.left -= perValue; b.left <= 0 {
			b.cut = true
			break
		}
		out.Refused = append(out.Refused, b.text(text))
	}
	if t.Request != nil {
		out.Request = b.value(t.Request, 0)
	}
	out.Truncated = t.Truncated || b.cut
	return out, MaxBytes - b.left
}

// bounds counts what may still be stored.
type bounds struct {
	left int
	cut  bool
}

// text is the start of s that still fits, as JSON writes it.
func (b *bounds) text(s string) string {
	for i, r := range s {
		_, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '"', r == '\\', r == '\b', r == '\f', r == '\n', r == '\r', r == '\t':
			size = 2
		case r < ' ', r == '\u2028', r == '\u2029', r == utf8.RuneError && size == 1:
			size = len(`\u0000`)
		}
		if size > b.left {
			b.left, b.cut = 0, true
			return s[:i]
		}
		b.left -= size
	}
	return s
}

// perValue is what a value costs beside its text: at most the quotes of its name and of itself, a colon and a comma, or
// a flag with them.
const perValue = 9

func (b *bounds) value(v any, depth int) any {
	b.left -= perValue
	if b.left <= 0 || depth > maxDepth {
		b.cut = true
		return nil
	}
	switch n := v.(type) {
	case string:
		return b.text(n)
	case bool, nil:
		return v
	case json.Number, float64, int, int64:
		// a client's number may have any length
		number, err := json.Marshal(n)
		if err != nil || len(number) > b.left {
			b.cut = true
			return nil
		}
		b.left -= len(number)
		return v
	case map[string]any:
		out := make(map[string]any, len(n))
		for k, child := range n {
			if b.left <= 0 {
				b.cut = true
				break
			}
			out[b.text(k)] = b.value(child, depth+1)
		}
		return out
	case []any:
		out := make([]any, 0, len(n))
		for _, child := range n {
			if b.left <= 0 {
				b.cut = true
				break
			}
			out = append(out, b.value(child, depth+1))
		}
		return out
	case []map[string]any:
		list := make([]any, len(n))
		for i, child := range n {
			list[i] = child
		}
		return b.value(list, depth)
	}
	// nothing a request's JSON decodes to
	b.cut = true
	return nil
}

// Row is a refused call as it is stored.
type Row struct {
	// ID is the row's own.
	ID string
	Call
	// Sealed are the encrypted Texts (see Sealer).
	Sealed string
}

// maxField is how many characters of a field are stored in the clear.
const maxField = 255

// stored is c as the database holds it, in every database alike: the times in UTC to the microsecond and
// the fields cut to the length of their columns. What the encryption is bound to must read back the same. The
// fields are copies: one that is a part of a larger text would keep all of that in memory.
func (c Call) stored() Call {
	c.At = c.At.UTC().Truncate(time.Microsecond)
	if !c.ExpiresAt.IsZero() {
		c.ExpiresAt = c.ExpiresAt.UTC().Truncate(time.Microsecond)
	}
	for _, field := range []*string{&c.ID, &c.KeyHash, &c.KeyAlias, &c.UserID, &c.TeamID, &c.GuardrailName, &c.Mode, &c.CallType, &c.Model} {
		// PostgreSQL stores no NUL, and no database text that is not UTF-8
		*field = strings.ReplaceAll(strings.ToValidUTF8(*field, "\uFFFD"), "\x00", "\uFFFD")
		if utf8.RuneCountInString(*field) > maxField {
			*field = string([]rune(*field)[:maxField])
		}
		*field = strings.Clone(*field)
	}
	return c
}

// Store takes the refused calls to store (see Writer). It never waits, and keeps nothing it is given.
type Store interface {
	Add(c Call, texts Texts)
}

// Repository stores the rows.
type Repository interface {
	AddBlockedText(ctx context.Context, row Row) error
}
