package midstream

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// Usage is the usage of a stream cut short.
type Usage struct{ Input, Output, Total int64 }

// Stitch joins the events of the fallbacks that continue a Responses stream to the ones the client
// already has, as LiteLLM does: every event of a fallback follows (its own response.created
// included); sequence numbers keep rising; the whitespace the client already has is not sent again
// at the start of the fallback's text; the final usage adds the usage of the streams cut short.
type Stitch struct {
	// last is the last sequence number sent; -1 before any
	last    int64
	adopted bool
	seam    string
	partial *Usage
	// text is the text the client got
	text strings.Builder
}

// NewStitch starts a stream's stitching.
func NewStitch() *Stitch { return &Stitch{last: -1} }

// Text is the text the client got, of every stream.
func (s *Stitch) Text() string { return s.text.String() }

// Last is the last sequence number sent, -1 before any.
func (s *Stitch) Last() int64 { return s.last }

// Adopt goes on with a fallback continuing text, after a stream that was cut short with usage
// partial (nil for unknown).
func (s *Stitch) Adopt(text string, partial *Usage) {
	s.adopted = true
	s.seam = resendable(text)
	if partial != nil {
		if s.partial == nil {
			s.partial = &Usage{}
		}
		s.partial.Input += partial.Input
		s.partial.Output += partial.Output
		s.partial.Total += partial.Total
	}
}

// Event is an event as the client gets it.
func (s *Stitch) Event(data []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var ev map[string]any
	if dec.Decode(&ev) != nil || ev == nil {
		return data
	}
	changed := false
	if n, ok := integer(ev["sequence_number"]); ok {
		if !s.adopted {
			s.last = max(s.last, n)
		} else {
			s.last = max(s.last+1, n)
			if s.last != n {
				ev["sequence_number"] = json.Number(strconv.FormatInt(s.last, 10))
				changed = true
			}
		}
	}
	switch ev["type"] {
	case "response.output_text.delta":
		changed = s.trimSeam(ev) || changed
		if delta, ok := ev["delta"].(string); ok {
			s.text.WriteString(delta)
		}
	case "response.completed", "response.incomplete", "response.failed":
		changed = s.addUsage(ev) || changed
	}
	if !changed {
		return data
	}
	out, err := translate.Marshal(ev)
	if err != nil {
		return data
	}
	return out
}

// trimSeam drops from a text delta the whitespace the client already has.
func (s *Stitch) trimSeam(ev map[string]any) bool {
	delta, ok := ev["delta"].(string)
	if s.seam == "" || !ok {
		return false
	}
	matched := commonPrefix(delta, s.seam)
	if matched == len(delta) {
		s.seam = s.seam[matched:]
	} else {
		s.seam = ""
	}
	if matched == 0 {
		return false
	}
	ev["delta"] = delta[matched:]
	return true
}

func commonPrefix(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	// whole characters only
	for n > 0 && n < len(a) && !utf8Start(a[n]) {
		n--
	}
	return n
}

func utf8Start(b byte) bool { return b&0xc0 != 0x80 }

// addUsage adds the usage of the streams cut short to a final event's.
func (s *Stitch) addUsage(ev map[string]any) bool {
	resp, ok := ev["response"].(map[string]any)
	if !ok || s.partial == nil {
		return false
	}
	usage, ok := resp["usage"].(map[string]any)
	if !ok {
		return false
	}
	sum := func(key string, partial int64) json.Number {
		n, _ := integer(usage[key])
		return json.Number(strconv.FormatInt(n+partial, 10))
	}
	resp["usage"] = map[string]any{
		"input_tokens":  sum("input_tokens", s.partial.Input),
		"output_tokens": sum("output_tokens", s.partial.Output),
		"total_tokens":  sum("total_tokens", s.partial.Total),
	}
	return true
}
