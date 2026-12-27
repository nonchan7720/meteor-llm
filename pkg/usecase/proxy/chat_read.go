package proxy

import (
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
}

type chatCall struct {
	id, name  string
	arguments strings.Builder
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
			r.reasoning = reportedTokens(r.reasoning, details["reasoning_tokens"])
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
				r.moreThanText = r.moreThanText || delta[k] != nil
			}
		}
	}
}

// reportedTokens is a count as reported so far and by the next chunk, whose 0 does not replace it.
func reportedTokens(so *int64, v any) *int64 {
	n, ok := jsonvalue.Integer(v)
	if !ok || n == 0 && so != nil {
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
		if name := jsonvalue.TextOr(function["name"], ""); name != "" {
			call.name = name
		}
		call.arguments.WriteString(jsonvalue.TextOr(function["arguments"], ""))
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
// their tool calls as JSON (get_content_from_model_response), and their reasoning apart.
func (r *chatReading) estimatedCompletion() (total, reasoning int) {
	var text strings.Builder
	for _, i := range sortedKeys(r.choices) {
		g := r.choices[i]
		text.WriteString(g.content.String())
		for _, k := range sortedKeys(g.calls) {
			call := g.calls[k]
			b, err := translate.Marshal(map[string]any{
				"function": map[string]any{"arguments": call.arguments.String(), "name": call.name},
				"id":       call.id, "type": "function",
			})
			if err == nil {
				text.Write(b)
			}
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
	if !u.Unsplit {
		usage["completion_tokens_details"] = map[string]any{
			"reasoning_tokens": number(u.Reasoning), "text_tokens": number(u.Completion - u.Reasoning),
		}
	}
	return map[string]any{"choices": choices, "usage": usage}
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
