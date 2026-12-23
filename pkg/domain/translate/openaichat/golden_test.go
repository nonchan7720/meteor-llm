package openaichat

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

// The golden cases of testdata/gen/gen.py: what LiteLLM sends api.openai.com for a Chat
// Completions call on an OpenAI model, and what it makes of the answer.

type goldenError struct {
	Class   string `json:"class"`
	Status  int    `json:"status"`
	Message string `json:"message"`
}

type requestCase struct {
	Name       string         `json:"name"`
	Model      string         `json:"model"`
	Messages   []any          `json:"messages"`
	Params     map[string]any `json:"params"`
	DropParams bool           `json:"drop_params"`
	ModelInfo  map[string]any `json:"model_info"`
	BaseModel  string         `json:"base_model"`
	Stream     bool           `json:"stream"`
	Want       struct {
		Path  string         `json:"path"`
		Body  map[string]any `json:"body"`
		Error *goldenError   `json:"error"`
	} `json:"want"`
}

func loadGolden[T any](t *testing.T, name string) []T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGoldenRequests(t *testing.T) {
	messages := translatetest.LoadMessages(t, filepath.Join("testdata", "messages.golden.json"))
	for _, c := range loadGolden[requestCase](t, "requests.json") {
		t.Run(c.Name, func(t *testing.T) {
			if c.Want.Path != "" {
				t.Skipf("LiteLLM sends this call to %s (the Responses API bridge, not ported)", c.Want.Path)
			}
			params := maps.Clone(c.Params)
			if c.Stream {
				params["stream"] = true
			}
			call, err := Request(c.Model, c.Messages, params, Options{BaseModel: c.BaseModel, DropParams: c.DropParams,
				Levels: effortlevels.Of(llm.Deployment{Info: c.ModelInfo})})
			if c.Want.Error != nil {
				if err == nil {
					t.Fatalf("want error %s, got %s", c.Want.Error.Message, jsonText(t, call.Body))
				}
				msg := translatetest.CheckError(t, err, translatetest.LiteLLMError{Status: c.Want.Error.Status, Class: c.Want.Error.Class, Message: c.Want.Error.Message})
				messages.Check(t, "request/"+c.Name, msg)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if call.JSONMode {
				t.Error("JSON mode on an OpenAI model")
			}
			if got, want := normalizeJSON(t, call.Body), normalizeJSON(t, c.Want.Body); !reflect.DeepEqual(got, want) {
				t.Errorf("mismatch\n got: %s\nwant: %s", jsonText(t, got), jsonText(t, want))
			}
		})
	}
}

type responseCase struct {
	Name   string         `json:"name"`
	Reply  map[string]any `json:"reply"`
	Raw    *string        `json:"raw"`
	Status int            `json:"status"`
	Want   struct {
		Response map[string]any `json:"response"`
		Error    *goldenError   `json:"error"`
	} `json:"want"`
}

func TestGoldenResponses(t *testing.T) {
	for _, c := range loadGolden[responseCase](t, "responses.json") {
		t.Run(c.Name, func(t *testing.T) {
			got, err := Response(c.Reply, false)
			if err != nil {
				t.Fatal(err)
			}
			if g, w := normalizeJSON(t, got), normalizeJSON(t, c.Want.Response); !reflect.DeepEqual(g, w) {
				t.Errorf("mismatch\n got: %s\nwant: %s", jsonText(t, g), jsonText(t, w))
			}
		})
	}
}

func TestResponseWithoutChoices(t *testing.T) {
	_, err := Response(map[string]any{"id": "x"}, false)
	if err == nil {
		t.Fatal("want an error")
	}
	if p := translatetest.Pythonisms(err.Error()); len(p) > 0 {
		t.Errorf("the message says %q: %s", p, err)
	}
}

// errorCase is a response case whose reply is OpenAI's error (testdata/errors.json): a JSON body
// (reply) or a text one (raw).
type errorCase struct {
	Name   string  `json:"name"`
	Reply  any     `json:"reply"`
	Raw    *string `json:"raw"`
	Status int     `json:"status"`
	Want   struct {
		Error goldenError `json:"error"`
	} `json:"want"`
}

func TestGoldenErrors(t *testing.T) {
	for _, c := range loadGolden[errorCase](t, "errors.json") {
		t.Run(c.Name, func(t *testing.T) {
			body := ""
			if c.Raw != nil {
				body = *c.Raw
			} else {
				// json.dumps of the reply, as the recorder sends it: Python keeps the keys' order,
				// which the golden file has too.
				body = pythonJSON(t, c.Name)
			}
			status, class, message := MapError(c.Status, body)
			want := c.Want.Error
			if status != want.Status || class != want.Class || message != want.Message {
				t.Errorf("got %d %s %q\nwant %d %s %q", status, class, message, want.Status, want.Class, want.Message)
			}
		})
	}
}

// pythonJSON is the reply of error case name as the recorder sent it, keys in their order: the
// raw text of that reply in errors.json.
func pythonJSON(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "errors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		var n string
		_ = json.Unmarshal(c["name"], &n)
		if n == name {
			return string(c["reply"])
		}
	}
	t.Fatalf("no case %s", name)
	return ""
}

type streamCase struct {
	Name   string           `json:"name"`
	Events []map[string]any `json:"events"`
	Want   struct {
		Chunks []map[string]any `json:"chunks"`
	} `json:"want"`
}

// streamHeldBack are the events of a case LiteLLM's stream wrapper passes nothing on of, which
// StreamChunk does not port (see the package doc).
var streamHeldBack = map[string][]int{
	// a delta of nothing but refusal text, after the first chunk
	"refusal": {1},
}

// TestGoldenStreams checks the choices of each chunk StreamChunk passes on against those of the
// chunks LiteLLM's stream wrapper yields (testdata/streams.json). The rest of a chunk (its created
// time, the model the caller named, its usage's cost) is LiteLLM's own.
func TestGoldenStreams(t *testing.T) {
	for _, c := range loadGolden[streamCase](t, "streams.json") {
		t.Run(c.Name, func(t *testing.T) {
			var events []map[string]any
			for i, e := range c.Events {
				if !slices.Contains(streamHeldBack[c.Name], i) {
					events = append(events, e)
				}
			}
			if len(events) != len(c.Want.Chunks) {
				t.Fatalf("%d events, LiteLLM yields %d chunks", len(events), len(c.Want.Chunks))
			}
			for i, e := range events {
				got := StreamChunk(e)
				want := c.Want.Chunks[i]
				if g, w := choiceTexts(got), choiceTexts(want); !reflect.DeepEqual(g, w) {
					t.Errorf("chunk %d: %v\nLiteLLM's %v", i, g, w)
				}
				for _, k := range []string{"id", "object", "system_fingerprint", "service_tier"} {
					if !reflect.DeepEqual(got[k], want[k]) {
						t.Errorf("chunk %d: %s %v, LiteLLM's %v", i, k, got[k], want[k])
					}
				}
				if _, ok := want["usage"]; ok != (got["usage"] != nil) {
					t.Errorf("chunk %d: usage %v, LiteLLM's %v", i, got["usage"], want["usage"])
				}
			}
		})
	}
}

// choiceTexts are what a reader takes of a chunk's choices: their content, refusal, role, finish
// reason, annotations, logprobs and tool calls' ids, names and arguments.
func choiceTexts(chunk map[string]any) []map[string]any {
	var out []map[string]any
	choices, _ := chunk["choices"].([]any)
	for _, c := range choices {
		choice, _ := c.(map[string]any)
		delta, _ := choice["delta"].(map[string]any)
		m := map[string]any{"finish_reason": choice["finish_reason"], "content": delta["content"], "role": delta["role"],
			"refusal": delta["refusal"], "annotations": normalize(delta["annotations"]), "logprobs": normalize(choice["logprobs"])}
		calls, _ := delta["tool_calls"].([]any)
		for _, tc := range calls {
			call, _ := tc.(map[string]any)
			fn, _ := call["function"].(map[string]any)
			m["call:"+toString(call["id"])+":"+jsonString(call["index"])] = []any{fn["name"], fn["arguments"]}
		}
		out = append(out, m)
	}
	return out
}

func normalize(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

func jsonString(v any) string {
	raw, _ := json.Marshal(v)
	return strings.TrimSpace(string(raw))
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}

func normalizeJSON(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
