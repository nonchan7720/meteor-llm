package bedrockinvoke

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// golden is testdata/golden.json: what LiteLLM's own code makes of each case, recorded by
// testdata/gen/gen.sh inside LiteLLM's image.
type golden struct {
	// Capabilities are LiteLLM's capability probes of model ids its cost map does not name.
	Capabilities map[string]goldenCapabilities `json:"capabilities"`
	Requests     []struct {
		Name   string         `json:"name"`
		Model  string         `json:"model"`
		Header *string        `json:"header"`
		Body   map[string]any `json:"body"`
		Want   *struct {
			Path string         `json:"path"`
			Body map[string]any `json:"body"`
		} `json:"want"`
		Error *goldenError `json:"error"`
	} `json:"requests"`
	Streams []struct {
		Name      string           `json:"name"`
		Chunks    []map[string]any `json:"chunks"`
		Exception []string         `json:"exception"`
		Events    []struct {
			Event string         `json:"event"`
			Data  map[string]any `json:"data"`
		} `json:"events"`
		Error *goldenError `json:"error"`
	} `json:"streams"`
	Responses []struct {
		Name string         `json:"name"`
		Body map[string]any `json:"body"`
		Want map[string]any `json:"want"`
	} `json:"responses"`
}

type goldenError struct {
	Status  int    `json:"status"`
	Type    string `json:"type"` // the class of LiteLLM's exception
	Message string `json:"message"`
}

// liteLLM is the failure as translatetest checks it.
func (e *goldenError) liteLLM() translatetest.LiteLLMError {
	return translatetest.LiteLLMError{Status: e.Status, Class: e.Type, Message: e.Message}
}

// messagesGolden is meteor-llm's wording of the errors of the golden cases (go test -update rewrites it).
const messagesGolden = "testdata/messages.golden.json"

type goldenCapabilities struct {
	Reasoning          bool     `json:"reasoning"`
	Adaptive           bool     `json:"adaptive"`
	AlwaysOn           bool     `json:"alwaysOn"`
	OnByDefault        bool     `json:"onByDefault"`
	LegacyThinking     bool     `json:"legacyThinking"`
	Sampling           bool     `json:"sampling"`
	MidSystem          bool     `json:"midSystem"`
	Efforts            []string `json:"efforts"`
	EffortParam        bool     `json:"effortParam"`
	OutputConfig       bool     `json:"outputConfig"`
	Ceiling            string   `json:"ceiling"`
	ToolSearch         bool     `json:"toolSearch"`
	PerTurnControl     bool     `json:"perTurnControl"`
	NativeOutput       bool     `json:"nativeOutput"`
	NativeOutputOptIn  bool     `json:"nativeOutputOptIn"`
	NativeOutputMapped bool     `json:"nativeOutputMapped"`
	CacheTTL           bool     `json:"cacheTTL"`
}

func loadGolden(t *testing.T) golden {
	t.Helper()
	b, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	var g golden
	if err := d.Decode(&g); err != nil {
		t.Fatal(err)
	}
	return g
}

// canon is v as compact JSON with sorted keys. A text block holding a JSON object, as the inlined output schema, is compared as JSON: LiteLLM keeps the
// schema's key order, which a Go map does not have.
func canon(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(normalized(jsonvalue.Clone(v)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func normalized(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if text, ok := x["text"].(string); ok && x["type"] == "text" && strings.HasPrefix(text, "{") {
			d := json.NewDecoder(strings.NewReader(text))
			d.UseNumber()
			var parsed map[string]any
			if d.Decode(&parsed) == nil {
				x["text"] = parsed
			}
		}
		for k, val := range x {
			x[k] = normalized(val)
		}
	case []any:
		for i, val := range x {
			x[i] = normalized(val)
		}
	}
	return v
}

func TestInvokeGoldenRequests(t *testing.T) {
	t.Parallel()
	messages := translatetest.LoadMessages(t, messagesGolden)
	for _, c := range loadGolden(t).Requests {
		t.Run(c.Name, func(t *testing.T) {
			header := http.Header{}
			if c.Header != nil {
				header.Set("Anthropic-Beta", *c.Header)
			}
			got, err := InvokeRequest(c.Model, jsonvalue.Map(jsonvalue.Clone(c.Body)), header, translate.RequestOptions{})
			if c.Error != nil {
				messages.Check(t, "requests/"+c.Name, translatetest.CheckError(t, err, c.Error.liteLLM()))
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if g, w := canon(t, got.Body), canon(t, c.Want.Body); g != w {
				t.Fatalf("body\n got %s\nwant %s", g, w)
			}
		})
	}
}

func TestInvokeGoldenStreams(t *testing.T) {
	t.Parallel()
	messages := translatetest.LoadMessages(t, messagesGolden)
	for _, c := range loadGolden(t).Streams {
		t.Run(c.Name, func(t *testing.T) {
			s := NewInvokeStream()
			got := []MessagesEvent{}
			for _, chunk := range c.Chunks {
				got = append(got, s.Chunk(jsonvalue.Map(jsonvalue.Clone(chunk)))...)
			}
			if c.Exception != nil {
				payload, _ := json.Marshal(map[string]any{"message": c.Exception[1]})
				err := InvokeStreamException(c.Exception[0], payload)
				messages.Check(t, "streams/"+c.Name, translatetest.CheckError(t, err, c.Error.liteLLM()))
			} else {
				got = append(got, s.Close()...)
			}
			want := make([]MessagesEvent, 0, len(c.Events))
			for _, e := range c.Events {
				want = append(want, MessagesEvent{Name: e.Event, Data: e.Data})
			}
			if g, w := canon(t, got), canon(t, want); g != w {
				t.Fatalf("events\n got %s\nwant %s", g, w)
			}
		})
	}
}

func TestInvokeGoldenResponses(t *testing.T) {
	t.Parallel()
	for _, c := range loadGolden(t).Responses {
		t.Run(c.Name, func(t *testing.T) {
			if g, w := canon(t, InvokeResponse(jsonvalue.Map(jsonvalue.Clone(c.Body)))), canon(t, c.Want); g != w {
				t.Fatalf("body\n got %s\nwant %s", g, w)
			}
		})
	}
}

// TestInvokeGoldenCapabilities checks the fallback rules a model id the cost map does not name gets its
// capabilities from. An ARN is left out: LiteLLM's Python probes read it differently from the Rust
// transformation it runs, whose output the request goldens hold.
func TestInvokeGoldenCapabilities(t *testing.T) {
	t.Parallel()
	for model, w := range loadGolden(t).Capabilities {
		if strings.HasPrefix(model, "arn:") {
			continue
		}
		t.Run(model, func(t *testing.T) {
			c := modelCapabilities(model)
			got := goldenCapabilities{
				Reasoning: c.reasoning, Adaptive: c.adaptive, AlwaysOn: c.alwaysOn, OnByDefault: c.onByDefault,
				LegacyThinking: c.legacyThinking, Sampling: c.sampling, MidSystem: c.midSystem, Efforts: []string{},
				EffortParam: c.effortParam, OutputConfig: c.outputConfig, Ceiling: c.ceiling, ToolSearch: c.toolSearch,
				PerTurnControl: c.perTurnControl, NativeOutput: c.nativeOutput,
				NativeOutputOptIn: c.nativeOutputOptIn, NativeOutputMapped: c.nativeOutputMapped,
				CacheTTL: c.cacheTTL,
			}
			for _, level := range effortLevels {
				if c.supportsEffort(level) {
					got.Efforts = append(got.Efforts, level)
				}
			}
			if !reflect.DeepEqual(got, w) {
				t.Fatalf("got  %+v\nwant %+v", got, w)
			}
		})
	}
}

// TestRequestCacheTTL checks the ttl of each cache_control: only a model with a price for a cache write
// above an hour takes one, "5m" or "1h"; the log's request has the tools, and the messages once sent, as
// they are sent.
func TestRequestCacheTTL(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ model, ttl, want string }{
		{"anthropic.claude-3-haiku-20240307-v1:0", "1h", `{"type":"ephemeral"}`},
		{"us.anthropic.claude-sonnet-4-5-20250929-v1:0", "1h", `{"ttl":"1h","type":"ephemeral"}`},
		{"us.anthropic.claude-sonnet-4-5-20250929-v1:0", "5m", `{"ttl":"5m","type":"ephemeral"}`},
		{"us.anthropic.claude-sonnet-4-5-20250929-v1:0", "30m", `{"type":"ephemeral"}`},
		{"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-sonnet-4-5-20250929-v1:0", "1h",
			`{"ttl":"1h","type":"ephemeral"}`},
		// the fallback rules for an id the cost map does not name say nothing of a ttl
		{"anthropic.claude-opus-4-6-20990101-v1:0", "1h", `{"type":"ephemeral"}`},
	} {
		t.Run(c.model+"/"+c.ttl, func(t *testing.T) {
			block := func() []any {
				return []any{map[string]any{"type": "text", "text": "s", "cache_control": map[string]any{"type": "ephemeral", "ttl": c.ttl, "scope": "global"}}}
			}
			body := map[string]any{
				"max_tokens": json.Number("10"), "system": block(), "tools": block(),
				"messages": []any{map[string]any{"role": "user", "content": block()}},
			}
			got, err := InvokeRequest(c.model, body, http.Header{}, translate.RequestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for name, req := range map[string]map[string]any{"body": got.Body, "logged": got.Logged} {
				content := jsonvalue.Maps(req["messages"])[0]["content"]
				for field, v := range map[string]any{"system": req["system"], "tools": req["tools"], "messages": content} {
					b, _ := json.Marshal(jsonvalue.Maps(v)[0]["cache_control"])
					if string(b) != c.want {
						t.Errorf("%s: cache_control of %s %s, want %s", name, field, b, c.want)
					}
				}
			}
			if cc := body["system"].([]any)[0].(map[string]any)["cache_control"].(map[string]any); cc["scope"] != "global" {
				t.Error("the client's request was changed")
			}
		})
	}
}

func TestRequestWithoutMaxTokens(t *testing.T) {
	t.Parallel()
	// the proxy's own check, before any transformation (test/compat messages/no-max-tokens)
	for _, maxTokens := range []any{nil, "absent"} {
		body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
		if maxTokens == nil {
			body["max_tokens"] = nil
		}
		_, err := InvokeRequest("anthropic.claude-3-haiku-20240307-v1:0", body, http.Header{}, translate.RequestOptions{})
		msg := translatetest.CheckError(t, err, translatetest.LiteLLMError{Status: http.StatusBadRequest,
			Message: "anthropic_messages: Missing required parameter: 'max_tokens'."})
		if msg != "missing required parameter: max_tokens" {
			t.Errorf("max_tokens %v: %s", maxTokens, msg)
		}
	}
}

// The schema inlined into the last user turn keeps the key order of the client's body.
func TestRequestInlinesSchemaInOrder(t *testing.T) {
	t.Parallel()
	for name, client := range map[string]string{
		"output_format": `{"max_tokens":10,"messages":[{"role":"user","content":"hi"}],"output_format":{"type":"json_schema","schema":` +
			`{"type":"object","required":["b"],"properties":{"b":{"type":"string","enum":["é"]},"a":{"anyOf":[{"type":"null"},{"minimum":1.0,"const":2}]}}}}}`,
		"output_config": `{"max_tokens":10,"messages":[{"role":"user","content":"hi"}],"output_config":{"format":{"type":"json_schema","schema":` +
			`{"type":"object","required":["b"],"properties":{"b":{"type":"string","enum":["é"]},"a":{"anyOf":[{"type":"null"},{"minimum":1.0,"const":2}]}}}}}}`,
	} {
		var body map[string]any
		dec := json.NewDecoder(strings.NewReader(client))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		got, err := InvokeRequest("anthropic.claude-3-haiku-20240307-v1:0", body, http.Header{}, translate.RequestOptions{Client: []byte(client)})
		if err != nil {
			t.Fatal(err)
		}
		want := `{"type": "object", "required": ["b"], "properties": {"b": {"type": "string", "enum": ["\u00e9"]}, ` +
			`"a": {"anyOf": [{"type": "null"}, {"minimum": 1.0, "const": 2}]}}}`
		for of, req := range map[string]map[string]any{"body": got.Body, "logged": got.Logged} {
			blocks := jsonvalue.Maps(jsonvalue.Maps(req["messages"])[0]["content"])
			if len(blocks) != 2 || blocks[1]["text"] != want {
				t.Errorf("%s: %s %v, want %s", name, of, blocks, want)
			}
		}
	}
}
