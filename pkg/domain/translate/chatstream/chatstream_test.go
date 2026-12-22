package chatstream

import (
	"bytes"
	"encoding/json"
	"testing"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func encode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An Azure stream as LiteLLM's proxy passes it on (the compat suite's TestChatCompletions/azure/stream
// and stream-without-usage): the prompt filter results go alone to a client that asked for the
// usage and with the first choice otherwise, the provider's usage chunk is replaced by the stream's.
var azureStream = []string{
	`{"id":"c1","object":"","created":1,"model":"","choices":[],"prompt_filter_results":[{"prompt_index":0,"content_filter_results":{}}]}`,
	`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":""},"content_filter_results":{}}]}`,
	`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"Hello"},"content_filter_results":{}}]}`,
	`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop","content_filter_results":{}}]}`,
	`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}}`,
}

func run(t *testing.T, w *Wrapper, chunks []string) []string {
	t.Helper()
	var out []string
	for _, c := range chunks {
		if chunk, ok := w.Chunk(decode(t, c)); ok {
			out = append(out, encode(t, chunk))
		}
	}
	return out
}

func TestAzureStreamAskingUsage(t *testing.T) {
	w := New("gpt-azure", true)
	got := run(t, w, azureStream)
	want := []string{
		`{"choices":[],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk","prompt_filter_results":[{"content_filter_results":{},"prompt_index":0}]}`,
		`{"choices":[{"content_filter_results":{},"delta":{"content":"","role":"assistant"},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
		`{"choices":[{"content_filter_results":{},"delta":{"content":"Hello"},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
		`{"choices":[{"content_filter_results":{},"delta":{},"finish_reason":"stop","index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
	}
	assertChunks(t, got, want)
	usage, sent, ok := w.Usage()
	if !ok || !sent {
		t.Fatalf("usage chunk: ok %v, sent %v", ok, sent)
	}
	wantUsage := `{"choices":[],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk",` +
		`"usage":{"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5},"prompt_tokens":12,"total_tokens":17}}`
	if g := encode(t, usage); g != wantUsage {
		t.Errorf("usage chunk\n got %s\nwant %s", g, wantUsage)
	}
}

func TestAzureStreamWithoutUsage(t *testing.T) {
	w := New("gpt-azure", false)
	got := run(t, w, azureStream)
	want := []string{
		`{"choices":[{"content_filter_results":{},"delta":{"content":"","role":"assistant"},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk","prompt_filter_results":[{"content_filter_results":{},"prompt_index":0}]}`,
		`{"choices":[{"content_filter_results":{},"delta":{"content":"Hello"},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
		`{"choices":[{"content_filter_results":{},"delta":{},"finish_reason":"stop","index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
	}
	assertChunks(t, got, want)
	if _, sent, ok := w.Usage(); !ok || sent {
		t.Errorf("usage chunk: ok %v, sent %v; want one the client does not get", ok, sent)
	}
}

// Bedrock's chunks give the role on each, end with an empty content and send the usage in a
// choice with nothing in it (TestChatCompletions/bedrock-nova/stream-usage).
func TestConverseStream(t *testing.T) {
	w := New("nova-bedrock", true)
	got := run(t, w, []string{
		`{"id":"c2","created":2,"model":"amazon.nova-lite-v1:0","object":"chat.completion.chunk","provider_specific_fields":{},"choices":[{"index":0,"delta":{"role":"assistant","content":"Hello"}}]}`,
		`{"id":"c2","created":2,"model":"amazon.nova-lite-v1:0","object":"chat.completion.chunk","provider_specific_fields":{},"choices":[{"index":0,"delta":{"role":"assistant","content":" there"}}]}`,
		`{"id":"c2","created":2,"model":"amazon.nova-lite-v1:0","object":"chat.completion.chunk","provider_specific_fields":{},"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":"stop"}]}`,
		`{"id":"c2","created":2,"model":"amazon.nova-lite-v1:0","object":"chat.completion.chunk","provider_specific_fields":{},"choices":[{"index":0,"delta":{}}],` +
			`"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5}}}`,
	})
	want := []string{
		`{"choices":[{"delta":{"content":"Hello","role":"assistant"},"finish_reason":null,"index":0}],"created":2,"id":"c2","model":"nova-bedrock","object":"chat.completion.chunk","provider_specific_fields":{}}`,
		`{"choices":[{"delta":{"content":" there"},"finish_reason":null,"index":0}],"created":2,"id":"c2","model":"nova-bedrock","object":"chat.completion.chunk","provider_specific_fields":{}}`,
		`{"choices":[{"delta":{},"finish_reason":"stop","index":0}],"created":2,"id":"c2","model":"nova-bedrock","object":"chat.completion.chunk","provider_specific_fields":{}}`,
	}
	assertChunks(t, got, want)
	usage, sent, ok := w.Usage()
	if !ok || !sent {
		t.Fatalf("usage chunk: ok %v, sent %v", ok, sent)
	}
	if g := encode(t, usage["usage"]); g != `{"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5},"prompt_tokens":12,"total_tokens":17}` {
		t.Errorf("usage %s", g)
	}
}

func TestNoUsageReported(t *testing.T) {
	w := New("m", true)
	run(t, w, []string{`{"id":"c","choices":[{"index":0,"delta":{"content":"hi"}}]}`})
	if _, _, ok := w.Usage(); ok {
		t.Error("a stream that reported no usage ends with a usage chunk")
	}
}

func TestAskedUsage(t *testing.T) {
	for body, want := range map[string]bool{
		`{"stream":true}`: false,
		`{"stream":true,"stream_options":{"include_usage":true}}`:  true,
		`{"stream":true,"stream_options":{"include_usage":false}}`: false,
	} {
		if got := AskedUsage(decode(t, body)); got != want {
			t.Errorf("%s: %v, want %v", body, got, want)
		}
	}
}

func assertChunks(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d chunks, want %d:\n%v", len(got), len(want), got)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("chunk %d\n got %s\nwant %s", i, got[i], want[i])
		}
	}
}

// The details of a stream's completion tokens, as calculate_usage completes them.
func TestUsageFinal(t *testing.T) {
	for name, c := range map[string]struct{ usage, want string }{
		"no details": {`{"prompt_tokens":12,"completion_tokens":5,"total_tokens":99}`,
			`{"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5},"prompt_tokens":12,"total_tokens":17}`},
		"empty details": {`{"prompt_tokens":12,"completion_tokens":5,"prompt_tokens_details":{},"completion_tokens_details":{}}`,
			`{"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5},"prompt_tokens":12,"prompt_tokens_details":{},"total_tokens":17}`},
		"details without reasoning": {`{"prompt_tokens":12,"completion_tokens":5,"completion_tokens_details":{"audio_tokens":1,"text_tokens":4}}`,
			`{"completion_tokens":5,"completion_tokens_details":{"audio_tokens":1,"reasoning_tokens":0,"text_tokens":4},"prompt_tokens":12,"total_tokens":17}`},
		"reasoning": {`{"prompt_tokens":12,"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":2}}`,
			`{"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":2},"prompt_tokens":12,"total_tokens":17}`},
	} {
		var u Usage
		if _, ok := u.Final(); ok {
			t.Fatal("a stream that reported no usage has one")
		}
		u.Add(decode(t, c.usage))
		got, _ := u.Final()
		if g := encode(t, got); g != c.want {
			t.Errorf("%s: %s, want %s", name, g, c.want)
		}
	}
}
