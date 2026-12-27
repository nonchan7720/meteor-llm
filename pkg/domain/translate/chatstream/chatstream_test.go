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

// newWrapper is New with chunks made at 1.
func newWrapper(model string, usage bool) *Wrapper {
	w := New(model, usage)
	w.created = 1
	return w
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
		if chunk, to := w.Chunk(decode(t, c)); to == Sent {
			out = append(out, encode(t, chunk))
		}
	}
	return out
}

func TestAzureStreamAskingUsage(t *testing.T) {
	w := newWrapper("gpt-azure", true)
	got := run(t, w, azureStream)
	want := []string{
		`{"choices":[],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk","prompt_filter_results":[{"content_filter_results":{},"prompt_index":0}]}`,
		`{"choices":[{"content_filter_results":{},"delta":{"content":"","role":"assistant"},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
		`{"choices":[{"content_filter_results":{},"delta":{"content":"Hello"},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
		`{"choices":[{"content_filter_results":{},"delta":{},"finish_reason":"stop","index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
	}
	assertChunks(t, got, want)
	w.Count(12, 5, split(0, 5))
	usage, sent := w.Usage()
	if !sent {
		t.Fatal("the client does not get the usage it asked for")
	}
	wantUsage := `{"choices":[],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk",` +
		`"usage":{"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5},"prompt_tokens":12,"total_tokens":17}}`
	if g := encode(t, usage); g != wantUsage {
		t.Errorf("usage chunk\n got %s\nwant %s", g, wantUsage)
	}
}

func TestAzureStreamWithoutUsage(t *testing.T) {
	w := newWrapper("gpt-azure", false)
	got := run(t, w, azureStream)
	want := []string{
		`{"choices":[{"content_filter_results":{},"delta":{"content":"","role":"assistant"},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk","prompt_filter_results":[{"content_filter_results":{},"prompt_index":0}]}`,
		`{"choices":[{"content_filter_results":{},"delta":{"content":"Hello"},"finish_reason":null,"index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
		`{"choices":[{"content_filter_results":{},"delta":{},"finish_reason":"stop","index":0}],"created":1,"id":"c1","model":"gpt-azure","object":"chat.completion.chunk"}`,
	}
	assertChunks(t, got, want)
	if usage, sent := w.Usage(); usage["usage"] == nil || sent {
		t.Errorf("usage chunk %v, sent %v; want one with the usage that the client does not get", usage, sent)
	}
}

func split(reasoning, text int) map[string]any {
	return map[string]any{"reasoning_tokens": reasoning, "text_tokens": text}
}

// Bedrock's chunks give the role on each, end with an empty content and send the usage in a
// choice with nothing in it (TestChatCompletions/bedrock-nova/stream-usage).
func TestConverseStream(t *testing.T) {
	w := newWrapper("nova-bedrock", true)
	got := run(t, w, []string{
		`{"id":"c2","created":1,"model":"amazon.nova-lite-v1:0","object":"chat.completion.chunk","provider_specific_fields":{},"choices":[{"index":0,"delta":{"role":"assistant","content":"Hello"}}]}`,
		`{"id":"c2","created":1,"model":"amazon.nova-lite-v1:0","object":"chat.completion.chunk","provider_specific_fields":{},"choices":[{"index":0,"delta":{"role":"assistant","content":" there"}}]}`,
		`{"id":"c2","created":1,"model":"amazon.nova-lite-v1:0","object":"chat.completion.chunk","provider_specific_fields":{},"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":"stop"}]}`,
		`{"id":"c2","created":1,"model":"amazon.nova-lite-v1:0","object":"chat.completion.chunk","provider_specific_fields":{},"choices":[{"index":0,"delta":{}}],` +
			`"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5}}}`,
	})
	want := []string{
		`{"choices":[{"delta":{"content":"Hello","role":"assistant"},"finish_reason":null,"index":0}],"created":1,"id":"c2","model":"nova-bedrock","object":"chat.completion.chunk","provider_specific_fields":{}}`,
		`{"choices":[{"delta":{"content":" there"},"finish_reason":null,"index":0}],"created":1,"id":"c2","model":"nova-bedrock","object":"chat.completion.chunk","provider_specific_fields":{}}`,
		`{"choices":[{"delta":{},"finish_reason":"stop","index":0}],"created":1,"id":"c2","model":"nova-bedrock","object":"chat.completion.chunk","provider_specific_fields":{}}`,
	}
	assertChunks(t, got, want)
	usage, sent := w.Usage()
	if !sent {
		t.Fatal("the client does not get the usage it asked for")
	}
	if g := encode(t, usage["usage"]); g != `{"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5},"prompt_tokens":12,"total_tokens":17}` {
		t.Errorf("usage %s", g)
	}
}

// The chunk that finishes the stream carries nothing else (the choices as LiteLLM 1.113.0 gives them).
func TestFinish(t *testing.T) {
	text := `{"id":"c","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`
	stop := `{"id":"c","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	said := `[{"delta":{"content":"hi","role":"assistant"},"finish_reason":null,"index":0}]`
	finished := func(reason string) string { return `[{"delta":{},"finish_reason":"` + reason + `","index":0}]` }
	call := `[{"delta":{"role":"assistant","tool_calls":[{"function":{"arguments":"{}","name":"f"},"id":"c1","index":0,"type":"function"}]},"finish_reason":null,"index":0}]`
	for name, tc := range map[string]struct {
		chunks []string
		// want are the choices of the chunks of the provider's, then of the one that finishes the stream if
		// none did
		want []string
	}{
		"with text": {
			[]string{`{"choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`},
			[]string{said, finished("stop")},
		},
		"with text, then nothing": {
			[]string{`{"choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"length"}]}`, `{"choices":[{"index":0,"delta":{}}]}`},
			[]string{said, finished("length")},
		},
		"with a role": {
			[]string{`{"choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":"stop"}]}`},
			[]string{`[{"delta":{"role":"assistant"},"finish_reason":null,"index":0}]`, finished("stop")},
		},
		"empty chunks":     {[]string{text, `{"choices":[{"index":0,"delta":{"content":""}}]}`, stop}, []string{said, finished("stop")}},
		"twice":            {[]string{text, stop, stop}, []string{said, finished("stop")}},
		"text after it":    {[]string{text, stop, `{"choices":[{"index":0,"delta":{"content":"!"}}]}`}, []string{said, finished("stop"), `[{"delta":{"content":"!"},"finish_reason":null,"index":0}]`}},
		"none":             {[]string{text}, []string{said, finished("stop")}},
		"no chunk":         {nil, []string{finished("stop")}},
		"an unknown one":   {[]string{text, `{"choices":[{"index":0,"delta":{},"finish_reason":"eos"}]}`}, []string{said, finished("stop")}},
		"another choice's": {[]string{text, `{"choices":[{"index":1,"delta":{},"finish_reason":"length"}]}`}, []string{said, finished("length")}},
		"a tool call": {
			[]string{`{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","function":{"name":"f","arguments":"{}"}}]}}]}`, stop},
			[]string{call, finished("tool_calls")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := New("m", false)
			var got []string
			for _, c := range run(t, w, tc.chunks) {
				got = append(got, encode(t, decode(t, c)["choices"]))
			}
			if last, ok := w.Finish(); ok {
				if last["id"] == nil || last["created"] == nil {
					t.Errorf("the last chunk is not named: %v", last)
				}
				got = append(got, encode(t, last["choices"]))
			}
			assertChunks(t, got, tc.want)
		})
	}
}

// LiteLLM counts what the provider did not report, and a stream without a chunk has no usage.
func TestUsageCounted(t *testing.T) {
	w := New("m", true)
	run(t, w, []string{`{"id":"c","choices":[{"index":0,"delta":{"content":"hi"}}]}`})
	w.Count(9, 1, nil)
	usage, _ := w.Usage()
	if g := encode(t, usage["usage"]); g != `{"completion_tokens":1,"prompt_tokens":9,"total_tokens":10}` {
		t.Errorf("usage %s", g)
	}
	if usage, sent := New("m", true).Usage(); usage["usage"] != nil || !sent {
		t.Errorf("usage chunk of no chunk %v, sent %v", usage, sent)
	}
}

// What the wrapper keeps from the client counts as a chunk of the stream, unlike what it drops.
func TestHeld(t *testing.T) {
	w := New("m", false)
	for i, tc := range []struct {
		chunk string
		want  Delivery
	}{
		{`{"choices":[{"index":0,"delta":{}}]}`, Dropped},
		{`{"choices":[],"prompt_filter_results":[{"prompt_index":0}]}`, Held},
		{`{"choices":[{"index":0,"delta":{"content":"hi"}}]}`, Sent},
		{`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`, Dropped},
	} {
		if _, to := w.Chunk(decode(t, tc.chunk)); to != tc.want {
			t.Errorf("chunk %d: %v, want %v", i, to, tc.want)
		}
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

// Every chunk is given the time of the first, not the provider's (model_response_creator).
func TestCreated(t *testing.T) {
	w := New("m", true)
	first, _ := w.Chunk(decode(t, `{"id":"c1","created":7,"choices":[{"index":0,"delta":{"content":"a"}}]}`))
	usage, _ := w.Usage()
	if first["created"] == json.Number("7") || first["created"] != usage["created"] {
		t.Errorf("created %v, the usage chunk %v", first["created"], usage["created"])
	}
}

// The usage of a stream that took over from another has every count LiteLLM knows (combine_usage_objects).
func TestCombined(t *testing.T) {
	const zeros = `"accepted_prediction_tokens":0,"audio_tokens":0,"image_tokens":0,"reasoning_tokens":0,"rejected_prediction_tokens":0,` +
		`"text_tokens":5,"video_tokens":0`
	for usage, want := range map[string]string{
		`{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"cost":1}`: `{"completion_tokens":5,"prompt_tokens":12,"total_tokens":17}`,
		`{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"cache_read_input_tokens":0,"completion_tokens_details":{"reasoning_tokens":0,"text_tokens":5},"prompt_tokens_details":{"cached_tokens":4,"cache_write_tokens":1,"audio_tokens":null}}`: `{"completion_tokens":5,"completion_tokens_details":{` + zeros + `},"prompt_tokens":12,"prompt_tokens_details":` +
			`{"audio_tokens":0,"cache_write_tokens":1,"cached_tokens":4,"image_tokens":0,"initial_prompt_tokens":0,"text_tokens":0,"video_tokens":0},"total_tokens":17}`,
	} {
		if got := encode(t, Combined(decode(t, usage))); got != want {
			t.Errorf("%s\n got %s\nwant %s", usage, got, want)
		}
	}
}
