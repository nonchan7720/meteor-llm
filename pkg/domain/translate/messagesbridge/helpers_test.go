package messagesbridge_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messagesbridge"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

// mbModel is the upstream model of the requests LiteLLM's tests build with _make_request.
const mbModel = "openai.gpt-5.1-codex"

// mbAbsent is the expected value of a field the translation must leave out.
const mbAbsent = "<absent>"

// mbDecode decodes s as the proxy does, numbers as json.Number.
func mbDecode(t *testing.T, s string) any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return v
}

func mbObject(t *testing.T, s string) map[string]any {
	t.Helper()
	m, ok := mbDecode(t, s).(map[string]any)
	if !ok {
		t.Fatalf("not a JSON object: %s", s)
	}
	return m
}

// mbCanon is v as compact JSON with sorted keys and plain numbers, so values compare as JSON.
func mbCanon(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var plain any
	if err := json.Unmarshal(b, &plain); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	b, err = json.Marshal(plain)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// mbSameJSON fails the test unless got equals the JSON want.
func mbSameJSON(t *testing.T, got any, want string) {
	t.Helper()
	if g, w := mbCanon(t, got), mbCanon(t, mbDecode(t, want)); g != w {
		t.Errorf("got  %s\nwant %s", g, w)
	}
}

// mbRequest is LiteLLM's _make_request: a one-turn request with the given top-level fields.
func mbRequest(t *testing.T, fields string) map[string]any {
	t.Helper()
	body := mbObject(t, `{"model": "openai.gpt-5.1-codex", "messages": [{"role": "user", "content": "hello"}], "max_tokens": 1024}`)
	if fields != "" {
		maps.Copy(body, mbObject(t, fields))
	}
	return body
}

// mbTranslate translates body and fails the test on an error.
func mbTranslate(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	out, err := messagesbridge.ToResponsesRequest(body, mbModel, translate.RequestOptions{})
	if err != nil {
		t.Fatalf("ToResponsesRequest: %v", err)
	}
	return out
}

// mbField checks out[key] against want, or that it is left out when want is mbAbsent.
func mbField(t *testing.T, out map[string]any, key, want string) {
	t.Helper()
	got, ok := out[key]
	if want == mbAbsent {
		if ok {
			t.Errorf("%s: got %s, want it left out", key, mbCanon(t, got))
		}
		return
	}
	if !ok {
		t.Errorf("%s: left out, want %s", key, want)
		return
	}
	mbSameJSON(t, got, want)
}

// mbInput is the Responses input the messages (a JSON list) translate to.
func mbInput(t *testing.T, messages string) any {
	t.Helper()
	return mbTranslate(t, mbRequest(t, `{"messages": `+messages+`}`))["input"]
}

// mbRejected translates body, expects a 400 HTTPError and returns its message.
func mbRejected(t *testing.T, body map[string]any) string {
	t.Helper()
	_, err := messagesbridge.ToResponsesRequest(body, mbModel, translate.RequestOptions{})
	httpErr, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		t.Fatalf("want a *hook.HTTPError, got %v", err)
	}
	if httpErr.StatusCode != 400 {
		t.Errorf("status %d, want 400", httpErr.StatusCode)
	}
	msg, _ := httpErr.MessageAndFields()
	if p := translatetest.Pythonisms(msg); len(p) > 0 {
		t.Errorf("the message says %q: %s", p, msg)
	}
	return msg
}

// mbContains fails the test unless s contains every part.
func mbContains(t *testing.T, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Errorf("%q does not contain %q", s, p)
		}
	}
}

// mbItems is the input items of one JSON list as objects.
func mbItems(t *testing.T, v any) []map[string]any {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %s", mbCanon(t, v))
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("not an object: %s", mbCanon(t, item))
		}
		out = append(out, m)
	}
	return out
}

// mbTypes is the "type" of each item.
func mbTypes(t *testing.T, v any) []string {
	t.Helper()
	var out []string
	for _, item := range mbItems(t, v) {
		s, _ := item["type"].(string)
		out = append(out, s)
	}
	return out
}

// mbSortRequired sorts every "required" list in v, the order Go maps cannot keep.
func mbSortRequired(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if list, ok := val.([]any); ok && k == "required" {
				names := make([]string, 0, len(list))
				for _, n := range list {
					s, _ := n.(string)
					names = append(names, s)
				}
				slices.Sort(names)
				sorted := make([]any, len(names))
				for i, n := range names {
					sorted[i] = n
				}
				out[k] = sorted
				continue
			}
			out[k] = mbSortRequired(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = mbSortRequired(val)
		}
		return out
	default:
		return v
	}
}
