package tokenizer_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/tokenizer"
)

// The estimates LiteLLM's router printed for these requests ("This request alone is estimated at N
// input tokens"), through its usage-based-routing-v2 against a deployment with tpm 0.
func TestInputMatchesLiteLLM(t *testing.T) {
	t.Parallel()
	counter := tokens.NewCounter(tokenizer.Cl100k)
	for _, tc := range []struct {
		name string
		ct   hook.CallType
		body string
		want int
	}{
		{"responses text", hook.CallTypeResponses, `{"input":"hi"}`, 1},
		{"responses sentence", hook.CallTypeResponses, `{"input":"Hello, how are you today? I would like to know the weather in Tokyo."}`, 17},
		{"responses japanese", hook.CallTypeResponses, `{"input":"日本語のテキストです。"}`, 10},
		{"responses instructions and tools are not counted", hook.CallTypeResponses,
			`{"input":"hi","instructions":"Be brief.","tools":[{"type":"function","name":"get_weather","parameters":{}}]}`, 1},
		{"responses items are not counted", hook.CallTypeResponses, `{"input":[{"role":"user","content":"hi"}]}`, 0},
		{"messages text", hook.CallTypeAnthropicMessages, `{"messages":[{"role":"user","content":"hi"}]}`, 8},
		{"messages sentence", hook.CallTypeAnthropicMessages,
			`{"messages":[{"role":"user","content":"Hello, how are you today? I would like to know the weather in Tokyo."}]}`, 24},
		{"messages text block", hook.CallTypeAnthropicMessages, `{"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`, 8},
		{"messages turns", hook.CallTypeAnthropicMessages,
			`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"},{"role":"user","content":"bye"}]}`, 18},
		{"messages system and tools are not counted", hook.CallTypeAnthropicMessages,
			`{"messages":[{"role":"user","content":"hi"}],"system":"Be brief.","tools":[{"name":"get_weather","input_schema":{"type":"object"}}]}`, 8},
		{"messages tool use and result", hook.CallTypeAnthropicMessages,
			`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"get_weather","input":{"city":"Tokyo"}}]},` +
				`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"sunny"}]}]}`, 27},
		{"messages text blocks", hook.CallTypeAnthropicMessages,
			`{"messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"text","text":"there"}]}]}`, 9},
		{"messages unreadable image", hook.CallTypeAnthropicMessages,
			`{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}},{"type":"text","text":"hi"}]}]}`, 93},
		{"messages thinking", hook.CallTypeAnthropicMessages,
			`{"messages":[{"role":"user","content":[{"type":"thinking","thinking":"hmm","signature":"x"},{"type":"text","text":"hi"}]}]}`, 10},
		{"messages japanese", hook.CallTypeAnthropicMessages, `{"messages":[{"role":"user","content":"日本語のテキストです。"}]}`, 17},
	} {
		// numbers as the proxy reads them
		var body map[string]any
		d := json.NewDecoder(strings.NewReader(tc.body))
		d.UseNumber()
		if err := d.Decode(&body); err != nil {
			t.Fatal(err)
		}
		if got := counter.Input(tc.ct, body); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

// LiteLLM's estimates of Messages requests with images of each format it reads, documents, server
// tool blocks and tool changes (testdata/gen says how they were made). Only a PDF LiteLLM cannot
// read is among them: one it can is priced by its pages there, as one image here.
func TestMessagesMatchLiteLLM(t *testing.T) {
	t.Parallel()
	golden, err := os.ReadFile("testdata/litellm_messages.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Messages []any
		Tokens   int
	}
	d := json.NewDecoder(bytes.NewReader(golden))
	d.UseNumber()
	if err := d.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	counter := tokens.NewCounter(tokenizer.Cl100k)
	for _, tc := range cases {
		got := counter.Input(hook.CallTypeAnthropicMessages, map[string]any{"messages": tc.Messages})
		if got != tc.Tokens {
			t.Errorf("%s: %d, want %d", tc.Name, got, tc.Tokens)
		}
	}
}

// Special tokens are counted as the plain text they are, never as one token.
func TestCl100kSpecialTokensArePlainText(t *testing.T) {
	t.Parallel()
	if got := tokenizer.Cl100k("<|endoftext|>"); got <= 1 {
		t.Errorf("%d tokens, want the text's", got)
	}
}

// The counts of a call of a tool as LiteLLM's token_counter gives them for gpt-x and for gpt-4o-mini.
func TestEncodings(t *testing.T) {
	t.Parallel()
	const call = `{"function":{"arguments":"{}","name":"f"},"id":"c1","type":"function"}`
	if older, newer := tokenizer.Cl100k(call), tokenizer.O200k(call); older != 20 || newer != 21 {
		t.Errorf("%d and %d tokens", older, newer)
	}
}
