package nativeparams_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/nativeparams"
)

// A native Responses provider gets model, input and the Responses API's own fields that are not
// null, the metadata OpenAI takes and the stream options it has; LiteLLM's own fields never. The fields
// of extra_body are apart.
func TestResponses(t *testing.T) {
	t.Parallel()
	body := map[string]any{
		"model": "gpt", "input": "hi", "temperature": 0.5, "top_p": nil, "fastest_response": true,
		"num_retries": 2, "stop": []any{"x"}, "unknown": 1,
		"metadata":       map[string]any{"b": "2", "a": "1", "num": 1, "hidden_params": "h"},
		"extra_body":     map[string]any{"foo": 1, "temperature": 0.3},
		"stream_options": map[string]any{"include_usage": true, "include_obfuscation": false},
	}
	got := nativeparams.Responses(body, []string{"b", "a"})
	want := map[string]any{
		"model": "gpt", "input": "hi", "temperature": 0.5,
		"metadata":       map[string]any{"b": "2", "a": "1"},
		"stream_options": map[string]any{"include_obfuscation": false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if extra := nativeparams.ExtraBody(body); !reflect.DeepEqual(extra, map[string]any{"foo": 1, "temperature": 0.3}) {
		t.Errorf("extra body %v", extra)
	}
	// stream options the Responses API has not are not sent
	if got := nativeparams.Responses(map[string]any{"stream_options": map[string]any{"include_usage": true}}, nil); len(got) != 0 {
		t.Errorf("stream options %v", got)
	}
	// a metadata that is no object is not sent
	if got := nativeparams.Responses(map[string]any{"model": "gpt", "metadata": "x"}, nil); got["metadata"] != nil {
		t.Errorf("metadata %v", got["metadata"])
	}
}

// A chat reasoning_effort is the reasoning of a Responses request that has none.
func TestReasoning(t *testing.T) {
	t.Parallel()
	low := map[string]any{"effort": "low"}
	for _, tt := range []struct {
		body map[string]any
		want any
	}{
		{map[string]any{"reasoning_effort": "low"}, low},
		{map[string]any{"reasoning": nil, "reasoning_effort": map[string]any{"effort": "low", "summary": "auto"}}, map[string]any{"effort": "low", "summary": "auto"}},
		{map[string]any{"reasoning": low, "reasoning_effort": "high"}, low},
		{map[string]any{"reasoning_effort": nil}, nil},
	} {
		got := nativeparams.Responses(tt.body, nil)
		if !reflect.DeepEqual(got["reasoning"], tt.want) || got["reasoning_effort"] != nil {
			t.Errorf("%v: got %v, want %v", tt.body, got, tt.want)
		}
	}
}

// OpenAI takes the first 16 string values of the metadata, in the client's order.
func TestOpenAIMetadata(t *testing.T) {
	t.Parallel()
	metadata := map[string]any{}
	var order []string
	for i := 17; i >= 1; i-- {
		k := fmt.Sprintf("k%02d", i)
		metadata[k] = "v"
		order = append(order, k)
	}
	got := nativeparams.OpenAIMetadata(metadata, order)
	if len(got) != 16 || got["k17"] != "v" || got["k01"] != nil {
		t.Errorf("got %v", got)
	}
	// without the client's order, the keys go sorted
	if got := nativeparams.OpenAIMetadata(metadata, nil); len(got) != 16 || got["k01"] != "v" || got["k17"] != nil {
		t.Errorf("sorted: got %v", got)
	}
}

// A native Messages provider gets model, messages and the Messages API's own fields that are not
// null, with the metadata's user_id alone; extra_body is not sent.
func TestMessages(t *testing.T) {
	t.Parallel()
	body := map[string]any{
		"model": "claude", "messages": []any{}, "max_tokens": 5, "top_k": nil, "fastest_response": true,
		"n": 1, "extra_body": map[string]any{"foo": 1},
		"metadata": map[string]any{"user_id": "u", "plain": "z"},
	}
	want := map[string]any{"model": "claude", "messages": []any{}, "max_tokens": 5, "metadata": map[string]any{"user_id": "u"}}
	if got := nativeparams.Messages(body); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// a metadata without user_id is sent empty
	got := nativeparams.Messages(map[string]any{"model": "claude", "metadata": map[string]any{"plain": "z"}})
	if !reflect.DeepEqual(got["metadata"], map[string]any{}) {
		t.Errorf("metadata %v", got["metadata"])
	}
}

// The metadata's keys keep the order the client sent them in, a key sent twice its first place.
func TestMetadataOrder(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		raw  string
		want []string
	}{
		{`{"metadata":{"b":1,"a":{"x":2},"c":[1],"b":3}}`, []string{"b", "a", "c"}},
		{`{"metadata":{"a":1},"metadata":{"z":1,"y":2}}`, []string{"z", "y"}},
		{`{"model":"x"}`, nil},
		{`{"metadata":"s"}`, nil},
		{`not json`, nil},
	} {
		if got := nativeparams.MetadataOrder([]byte(tt.raw)); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.raw, got, tt.want)
		}
	}
}

// The fields of extra_body go over the request, but for the model and the stream the proxy decides.
func TestExtraBody(t *testing.T) {
	t.Parallel()
	body := map[string]any{"extra_body": map[string]any{"foo": 1, "model": "other", "stream": true}}
	if got := nativeparams.ExtraBody(body); !reflect.DeepEqual(got, map[string]any{"foo": 1}) {
		t.Errorf("got %v", got)
	}
	if got := nativeparams.ExtraBody(map[string]any{"extra_body": "x"}); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}
