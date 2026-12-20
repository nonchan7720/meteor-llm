package localjev

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// The cases where meteor-llm decides otherwise than LocalJev (see the package doc), and what the goldens cannot
// show.

func TestSingleOutcome(t *testing.T) {
	t.Parallel()
	group := prepared(t, `{"only": {"type": "choice", "instructions": "x", "criteria": {"alone": "the one"}}, "level": {"type": "score", "criteria": ["one"]}}`)
	answers, err := Decode(`{"answers":{"q1":[0.4],"q2":[1]}}`, group)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"only":{"type":"choice","choice":"alone","probabilities":{"alone":1},"confidence":1},` +
		`"level":{"type":"score","score":0,"legend":{"0":"one"},"probabilities":{"0":1},"confidence":1}}`
	if got := jsonText(t, answers); got != want {
		t.Errorf("answers %s, want %s", got, want)
	}
	if Confidence([]float64{1}) != 1 || Confidence(nil) != 1 {
		t.Error("the confidence of a single outcome is 1")
	}
}

// JavaScript would put the labels "1" and "2" first, in ascending order; meteor-llm keeps the client's order.
func TestIntegerKeysKeepJSONOrder(t *testing.T) {
	t.Parallel()
	questions := questionsOf(t, `{"20": {"type": "noul", "instructions": "a"}, "b": {"type": "choice", "criteria": {"z": "last", "2": "two", "1": "one"}}}`)
	group, err := Prepare(questions)
	if err != nil {
		t.Fatal(err)
	}
	if group[0].ID != "q1" || group[0].Name != "20" || strings.Join(group[1].Labels(), ",") != "z,2,1" {
		t.Errorf("prepared %+v", group)
	}
	if !strings.Contains(SystemPrompt(group), "  0: z — last\n  1: 2 — two\n  2: 1 — one") {
		t.Errorf("prompt %s", SystemPrompt(group))
	}
	answers, err := Decode(`{"answers":{"q1":0.5,"q2":[0.2,0.5,0.3]}}`, group)
	if err != nil {
		t.Fatal(err)
	}
	if got := jsonText(t, answers); !strings.HasPrefix(got, `{"20":{"type":"noul","noul":0.5},"b":{"type":"choice","choice":"2","probabilities":{"z":0.2,"2":0.5,"1":0.3}`) {
		t.Errorf("answers %s", got)
	}
	msg, err := StateMessage(json.RawMessage(`{"b": 1, "10": 2, "2": 3}`))
	if err != nil || msg != "<document>\n{\"b\":1,\"10\":2,\"2\":3}\n</document>" {
		t.Errorf("state %q %v", msg, err)
	}
}

func TestDefaultConfigSendsNoSeedOrKwargs(t *testing.T) {
	t.Parallel()
	group := prepared(t, `{"u": {"type": "noul", "instructions": "Is it urgent?"}}`)
	messages, err := Messages(group, json.RawMessage(`"a <b> & c \u2028"`))
	if err != nil {
		t.Fatal(err)
	}
	body, err := ChatRequest(group, messages, DefaultConfig("gpt-4o-mini"), 123)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"gpt-4o-mini","messages":[{"role":"system","content":"` + strings.ReplaceAll(SystemPrompt(group), "\n", `\n`) + `"},` +
		`{"role":"user","content":"<document>\n\"a \\u003cb\\u003e & c ` + "\u2028" + `\"\n</document>"}],"temperature":0,"max_tokens":2048,` +
		`"response_format":{"type":"json_schema","json_schema":{"name":"localjev_evaluation","strict":true,"schema":` + string(Schema(group)) + `}}}`
	if string(body) != want {
		t.Errorf("body:\n got %s\nwant %s", body, want)
	}
	cfg := DefaultConfig("m")
	cfg.Seed, cfg.ChatTemplateKwargs = true, json.RawMessage(`{"enable_thinking": false, "x": [1.0]}`)
	body, err = ChatRequest(group, messages, cfg, 4294967295)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"max_tokens":2048,"seed":4294967295,"chat_template_kwargs":{"enable_thinking":false,"x":[1]},"response_format":`) {
		t.Errorf("body %s", body)
	}
	cfg.ChatTemplateKwargs = json.RawMessage(`{`)
	if _, err := ChatRequest(group, messages, cfg, 1); err == nil {
		t.Error("invalid chat_template_kwargs are refused")
	}
}

func TestCallSeedWraps(t *testing.T) {
	t.Parallel()
	if got := CallSeed(4294967295, 1, 2); got != uint32((4294967295+104729+2*7919)%4294967296) {
		t.Errorf("CallSeed = %d", got)
	}
	if CallSeed(7, 0, 0) != 7 {
		t.Error("the first call has the request's seed")
	}
}

func TestPrepareRefuses(t *testing.T) {
	t.Parallel()
	for _, q := range []Question{
		{Name: "a", Type: "box", Instructions: json.RawMessage(`"x"`)},
		{Name: "b", Type: KindChoice, Criteria: json.RawMessage(`["x"]`)},
		{Name: "c", Type: KindChoice},
		{Name: "d", Type: KindChoice, Criteria: json.RawMessage(`{}`)},
		{Name: "e", Type: KindScore, Criteria: json.RawMessage(`{"a": 1}`)},
		{Name: "f", Type: KindScore, Criteria: json.RawMessage(`[]`)},
		{Name: "g", Type: KindNoul, Criteria: json.RawMessage(`"yes"`)},
		{Name: "h", Type: KindNoul, Instructions: json.RawMessage(`{`)},
	} {
		if _, err := Prepare([]Question{q}); err == nil {
			t.Errorf("Prepare(%s) succeeds", q.Name)
		}
	}
}

// ReadCompletion takes a body decoded without UseNumber too.
func TestReadCompletionGoNumbers(t *testing.T) {
	t.Parallel()
	var payload any
	if err := json.Unmarshal([]byte(`{"choices":[{"message":{"content":"c"}}],"usage":{"prompt_tokens":12,"completion_tokens":3.7}}`), &payload); err != nil {
		t.Fatal(err)
	}
	c, err := ReadCompletion(payload)
	if err != nil || c.Content != "c" || c.Usage != (Usage{12, 3}) {
		t.Errorf("ReadCompletion = %+v, %v", c, err)
	}
	c, err = ReadCompletion(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": ""}}}, "usage": map[string]any{"input_tokens": 5, "output_tokens": int64(2)}})
	if err != nil || c.Usage != (Usage{5, 2}) {
		t.Errorf("ReadCompletion = %+v, %v", c, err)
	}
}

// Decide returns the usage of the calls made with its error, and stops at the chat's error.
func TestDecideUsageOnError(t *testing.T) {
	t.Parallel()
	questions := questionsOf(t, `{"a": {"type": "noul", "instructions": "x"}, "b": {"type": "noul", "instructions": "y"}}`)
	cfg := DefaultConfig("m")
	cfg.QuestionsPerCall = 1
	failure := errors.New("boom")
	calls := 0
	chat := func(context.Context, []byte) (any, error) {
		calls++
		switch calls {
		case 1:
			return map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": `{"answers":{"q1":0.5}}`}}}, "usage": map[string]any{"prompt_tokens": 3, "completion_tokens": 1}}, nil
		case 2:
			return map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "?"}}}, "usage": map[string]any{"prompt_tokens": 4, "completion_tokens": 2}}, nil
		}
		return nil, failure
	}
	result, err := Decide(context.Background(), questions, json.RawMessage(`"s"`), 1, cfg, chat)
	if !errors.Is(err, failure) || calls != 3 {
		t.Fatalf("Decide = %v after %d calls", err, calls)
	}
	if result.Usage != (Usage{7, 3}) || len(result.Answers) != 1 || result.Answers[0].Name != "a" {
		t.Errorf("result %+v", result)
	}
}

// An answer that is no chat completion still counts the usage it reports.
func TestDecideUsageOnProtocolError(t *testing.T) {
	t.Parallel()
	questions := questionsOf(t, `{"a": {"type": "noul", "instructions": "x"}}`)
	for _, payload := range []map[string]any{
		{"choices": []any{map[string]any{"message": map[string]any{"content": nil}}}, "usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 3}},
		{"choices": []any{}, "usage": map[string]any{"input_tokens": 12, "output_tokens": 3}},
	} {
		c, err := ReadCompletion(payload)
		var protocol *ProtocolError
		if !errors.As(err, &protocol) || c.Usage != (Usage{12, 3}) {
			t.Errorf("ReadCompletion(%v) = %+v, %v", payload, c, err)
		}
		calls := 0
		chat := func(context.Context, []byte) (any, error) {
			calls++
			if calls == 1 {
				return map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "?"}}}, "usage": map[string]any{"prompt_tokens": 4, "completion_tokens": 2}}, nil
			}
			return payload, nil
		}
		result, err := Decide(context.Background(), questions, json.RawMessage(`"s"`), 1, DefaultConfig("m"), chat)
		if !errors.As(err, &protocol) || calls != 2 || result.Usage != (Usage{16, 5}) {
			t.Errorf("Decide = %+v, %v after %d calls", result, err, calls)
		}
	}
}

// A large object is read in linear time: a key is found by its index, and a repeated key keeps its first place.
func TestObjectKeys(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString(`{"dup":0`)
	for i := range 50000 {
		b.WriteString(`,"k`)
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString(`":1`)
		b.WriteString(`,"n` + strconv.Itoa(i) + `":` + strconv.Itoa(i))
	}
	b.WriteString(`,"dup":2}`)
	v, err := parseJSON([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if v.keys[0] != "dup" || len(v.keys) != len(v.vals) || len(v.keys) != len(v.index) {
		t.Fatalf("%d keys, %d values, %d indexed; first %q", len(v.keys), len(v.vals), len(v.index), v.keys[0])
	}
	if d, ok := v.get("dup"); !ok || d.num != 2 {
		t.Errorf("dup = %+v", d)
	}
	if n, ok := v.get("n49999"); !ok || n.num != 49999 {
		t.Errorf("n49999 = %+v", n)
	}
	if _, ok := v.get("missing"); ok {
		t.Error("missing is found")
	}
}

func TestStateMessageNeedsAState(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "  ", "{", `{"a":1} x`} {
		if _, err := StateMessage(json.RawMessage(s)); err == nil {
			t.Errorf("StateMessage(%q) succeeds", s)
		}
	}
}
