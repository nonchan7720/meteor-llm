package callback

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// withoutMasked is ev as the callbacks get it when a guardrail masked something of the call: without what it
// masked (hook.Request.Masked), wherever the call repeats it. The guardrail's own rewrite reaches the texts it
// checked; a provider may quote the request a during_call guardrail masked meanwhile, and an answer may repeat
// a name in what no guardrail reads (its reasoning, a tool's arguments, a citation).
func withoutMasked(ev *LogEvent) *LogEvent {
	m := NewMask(ev.Request.Masked)
	if m == nil {
		return ev
	}
	out := *ev
	req := *ev.Request
	req.Body, _ = m.value(req.Body).(map[string]any)
	req.RoutingDecision, _ = m.value(req.RoutingDecision).(map[string]any)
	req.Masked = nil
	out.Request = &req
	out.Response = m.value(ev.Response)
	out.Err = m.Err(ev.Err)
	if ev.Payload == nil {
		return &out
	}
	p := *ev.Payload
	p.Messages, p.Response = m.value(p.Messages), m.value(p.Response)
	p.ModelParameters, _ = m.value(p.ModelParameters).(map[string]any)
	p.Metadata.RoutingDecision, _ = m.value(p.Metadata.RoutingDecision).(map[string]any)
	p.GuardrailInfo = slices.Clone(p.GuardrailInfo)
	for i := range p.GuardrailInfo {
		p.GuardrailInfo[i].GuardrailResponse = m.value(p.GuardrailInfo[i].GuardrailResponse)
	}
	if p.ErrorStr != nil {
		p.ErrorStr = new(m.Text(*p.ErrorStr))
	}
	if p.ErrorInformation != nil {
		info := *p.ErrorInformation
		info.ErrorMessage = m.Text(info.ErrorMessage)
		info.NormalizedError = OptionalString(m.Text(string(info.NormalizedError)))
		p.ErrorInformation = &info
	}
	out.Payload = &p
	return &out
}

// maskedWord stands for what a guardrail masked where its own rewrite does not reach.
const maskedWord = "[REDACTED]"

// structural are the fields of a request or an answer that name things of the API, not what was written.
var structural = map[string]bool{
	"id": true, "object": true, "type": true, "role": true, "model": true, "status": true, "finish_reason": true,
	"stop_reason": true, "call_id": true, "tool_call_id": true, "tool_use_id": true, "action": true,
}

// Mask takes words out of texts; nil takes none.
type Mask struct{ words *regexp.Regexp }

// NewMask is the mask of words, nil without any. A word of letters or digits is found as a word of its own
// only: a short one (an age) is part of unrelated ones.
func NewMask(words []string) *Mask {
	words = slices.DeleteFunc(slices.Clone(words), func(w string) bool { return strings.TrimSpace(w) == "" })
	if len(words) == 0 {
		return nil
	}
	// the longest first, so that none is taken out in parts
	slices.SortFunc(words, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b)) })
	var out strings.Builder
	for i, w := range slices.Compact(words) {
		if i > 0 {
			out.WriteString("|")
		}
		if first, _ := utf8.DecodeRuneInString(w); isWord(first) {
			out.WriteString(`\b`)
		}
		out.WriteString(regexp.QuoteMeta(w))
		if last, _ := utf8.DecodeLastRuneInString(w); isWord(last) {
			out.WriteString(`\b`)
		}
	}
	re, err := regexp.Compile(out.String())
	if err != nil {
		return nil
	}
	return &Mask{re}
}

// isWord is whether \b tells r from what is around it.
func isWord(r rune) bool {
	return r == '_' || '0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
}

// Text is s without the words.
func (m *Mask) Text(s string) string {
	if m == nil {
		return s
	}
	return m.words.ReplaceAllLiteralString(s, maskedWord)
}

// JSON is data, of JSON or else plain text, without the words.
func (m *Mask) JSON(data []byte) []byte {
	if m == nil || len(data) == 0 {
		return data
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return []byte(m.Text(string(data)))
	}
	before, err := json.Marshal(v)
	if err != nil {
		return []byte(m.Text(string(data)))
	}
	after, err := json.Marshal(m.value(v))
	if err != nil || bytes.Equal(before, after) {
		return data
	}
	return after
}

// value is a copy of v without the words, but for its structural fields.
func (m *Mask) value(v any) any {
	switch n := v.(type) {
	case string:
		return m.Text(n)
	case map[string]any:
		if n == nil {
			return n
		}
		out := make(map[string]any, len(n))
		for k, child := range n {
			if s, ok := child.(string); ok && structural[k] {
				out[k] = s
				continue
			}
			out[k] = m.value(child)
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = m.value(child)
		}
		return out
	case []map[string]any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = m.value(child)
		}
		return out
	}
	return v
}

// Err is err without the words, of the same kind; err itself when it has none.
func (m *Mask) Err(err error) error {
	if m == nil || err == nil {
		return err
	}
	se, ok := errors.AsType[*hook.ServiceError](err)
	if ok && bytes.Equal(m.JSON(se.Body), se.Body) && !m.words.MatchString(err.Error()) || !ok && !m.words.MatchString(err.Error()) {
		return err
	}
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		out := *he
		out.Detail = m.value(he.Detail)
		return &out
	}
	if ok {
		out := *se
		out.Message = m.Text(se.Message)
		out.Body = m.JSON(se.Body)
		out.Fields, _ = m.value(se.Fields).(map[string]any)
		return &out
	}
	if me, ok := errors.AsType[*hook.ModifyResponseError](err); ok {
		out := *me
		out.Message = m.Text(me.Message)
		out.OriginalResponse, _ = m.value(me.OriginalResponse).(map[string]any)
		return &out
	}
	return errors.New(m.Text(err.Error()))
}
