//go:build compat

package compat_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// volatile are the keys whose values differ on every call (ids the proxy makes, times); their
// values are compared only for presence and type.
var volatile = map[string]bool{
	"id": true, "created_at": true, "created": true, "completed_at": true, "item_id": true,
	"litellm_call_id": true, "trace_id": true, "startTime": true, "endTime": true,
	"completionStartTime": true, "response_time": true, "end_time": true, "start_time": true,
	"x-litellm-call-id": true, "call_id_hash": true, "request_id": true, "litellm_trace_id": true,
	"parent_otel_span": true, "api_call_start_time": true, "llm_api_duration_ms": true,
	"litellm_overhead_time_ms": true, "queue_time_seconds": true, "timestamp": true,
	"updated_at": true, "expires": true,
}

// timestamp is a time written as a string; its digits are volatile but its format is compared.
var timestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}`)

// seconds is the seconds of a time and its fraction, if any.
var seconds = regexp.MustCompile(`(\d{2}:\d{2}:\d{2})(\.\d+)?`)

// volatileValue is what a volatile value is compared as: its type, or a timestamp's format. Python's
// isoformat() writes six fraction digits unless the microseconds are 0, so no fraction and six digits
// are one format.
func volatileValue(v any) string {
	if s, ok := v.(string); ok && timestamp.MatchString(s) {
		s = seconds.ReplaceAllStringFunc(s, func(m string) string {
			sec, frac, _ := strings.Cut(m, ".")
			if frac == "" || len(frac) == 6 {
				return sec + ".[microseconds]"
			}
			return m
		})
		return "<time " + strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return '0'
			}
			return r
		}, s) + ">"
	}
	return fmt.Sprintf("<%T>", v)
}

// decode reads JSON keeping numbers as written.
func decode(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// errorTexts are the keys of an error's text in the logged payload. The text of an error (these, and
// the message of an "error" object) is meteor-llm's own wording, not LiteLLM's (whose comes from
// Python's exceptions): it is compared only for presence and type. An error's type, code and status
// are compared as they are.
var errorTexts = map[string]bool{"error_str": true, "error_message": true}

// normalize replaces volatile values and error texts with their type.
func normalize(v any) any {
	return normalizeIn(v, false)
}

// normalizeIn normalizes v; inError says v is the value of an "error" key.
func normalizeIn(v any, inError bool) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			text := errorTexts[k] || inError && k == "message"
			// a listed model's id is its name and its created a constant of LiteLLM's, not a time
			fixed := (k == "id" || k == "created") && x["object"] == "model"
			if (volatile[k] || text) && item != nil && !fixed {
				out[k] = volatileValue(item)
				if id, ok := item.(string); ok && k == "id" && x["object"] == "response" && strings.HasPrefix(id, "resp_") {
					// a Responses API response's id is the proxy's encoding of the provider's: whether it
					// is one is compared
					out[k] = "<string resp_>"
				}
				continue
			}
			out[k] = normalizeIn(item, k == "error")
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeIn(item, false)
		}
		return out
	}
	return v
}

// diffJSON lists where got (meteor-llm) differs from want (LiteLLM), one line per JSON path.
func diffJSON(at string, want, got any) []string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: litellm=%s meteor=%s", at, short(want), short(got))}
		}
		var out []string
		for _, k := range unionKeys(w, g) {
			wv, wok := w[k]
			gv, gok := g[k]
			switch {
			case !gok:
				out = append(out, fmt.Sprintf("%s.%s: only litellm=%s", at, k, short(wv)))
			case !wok:
				out = append(out, fmt.Sprintf("%s.%s: only meteor=%s", at, k, short(gv)))
			default:
				out = append(out, diffJSON(at+"."+k, wv, gv)...)
			}
		}
		return out
	case []any:
		g, ok := got.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s: litellm=%s meteor=%s", at, short(want), short(got))}
		}
		var out []string
		for i := range max(len(w), len(g)) {
			p := fmt.Sprintf("%s[%d]", at, i)
			switch {
			case i >= len(g):
				out = append(out, fmt.Sprintf("%s: only litellm=%s", p, short(w[i])))
			case i >= len(w):
				out = append(out, fmt.Sprintf("%s: only meteor=%s", p, short(g[i])))
			default:
				out = append(out, diffJSON(p, w[i], g[i])...)
			}
		}
		return out
	}
	if fmt.Sprint(want) != fmt.Sprint(got) || fmt.Sprintf("%T", want) != fmt.Sprintf("%T", got) {
		return []string{fmt.Sprintf("%s: litellm=%s meteor=%s", at, short(want), short(got))}
	}
	return nil
}

func unionKeys(a, b map[string]any) []string {
	var keys []string
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func short(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	s := string(b)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// sseEvent is one event of a stream.
type sseEvent struct {
	Event string `json:"event,omitempty"`
	Data  any    `json:"data"`
}

// parseSSE splits a stream into its events; data that is JSON is decoded.
func parseSSE(b []byte) []any {
	var out []any
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	for block := range strings.SplitSeq(text, "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		var ev sseEvent
		var data []string
		for line := range strings.SplitSeq(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event:"):
				ev.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		raw := strings.Join(data, "\n")
		if v, err := decode([]byte(raw)); err == nil {
			ev.Data = v
		} else {
			ev.Data = raw
		}
		out = append(out, map[string]any{"event": ev.Event, "data": ev.Data})
	}
	return out
}

// body is a response or request body as compared: decoded JSON, a list of SSE events, or text.
func body(contentType string, b []byte) any {
	if strings.HasPrefix(contentType, "text/event-stream") {
		return parseSSE(b)
	}
	if v, err := decode(b); err == nil {
		return v
	}
	return string(b)
}

// allowed drops the differences whose JSON path (before the colon) matches one of the patterns. In a
// pattern "[*]" stands for any array index and a trailing "*" for any rest of the path.
func allowed(diffs []string, patterns []string) []string {
	res := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		q := regexp.QuoteMeta(p)
		q = strings.ReplaceAll(q, `\[\*\]`, `\[\d+\]`)
		if rest, ok := strings.CutSuffix(q, `\*`); ok {
			q = rest + ".*"
		}
		res[i] = regexp.MustCompile("^" + q + "$")
	}
	var out []string
	for _, d := range diffs {
		at, _, _ := strings.Cut(d, ": ")
		if !slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(at) }) {
			out = append(out, d)
		}
	}
	return out
}

// settled drops the differences between two of the values a race in LiteLLM can end with (see
// compatCase.raced).
func settled(diffs []string, raced map[string][]string) []string {
	return slices.DeleteFunc(diffs, func(d string) bool {
		at, _, _ := strings.Cut(d, ": ")
		for _, litellm := range raced[at] {
			for _, meteor := range raced[at] {
				if d == fmt.Sprintf("%s: litellm=%s meteor=%s", at, short(litellm), short(meteor)) {
					return true
				}
			}
		}
		return false
	})
}
