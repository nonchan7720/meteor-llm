package proxy

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/converse"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// chatWrapped is the translation of a stream LiteLLM reads as a chat stream, through its
// CustomStreamWrapper, whatever API the client called.
type chatWrapped interface {
	// Answered is whether a chunk came, Finished whether one finished the answer.
	Answered() bool
	Finished() bool
}

// chatReading is what LiteLLM's CustomStreamWrapper keeps of the chunks of a chat stream: how the
// stream ends goes by them, and so does its usage where the provider states none
// (stream_chunk_builder).
type chatReading struct {
	answered, finished bool
	// kept is whether a chunk was kept: without one there is no usage to count
	kept bool
	// prompt and completion are the tokens the provider reported, reasoning those of the completion it
	// reported as reasoning; nil for none
	prompt, completion, reasoning *int64
	// choices are what the choices generated, by index
	choices map[int]*chatGenerated
	// moreThanText is whether a delta carried anything but text (_delta_carries_more_than_text)
	moreThanText bool
	// promptTokens counts the tokens of the call's messages, count those of a text (set by clientStream.open)
	promptTokens func() int
	count        func(string) int
}

// nonTextDeltas are the fields of a delta LiteLLM takes for more than text (_NON_TEXT_DELTA_FIELDS).
var nonTextDeltas = []string{
	"tool_calls", "function_call", "reasoning_content", "reasoning_items", "thinking_blocks", "annotations", "audio",
	"images", "provider_specific_fields", "refusal",
}

// chatGenerated is what a choice generated: its content and reasoning, and its tool calls by index.
type chatGenerated struct {
	content, reasoning strings.Builder
	calls              map[int]*chatCall
	// function is the call of a stream that calls functions, not tools
	function *chatCall
}

// chatCall is a call of a function: its name and arguments, or of a custom tool: its custom name and
// input.
type chatCall struct {
	id, name, customName string
	arguments, input     strings.Builder
}

// add adds to the call what function and custom, a delta's, say of it.
func (c *chatCall) add(function, custom map[string]any) {
	if name := jsonvalue.TextOr(function["name"], ""); name != "" {
		c.name = name
	}
	if name := jsonvalue.TextOr(custom["name"], ""); name != "" {
		c.customName = name
	}
	c.arguments.WriteString(jsonvalue.TextOr(function["arguments"], ""))
	c.input.WriteString(jsonvalue.TextOr(custom["input"], ""))
}

// json is the tool call as LiteLLM assembles and counts it (get_combined_tool_content): empty for one
// without an id or a name.
func (c *chatCall) json() string {
	switch {
	case c.id == "" || c.name == "" && c.customName == "":
		return ""
	case c.customName != "":
		return `{"id":` + jsonText(c.id) + `,"type":"custom","custom":{"name":` + jsonText(c.customName) +
			`,"input":` + jsonText(c.input.String()) + `}}`
	}
	return `{"function":{"arguments":` + jsonText(cmp.Or(c.arguments.String(), "{}")) + `,"name":` + jsonText(c.name) +
		`},"id":` + jsonText(c.id) + `,"type":"function"}`
}

// jsonText is s as a JSON string.
func jsonText(s string) string {
	b, _ := translate.Marshal(s)
	return string(b)
}

func (r *chatReading) Answered() bool        { return r.answered }
func (r *chatReading) Finished() bool        { return r.finished }
func (r *chatReading) reading() *chatReading { return r }

// see notes what a chunk carries, which LiteLLM passes on to the client's API if relayed.
func (r *chatReading) see(chunk map[string]any, relayed bool) {
	r.kept = r.kept || relayed
	if usage, ok := jsonvalue.Object(chunk["usage"]); ok {
		r.kept = true
		r.prompt = reportedTokens(r.prompt, usage["prompt_tokens"])
		r.completion = reportedTokens(r.completion, usage["completion_tokens"])
		if details, ok := jsonvalue.Object(usage["completion_tokens_details"]); ok {
			if _, ok := jsonvalue.Integer(details["reasoning_tokens"]); ok {
				r.reasoning = reportedTokens(r.reasoning, details["reasoning_tokens"])
			}
		}
	}
	choices, _ := jsonvalue.Array(chunk["choices"])
	for i, c := range choices {
		choice, _ := jsonvalue.Object(c)
		if i == 0 && jsonvalue.Truthy(choice["finish_reason"]) {
			r.finished, r.kept = true, true
		}
		if delta, ok := jsonvalue.Object(choice["delta"]); ok {
			index, _ := jsonvalue.Trunc(choice["index"])
			r.generated(int(index)).add(delta)
			for _, k := range nonTextDeltas {
				r.moreThanText = r.moreThanText || relayed && delta[k] != nil
			}
		}
	}
}

// reportedTokens is a count as reported so far and by the next chunk's usage, whose 0 does not replace it.
// A usage without the count reports 0.
func reportedTokens(so *int64, v any) *int64 {
	n, _ := jsonvalue.Integer(v)
	if n == 0 && so != nil {
		return so
	}
	return &n
}

func (r *chatReading) generated(index int) *chatGenerated {
	if r.choices == nil {
		r.choices = map[int]*chatGenerated{}
	}
	g := r.choices[index]
	if g == nil {
		g = &chatGenerated{calls: map[int]*chatCall{}}
		r.choices[index] = g
	}
	return g
}

func (g *chatGenerated) add(delta map[string]any) {
	g.content.WriteString(jsonvalue.TextOr(delta["content"], ""))
	g.reasoning.WriteString(jsonvalue.TextOr(delta["reasoning_content"], ""))
	calls, _ := jsonvalue.Array(delta["tool_calls"])
	for _, v := range calls {
		tc, _ := jsonvalue.Object(v)
		index, _ := jsonvalue.Trunc(tc["index"])
		call := g.calls[int(index)]
		if call == nil {
			call = &chatCall{}
			g.calls[int(index)] = call
		}
		if id := jsonvalue.TextOr(tc["id"], ""); id != "" {
			call.id = id
		}
		function, _ := jsonvalue.Object(tc["function"])
		custom, _ := jsonvalue.Object(tc["custom"])
		call.add(function, custom)
	}
	if function, ok := jsonvalue.Object(delta["function_call"]); ok {
		if g.function == nil {
			g.function = &chatCall{}
		}
		g.function.add(function, nil)
	}
}

func sortedKeys[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// estimatedCompletion is LiteLLM's count of what the stream generated: the choices' contents and
// their calls as JSON (get_content_from_model_response), and their reasoning apart.
func (r *chatReading) estimatedCompletion() (total, reasoning int) {
	var text strings.Builder
	for _, i := range sortedKeys(r.choices) {
		g := r.choices[i]
		text.WriteString(g.content.String())
		if f := g.function; f != nil {
			text.WriteString(`{"arguments":` + jsonText(f.arguments.String()) + `,"name":` + jsonText(f.name) + `}`)
		}
		for _, k := range sortedKeys(g.calls) {
			text.WriteString(g.calls[k].json())
		}
		if g.reasoning.Len() > 0 {
			reasoning += r.count(g.reasoning.String())
		}
	}
	return reasoning + r.count(text.String()), reasoning
}

// counted is the usage of the stream so far as LiteLLM counts it (calculate_usage): what the provider
// reported, else its own estimate of each count; nil when no chunk was kept to count.
func (r *chatReading) counted() *callback.CountedUsage {
	if !r.kept || r.count == nil {
		return nil
	}
	u := &callback.CountedUsage{Details: callback.ChatDetails}
	if r.prompt != nil {
		u.Prompt = int(*r.prompt)
	} else {
		u.Prompt = r.promptTokens()
	}
	u.Completion, u.Reasoning = r.estimatedCompletion()
	if r.completion != nil {
		u.Completion = int(*r.completion)
	}
	if r.reasoning != nil {
		u.Reasoning = int(*r.reasoning)
	} else {
		u.Reasoning = min(u.Reasoning, u.Completion)
		// LiteLLM splits the tokens of plain text, and those of an answer that reasoned
		u.Unsplit = r.moreThanText && u.Reasoning == 0
	}
	return u
}

// closing is the chunk LiteLLM's stream ends with that the provider's did not have, for the
// translation to read before it closes: a finish for a stream without a chunk, the usage where the
// provider did not state both counts; nil for none.
func (r *chatReading) closing() map[string]any {
	u, choices := &callback.CountedUsage{}, []any{}
	switch {
	case !r.answered:
		choices = []any{map[string]any{"index": json.Number("0"), "delta": map[string]any{}, "finish_reason": "stop"}}
	case !r.estimated():
		return nil
	default:
		if u = r.counted(); u == nil {
			return nil
		}
	}
	usage := map[string]any{
		"prompt_tokens": number(u.Prompt), "completion_tokens": number(u.Completion),
		"total_tokens": number(u.Prompt + u.Completion),
	}
	if details := completionDetails(u); details != nil {
		usage["completion_tokens_details"] = details
	}
	return map[string]any{"choices": choices, "usage": usage}
}

// completionDetails are the completion_tokens_details of u, nil when LiteLLM does not split the tokens.
func completionDetails(u *callback.CountedUsage) map[string]any {
	if u.Unsplit {
		return nil
	}
	return map[string]any{"reasoning_tokens": number(u.Reasoning), "text_tokens": number(u.Completion - u.Reasoning)}
}

// estimated is whether LiteLLM counts the usage of the stream, or a part of it, itself.
func (r *chatReading) estimated() bool { return r.prompt == nil || r.completion == nil }

// logged is the usage a stream that ended whole is logged with if not its answer's: none of one without
// a chunk, and LiteLLM's estimate without the details of the prompt; nil for the answer's.
func (r *chatReading) logged() *callback.CountedUsage {
	if !r.answered {
		return &callback.CountedUsage{Details: callback.NoUsage}
	}
	if !r.estimated() {
		return nil
	}
	u := r.counted()
	if u != nil {
		u.Details = callback.EstimatedDetails
	}
	return u
}

func number(n int) json.Number { return json.Number(strconv.Itoa(n)) }

// readConverse is an event of ConverseStream as LiteLLM's decoder gives its stream wrapper the chunk of
// it: over is set for the connection breaking once the stream finished, which ends it.
func (r *chatReading) readConverse(chunks *converse.Stream, name string, data []byte) (chunk map[string]any, over bool, err error) {
	payload, err := converseEvent(name, data)
	if err != nil {
		return nil, r.finished && lostConnection(name, data), err
	}
	// its messageStart is no chunk of the chat stream (_chunk_parser)
	for _, k := range []string{"contentBlockIndex", "stopReason", "metrics", "trace"} {
		if _, ok := payload[k]; ok {
			r.answered = true
		}
	}
	chunk, err = chunks.Chunk(payload)
	return chunk, false, err
}

// lostConnection is whether an event of ConverseStream says that the connection broke (httpx's
// ReadError or RemoteProtocolError).
func lostConnection(name string, data []byte) bool {
	if name != "broken" {
		return false
	}
	var b converse.BrokenStream
	_ = json.Unmarshal(data, &b)
	return b.Reason == converse.BrokenIncomplete || b.Reason == converse.BrokenConnection
}

// errUnfinished is LiteLLM's failure of a chat stream that ends before its finish reason.
var errUnfinished = errors.New("Stream ended before a finish_reason was received") //nolint:staticcheck // LiteLLM's message

// endOfChat is how a stream LiteLLM reads through its CustomStreamWrapper ended when reading it gave
// err: a clean end fails it once a chunk came but no finish (_should_fail_on_clean_eof); a connection
// that breaks once it finished ends it.
func (h *hop) endOfChat(w chatWrapped, err error, eof bool) error {
	if h.failure != nil {
		// an event already failed it, after which LiteLLM reads no more
		return nil
	}
	if eof {
		if w.Answered() && !w.Finished() {
			return &llm.ReadError{Kind: llm.ReadUnfinished, Err: errUnfinished}
		}
		return nil
	}
	if re, ok := errors.AsType[*llm.ReadError](err); ok && re.Kind != llm.ReadTimeout && w.Finished() {
		return nil
	}
	return err
}

// unlogged is whether LiteLLM logs nothing of the call h answered: a chat stream without a chunk makes
// no response to log, but for the Messages API, which logs the message it made.
func (h *hop) unlogged() bool {
	w, ok := h.tr.stream.(chatWrapped)
	return ok && !w.Answered() && h.ct() != hook.CallTypeAnthropicMessages
}

// readByOpenAI is whether LiteLLM reads the provider's stream with the openai SDK.
func (h *hop) readByOpenAI() bool { return h.path == llm.AzureChatPath || h.path == llm.OpenAIChatPath }
