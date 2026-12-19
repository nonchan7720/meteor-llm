package converse

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

// The golden cases are written by testdata/gen/gen.py from LiteLLM v1.113.0 itself (see the command
// in that file). Every case must match exactly, after replacing generated ids and timestamps the
// generator also replaced. A case listed in goldenPending is a known deviation documented in doc.go;
// it must still fail, so the list cannot go stale.

var goldenPending = map[string]string{
	"response/reasoning tag in text": "LiteLLM estimates reasoning tokens of <think> text with token_counter (tiktoken); this port uses ceil(runes/4)",
}

// JSON objects serialised into strings (Python's json.dumps) keep the key order the client sent;
// a decoded map[string]any has none, so this port writes sorted keys. The native output schema
// (outputConfig...jsonSchema.schema, a json.dumps of the client's schema) is therefore always
// compared after parsing, and goldenKeyOrder lists the other cases whose expected output holds
// such a string; there those strings are compared after parsing and everything else still exactly.
// A listed case must differ byte-for-byte, so the list cannot go stale.
var goldenKeyOrder = map[string]bool{
	"response/json mode tool": true,
}

// goldenParseJSONStrings replaces every string that holds a JSON object with its parsed value.
func goldenParseJSONStrings(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = goldenParseJSONStrings(e)
		}
	case []any:
		for i, e := range x {
			x[i] = goldenParseJSONStrings(e)
		}
	case string:
		var obj map[string]any
		if strings.HasPrefix(x, "{") && json.Unmarshal([]byte(x), &obj) == nil {
			return map[string]any{"<json>": obj}
		}
	}
	return v
}

type goldenError struct {
	Type    string `json:"type"`
	Status  *int   `json:"status"`
	Message string `json:"message"`
}

func loadGolden[T any](t *testing.T, name string) []T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "golden", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var cases []T
	if err := dec.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

var goldenUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// goldenNormalize turns a value into its JSON form (decoded without UseNumber, so 1 and 1.0
// compare equal as Python's json does not distinguish them on the wire either) with the generated
// parts replaced.
func goldenNormalize(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	goldenParseSchemaStrings(out)
	goldenNormalizeResponse(out)
	if m, ok := out.(map[string]any); ok {
		chunks, _ := m["chunks"].([]any)
		for _, c := range chunks {
			goldenNormalizeResponse(c)
		}
	}
	return out
}

// goldenParseSchemaStrings parses every jsonSchema.schema string (see goldenKeyOrder).
func goldenParseSchemaStrings(v any) {
	switch x := v.(type) {
	case map[string]any:
		if js, ok := x["jsonSchema"].(map[string]any); ok {
			if schema, ok := js["schema"].(string); ok {
				js["schema"] = goldenParseJSONStrings(schema)
			}
		}
		for _, e := range x {
			goldenParseSchemaStrings(e)
		}
	case []any:
		for _, e := range x {
			goldenParseSchemaStrings(e)
		}
	}
}

// goldenNormalizeResponse replaces the generated parts of one response or stream chunk.
func goldenNormalizeResponse(out any) {
	if m, ok := out.(map[string]any); ok {
		if id, ok := m["id"].(string); ok && len(id) > 9 && id[:9] == "chatcmpl-" {
			m["id"] = "<id>"
		}
		if _, ok := m["created"]; ok {
			m["created"] = float64(0)
		}
		choices, _ := m["choices"].([]any)
		for _, c := range choices {
			choice, _ := c.(map[string]any)
			for _, key := range []string{"message", "delta"} {
				msg, _ := choice[key].(map[string]any)
				calls, _ := msg["tool_calls"].([]any)
				for _, call := range calls {
					tc, _ := call.(map[string]any)
					if id, ok := tc["id"].(string); ok && goldenUUID.MatchString(id) {
						tc["id"] = "<uuid>"
					}
				}
			}
		}
	}
}

// goldenMessages are meteor-llm's messages for the cases LiteLLM fails (go test -update rewrites them).
func goldenMessages(t *testing.T) *translatetest.Messages {
	t.Helper()
	return translatetest.LoadMessages(t, filepath.Join("testdata", "messages.golden.json"))
}

// goldenCheck compares got with the case's expectation and handles goldenPending. A failure must
// answer as LiteLLM's (status, class and how the logs group it), in meteor-llm's own words (messages).
func goldenCheck(t *testing.T, messages *translatetest.Messages, kind, name string, want any, wantErr *goldenError, got any, err error) {
	t.Helper()
	var problem string
	switch {
	case wantErr != nil && err == nil:
		problem = "want error " + wantErr.Message + ", got " + goldenJSON(t, got)
	case wantErr != nil:
		if wantErr.Status == nil {
			t.Fatalf("the golden error of %s/%s has no status", kind, name)
		}
		msg := translatetest.CheckError(t, err, translatetest.LiteLLMError{Status: *wantErr.Status, Class: wantErr.Type, Message: wantErr.Message})
		messages.Check(t, kind+"/"+name, msg)
	case err != nil:
		problem = "unexpected error: " + err.Error()
	default:
		g, w := goldenNormalize(t, got), goldenNormalize(t, want)
		if goldenKeyOrder[kind+"/"+name] {
			if reflect.DeepEqual(g, w) {
				t.Errorf("%s/%s matches byte-for-byte: remove it from goldenKeyOrder", kind, name)
			}
			g, w = goldenParseJSONStrings(g), goldenParseJSONStrings(w)
		}
		if !reflect.DeepEqual(g, w) {
			problem = "mismatch\n got: " + goldenJSON(t, g) + "\nwant: " + goldenJSON(t, w)
		}
	}
	reason, pending := goldenPending[kind+"/"+name]
	switch {
	case pending && problem == "":
		t.Errorf("%s/%s passes but is listed in goldenPending (%s): remove it", kind, name, reason)
	case pending:
		t.Skipf("known deviation: %s", reason)
	case problem != "":
		t.Error(problem)
	}
}

func goldenJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type paramsCase struct {
	Name  string         `json:"name"`
	Model string         `json:"model"`
	Chat  map[string]any `json:"chat"`
	Want  map[string]any `json:"want"`
	Error *goldenError   `json:"error"`
}

func TestGoldenParams(t *testing.T) {
	t.Parallel()
	messages := goldenMessages(t)
	for _, c := range loadGolden[paramsCase](t, "params") {
		t.Run(c.Name, func(t *testing.T) {
			got, err := MapParams(c.Model, c.Chat, translate.RequestOptions{})
			goldenCheck(t, messages, "params", c.Name, c.Want, c.Error, got, err)
		})
	}
}

type requestCase struct {
	Name     string         `json:"name"`
	Model    string         `json:"model"`
	Chat     map[string]any `json:"chat"`
	Optional map[string]any `json:"optional"`
	Messages []any          `json:"messages"`
	Want     map[string]any `json:"want"`
	Error    *goldenError   `json:"error"`
}

func TestGoldenRequest(t *testing.T) {
	t.Parallel()
	messages := goldenMessages(t)
	for _, c := range loadGolden[requestCase](t, "request") {
		t.Run(c.Name, func(t *testing.T) {
			got, err := Request(c.Model, c.Messages, c.Optional, translate.RequestOptions{})
			goldenCheck(t, messages, "request", c.Name, c.Want, c.Error, got, err)
		})
	}
}

type responseCase struct {
	Name     string         `json:"name"`
	Model    string         `json:"model"`
	Optional map[string]any `json:"optional"`
	Messages []any          `json:"messages"`
	Body     map[string]any `json:"body"`
	Want     map[string]any `json:"want"`
	Error    *goldenError   `json:"error"`
}

func TestGoldenResponse(t *testing.T) {
	t.Parallel()
	messages := goldenMessages(t)
	for _, c := range loadGolden[responseCase](t, "response") {
		t.Run(c.Name, func(t *testing.T) {
			got, err := Response(c.Model, c.Body, c.Messages, c.Optional)
			goldenCheck(t, messages, "response", c.Name, c.Want, c.Error, got, err)
		})
	}
}

type streamCase struct {
	Name     string           `json:"name"`
	Model    string           `json:"model"`
	Optional map[string]any   `json:"optional"`
	Payloads []map[string]any `json:"payloads"`
	Want     []map[string]any `json:"want"`
}

func TestGoldenStream(t *testing.T) {
	t.Parallel()
	messages := goldenMessages(t)
	for _, c := range loadGolden[streamCase](t, "stream") {
		t.Run(c.Name, func(t *testing.T) {
			s := NewStream(c.Model, c.Optional)
			got := []any{}
			var wantErr *goldenError
			var gotErr error
			want := make([]any, 0, len(c.Want))
			for _, w := range c.Want {
				if e, ok := w["error"]; ok {
					raw, _ := json.Marshal(e)
					wantErr = &goldenError{}
					_ = json.Unmarshal(raw, wantErr)
					break
				}
				want = append(want, w)
			}
			for _, p := range c.Payloads {
				chunk, err := s.Chunk(p)
				if err != nil {
					gotErr = err
					break
				}
				got = append(got, chunk)
			}
			if wantErr != nil && gotErr != nil {
				// The chunks before the error must match too.
				goldenCheck(t, messages, "stream", c.Name, map[string]any{"chunks": want}, nil, map[string]any{"chunks": got}, nil)
				goldenCheck(t, messages, "stream", c.Name, nil, wantErr, nil, gotErr)
				return
			}
			goldenCheck(t, messages, "stream", c.Name, map[string]any{"chunks": want}, wantErr, map[string]any{"chunks": got}, gotErr)
		})
	}
}
