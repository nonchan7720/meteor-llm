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

// model is the upstream model of the requests LiteLLM's tests build with _make_request.
const model = "openai.gpt-5.1-codex"

// absent is the expected value of a field the translation must leave out.
const absent = "<absent>"

// decode decodes s as the proxy does, numbers as json.Number.
func decode(t *testing.T, s string) any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return v
}

func object(t *testing.T, s string) map[string]any {
	t.Helper()
	m, ok := decode(t, s).(map[string]any)
	if !ok {
		t.Fatalf("not a JSON object: %s", s)
	}
	return m
}

// canon is v as compact JSON with sorted keys and plain numbers, so values compare as JSON.
func canon(t *testing.T, v any) string {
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

// sameJSON fails the test unless got equals the JSON want.
func sameJSON(t *testing.T, got any, want string) {
	t.Helper()
	if g, w := canon(t, got), canon(t, decode(t, want)); g != w {
		t.Errorf("got  %s\nwant %s", g, w)
	}
}

// request is LiteLLM's _make_request: a one-turn request with the given top-level fields.
func request(t *testing.T, fields string) map[string]any {
	t.Helper()
	body := object(t, `{"model": "openai.gpt-5.1-codex", "messages": [{"role": "user", "content": "hello"}], "max_tokens": 1024}`)
	if fields != "" {
		maps.Copy(body, object(t, fields))
	}
	return body
}

// mustTranslate translates body and fails the test on an error.
func mustTranslate(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	out, err := messagesbridge.ToResponsesRequest(body, model, translate.RequestOptions{})
	if err != nil {
		t.Fatalf("ToResponsesRequest: %v", err)
	}
	return out
}

// field checks out[key] against want, or that it is left out when want is absent.
func field(t *testing.T, out map[string]any, key, want string) {
	t.Helper()
	got, ok := out[key]
	if want == absent {
		if ok {
			t.Errorf("%s: got %s, want it left out", key, canon(t, got))
		}
		return
	}
	if !ok {
		t.Errorf("%s: left out, want %s", key, want)
		return
	}
	sameJSON(t, got, want)
}

// input is the Responses input the messages (a JSON list) translate to.
func input(t *testing.T, messages string) any {
	t.Helper()
	return mustTranslate(t, request(t, `{"messages": `+messages+`}`))["input"]
}

// rejected translates body, expects a 400 HTTPError and returns its message.
func rejected(t *testing.T, body map[string]any) string {
	t.Helper()
	_, err := messagesbridge.ToResponsesRequest(body, model, translate.RequestOptions{})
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

// contains fails the test unless s contains every part.
func contains(t *testing.T, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Errorf("%q does not contain %q", s, p)
		}
	}
}

// items is the input items of one JSON list as objects.
func items(t *testing.T, v any) []map[string]any {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %s", canon(t, v))
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("not an object: %s", canon(t, item))
		}
		out = append(out, m)
	}
	return out
}

// types is the "type" of each item.
func types(t *testing.T, v any) []string {
	t.Helper()
	var out []string
	for _, item := range items(t, v) {
		s, _ := item["type"].(string)
		out = append(out, s)
	}
	return out
}

// sortRequired sorts every "required" list in v, the order Go maps cannot keep.
func sortRequired(v any) any {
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
			out[k] = sortRequired(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = sortRequired(val)
		}
		return out
	default:
		return v
	}
}
