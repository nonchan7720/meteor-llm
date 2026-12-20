package cachereplay

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// ChatOptions are what a Chat Completions replay takes from the request it answers.
type ChatOptions struct {
	// Model is the model the client asked for (its model group), which every chunk names in place
	// of the stored model (the proxy's _restamp_streaming_chunk_model); empty keeps the stored one.
	Model string
	// IncludeUsage is whether the client asked for the stream's usage (stream_options.include_usage).
	IncludeUsage bool
	// Created is the time of the replay in Unix seconds, which every chunk carries: the stream
	// wrapper stamps the time it starts, not the stored response's created.
	Created int64
	// Cost, if set, is the bill the proxy writes into the usage chunk (usage.cost, as
	// _stamp_usage_cost does after pricing the replayed usage); nil leaves it out.
	Cost *float64
}

// chatDone is the event that ends a Chat Completions stream.
var chatDone = sse.Event{Data: "[DONE]", Raw: []byte("data: [DONE]\n\n")}

// Chat is the stream LiteLLM's proxy sends for a stream=true Chat Completions request that hits
// the cache: stored is the response the cache holds (the chat.completion object LiteLLM assembled
// from the stream it stored, as JSON), and the events are the chunks the client gets, ended by
// [DONE]. It ports convert_to_streaming_response_async (_replay_frames) as the stream wrapper of a
// cached response (custom_llm_provider "cached_response") and the proxy hand it to the client.
//
// A response with one choice is replayed word by word: its reasoning first (with the role), then
// its content split into words with the whitespace around them (the first with the role and the
// choice's logprobs, the last with its annotations), then its tool calls in one chunk, then a
// chunk with the choice's finish_reason; one with several choices is replayed in one chunk, which
// gives every choice its whole message, then the first choice's finish. The usage chunk follows
// when the client asked for it.
func Chat(stored []byte, opts ChatOptions) ([]sse.Event, error) {
	resp, err := decodeObject(stored)
	if err != nil {
		return nil, err
	}
	choices, ok := asArray(resp.value("choices"))
	if !ok || len(choices) == 0 {
		// _invalid_choices_message; LiteLLM stores no response without a choice
		return nil, errors.New("the stored response has no choices")
	}
	head := chatHead(resp, opts)
	var chunks [][]any
	if len(choices) == 1 {
		choice, _ := asObject(choices[0])
		chunks = replayChoice(choice)
	} else {
		chunks = replayChoices(choices)
	}
	events := make([]sse.Event, 0, len(chunks)+2)
	for _, c := range chunks {
		events = append(events, chatEvent(append(slices.Clone(head), member{"choices", c})))
	}
	if usage, ok := asObject(resp.value("usage")); ok && opts.IncludeUsage {
		events = append(events, chatEvent(append(slices.Clone(head),
			member{"choices", []any{}}, member{"usage", replayedUsage(usage, opts.Cost)})))
	}
	return append(events, chatDone), nil
}

// chatHead is the fields every chunk starts with: the stored id and system_fingerprint, the
// replay's created and the model the client asked for.
func chatHead(resp object, opts ChatOptions) object {
	model := opts.Model
	if model == "" {
		model = text(resp.value("model"))
	}
	head := object{}
	if id, ok := resp.get("id"); ok {
		head = append(head, member{"id", id})
	}
	head = append(head, member{"created", json.Number(strconv.FormatInt(opts.Created, 10))},
		member{"model", model}, member{"object", "chat.completion.chunk"})
	if fp := resp.value("system_fingerprint"); fp != nil {
		head = append(head, member{"system_fingerprint", fp})
	}
	return head
}

func chatEvent(chunk object) sse.Event {
	data := pydantic.encode(chunk)
	return sse.Event{Data: string(data), Raw: sse.Encode("", data)}
}

// replayChoice is the choices of the chunks that replay a response's only choice (_replay_frames
// of a response with one choice): one chunk per piece of its delta (_replay_chunks), then its
// finish.
func replayChoice(choice object) [][]any {
	message, _ := asObject(choice.value("message"))
	pieces := replayChunks(replayDelta(message))
	firstText := 0
	for i, delta := range pieces {
		if text(delta.value("content")) != "" {
			firstText = i
			break
		}
	}
	logprobs := choice.value("logprobs")
	out := make([][]any, 0, len(pieces)+1)
	for i, delta := range pieces {
		c := object{{"index", json.Number("0")}, {"delta", delta}}
		if i == firstText && logprobs != nil {
			// only the first chunk with text keeps the choice's metadata (_replay_frame)
			c = append(c, member{"logprobs", dropNulls(logprobs, nil)})
		}
		out = append(out, []any{append(c, member{"finish_reason", nil})})
	}
	return append(out, []any{finishChoice(choice)})
}

// replayChoices is the choices of the chunks that replay a response with several choices: the
// response passes through the stream wrapper as one chunk, each choice with its whole message as
// its delta, then the wrapper finishes the first choice.
func replayChoices(choices []any) [][]any {
	all := make([]any, 0, len(choices))
	for i, c := range choices {
		choice, _ := asObject(c)
		message, _ := asObject(choice.value("message"))
		all = append(all, object{
			{"index", json.Number(strconv.Itoa(i))}, {"delta", replayDelta(message)}, {"finish_reason", nil},
		})
	}
	first, _ := asObject(choices[0])
	return [][]any{all, {finishChoice(first)}}
}

// finishChoice is the choice of the chunk that finishes a replayed choice: its finish_reason (or
// finish_details) and an empty delta.
func finishChoice(choice object) object {
	reason := choice.value("finish_reason")
	if reason == nil {
		reason = choice.value("finish_details")
	}
	return object{{"finish_reason", reason}, {"index", json.Number("0")}, {"delta", object{}}}
}

// The fields of a replayed delta (convert_dict_to_response.py).
var (
	// _REPLAY_REASONING_FIELDS
	reasoningFields = []string{"reasoning_content", "thinking_blocks", "reasoning_items"}
	// _REPLAY_LEAD_FIELDS
	leadFields = append(slices.Clone(reasoningFields), "role", "provider_specific_fields")
	// _REPLAY_TOOL_FIELDS
	toolFields = []string{"tool_calls", "function_call"}
	// _REPLAY_TEXT_FIELDS
	textFields = []string{"content", "annotations"}
)

// The order of a Delta's fields as it is written: its model fields, then the extra fields it was
// given, then the fields its __init__ sets.
var (
	deltaModelFields = []string{"reasoning_content", "thinking_blocks", "reasoning_items", "provider_specific_fields"}
	deltaInitFields  = []string{"content", "role", "function_call", "tool_calls", "audio", "images", "annotations"}
)

// replayDelta is the delta a stored message replays as (_first_replay_delta, dumped without its
// null fields): its tool calls as delta tool calls with their index.
func replayDelta(message object) object {
	delta := object{}
	for _, m := range message {
		switch {
		case m.val == nil:
		case m.key == "reasoning":
			// Delta maps a provider's reasoning to reasoning_content
			if message.value("reasoning_content") == nil {
				delta = append(delta, member{"reasoning_content", m.val})
			}
		case m.key == "tool_calls":
			if calls := deltaToolCalls(m.val); calls != nil {
				delta = append(delta, member{"tool_calls", calls})
			}
		case m.key == "function_call":
			if call, ok := asObject(m.val); ok {
				delta = append(delta, member{"function_call", functionOf(call)})
			} else {
				delta = append(delta, m)
			}
		case m.key == "images":
			// Delta keeps images only when there are some
			if images, ok := asArray(m.val); ok && len(images) > 0 {
				delta = append(delta, m)
			}
		default:
			delta = append(delta, m)
		}
	}
	return orderDelta(delta)
}

// orderDelta is the fields of a delta in the order a Delta writes them.
func orderDelta(fields object) object {
	out := make(object, 0, len(fields))
	for _, k := range deltaModelFields {
		if v, ok := fields.get(k); ok {
			out = append(out, member{k, v})
		}
	}
	for _, m := range fields {
		if !slices.Contains(deltaModelFields, m.key) && !slices.Contains(deltaInitFields, m.key) {
			out = append(out, m)
		}
	}
	for _, k := range deltaInitFields {
		if v, ok := fields.get(k); ok {
			out = append(out, member{k, v})
		}
	}
	return out
}

// deltaToolCalls is a message's tool calls as the delta's (ChatCompletionDeltaToolCall: id,
// function, type and the index each is given when it has none); nil for none.
func deltaToolCalls(v any) []any {
	calls, ok := asArray(v)
	if !ok || len(calls) == 0 {
		return nil
	}
	if _, ok := asObject(calls[0]); !ok {
		return nil
	}
	out := make([]any, 0, len(calls))
	for i, c := range calls {
		call, ok := asObject(c)
		if !ok {
			continue
		}
		d := object{}
		if id := call.value("id"); id != nil {
			d = append(d, member{"id", id})
		}
		if fn, ok := asObject(call.value("function")); ok {
			d = append(d, member{"function", functionOf(fn)})
		}
		typ := call.value("type")
		if typ == nil {
			typ = "function"
		}
		d = append(d, member{"type", typ})
		index := call.value("index")
		if index == nil {
			index = json.Number(strconv.Itoa(i))
		}
		out = append(out, append(d, member{"index", index}))
	}
	return out
}

// functionOf is a function call's arguments and name, as a Function writes them.
func functionOf(fn object) object {
	out := object{}
	for _, k := range []string{"arguments", "name"} {
		if v := fn.value(k); v != nil {
			out = append(out, member{k, v})
		}
	}
	for _, m := range fn {
		if m.key != "arguments" && m.key != "name" && m.val != nil {
			out = append(out, m)
		}
	}
	return out
}

// replayChunks is the deltas a choice's delta is replayed as (_replay_chunks): the reasoning
// (with the role) first, then the content word by word (the first word with the rest of the
// delta, the last with the annotations), then the tool calls.
func replayChunks(fields object) []object {
	var lead object
	if slices.ContainsFunc(reasoningFields, fields.has) {
		lead = pick(fields, leadFields)
	}
	pieces := contentPieces(fields.value("content"))
	if len(pieces) == 0 && len(lead) == 0 {
		return []object{fields}
	}
	if len(pieces) == 0 {
		rest := fields.without(func(k string) bool { return lead.has(k) || k == "content" })
		out := []object{orderDelta(lead)}
		if len(rest) > 0 {
			out = append(out, orderDelta(rest))
		}
		return out
	}
	tools := pick(fields, toolFields)
	annotations := pick(fields, []string{"annotations"})
	firstSlice := fields.without(func(k string) bool {
		return lead.has(k) || slices.Contains(toolFields, k) || slices.Contains(textFields, k)
	})
	var out []object
	if len(lead) > 0 {
		out = append(out, orderDelta(lead))
	}
	for i, piece := range pieces {
		delta := object{}
		if i == 0 {
			delta = append(delta, firstSlice...)
		}
		delta = append(delta, member{"content", piece})
		if i == len(pieces)-1 {
			delta = append(delta, annotations...)
		}
		out = append(out, orderDelta(delta))
	}
	if len(tools) > 0 {
		out = append(out, orderDelta(tools))
	}
	return out
}

// contentPieces is a content split into the words it is replayed as (_content_pieces): each
// word with the whitespace before it (at the start) and after it, as _REPLAY_CONTENT_SLICE_RE
// (\s*\S+\s*) finds them, so the pieces join back into the content; a content without a word
// goes in one piece.
func contentPieces(v any) []string {
	content := text(v)
	if content == "" {
		return nil
	}
	if strings.TrimFunc(content, isPySpace) == "" {
		return []string{content}
	}
	var out []string
	for rest := content; rest != ""; {
		word := strings.IndexFunc(rest, func(r rune) bool { return !isPySpace(r) })
		if word < 0 {
			break
		}
		end := word + strings.IndexFunc(rest[word:], isPySpace)
		if end < word {
			end = len(rest)
		}
		if next := strings.IndexFunc(rest[end:], func(r rune) bool { return !isPySpace(r) }); next >= 0 {
			end += next
		} else {
			end = len(rest)
		}
		out = append(out, rest[:end])
		rest = rest[end:]
	}
	return out
}

// isPySpace is whether r is whitespace to Python (str.isspace, and \s in a str pattern).
func isPySpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r >= 0x1c && r <= ' ', r == 0x85, r == 0xa0, r == 0x1680,
		r >= 0x2000 && r <= 0x200a, r == 0x2028, r == 0x2029, r == 0x202f, r == 0x205f, r == 0x3000:
		return true
	}
	return false
}

// pick is the fields of o named by keys, in o's order.
func pick(o object, keys []string) object {
	return o.without(func(k string) bool { return !slices.Contains(keys, k) })
}

// The fields of a replayed usage (Usage) in the order it writes them.
var (
	// CompletionTokensDetailsWrapper
	completionDetailFields = []string{"accepted_prediction_tokens", "audio_tokens", "reasoning_tokens",
		"rejected_prediction_tokens", "text_tokens", "image_tokens", "video_tokens"}
	// PromptTokensDetailsWrapper
	promptDetailFields = []string{"audio_tokens", "cached_tokens", "text_tokens", "image_tokens", "video_tokens",
		"web_search_requests", "google_maps_grounding_requests", "tool_use_tokens", "initial_prompt_tokens",
		"character_count", "image_count", "video_length_seconds", "audio_length_seconds", "query_count",
		"cache_write_tokens", "cache_creation_tokens", "cache_creation_token_details", "cached_tokens_details",
		"cache_type"}
)

// replayedUsage is the usage the usage chunk reports (_replayed_usage): the stored token counts,
// their details and the prompt cache counts, without the fields that are null; cost, if set, goes
// after the details, where the proxy writes the bill.
func replayedUsage(stored object, cost *float64) object {
	usage := object{
		{"completion_tokens", tokenCount(stored.value("completion_tokens"))},
		{"prompt_tokens", tokenCount(stored.value("prompt_tokens"))},
		{"total_tokens", tokenCount(stored.value("total_tokens"))},
	}
	if details, ok := asObject(stored.value("completion_tokens_details")); ok && len(details) > 0 {
		usage = append(usage, member{"completion_tokens_details", modelFields(details, completionDetailFields)})
	}
	if prompt := promptDetails(stored); prompt != nil {
		usage = append(usage, member{"prompt_tokens_details", modelFields(prompt, promptDetailFields)})
	}
	if cost != nil {
		usage = append(usage, member{"cost", *cost})
	}
	for _, k := range []string{"cache_creation_input_tokens", "cache_read_input_tokens"} {
		if n, ok := intCount(stored.value(k)); ok {
			usage = append(usage, member{k, n})
		}
	}
	return usage
}

// promptDetails is the prompt_tokens_details a replayed usage reports, nil for none: the stored
// details with cache_write_tokens and cache_creation_tokens the same (PromptTokensDetailsWrapper),
// then the cache counts of the usage (Usage's Anthropic mapping).
func promptDetails(stored object) object {
	details, ok := asObject(stored.value("prompt_tokens_details"))
	if ok && len(details) > 0 {
		write := details.value("cache_write_tokens")
		if write == nil {
			write = details.value("cache_creation_tokens")
		}
		if write == nil {
			if n, ok := intCount(details.value("cache_creation_input_tokens")); ok {
				write = n
			}
		}
		details = details.with("cache_write_tokens", write).with("cache_creation_tokens", write)
		if _, ok := details.value("cache_type").(string); !ok {
			details = details.with("cache_type", nil)
		}
	} else {
		details = nil
	}
	if n, ok := intCount(stored.value("cache_read_input_tokens")); ok {
		details = details.with("cached_tokens", n)
	}
	if n, ok := intCount(stored.value("cache_creation_input_tokens")); ok {
		details = details.with("cache_write_tokens", n).with("cache_creation_tokens", n)
	}
	return details
}

// modelFields is the non-null fields of a model's dump: its fields in order, then its extra
// fields.
func modelFields(o object, fields []string) object {
	out := object{}
	for _, k := range fields {
		if v := o.value(k); v != nil {
			out = append(out, member{k, dropNulls(v, nil)})
		}
	}
	for _, m := range o {
		if !slices.Contains(fields, m.key) && m.val != nil {
			out = append(out, member{m.key, dropNulls(m.val, nil)})
		}
	}
	return out
}

// tokenCount is a stored token count, 0 for none.
func tokenCount(v any) any {
	if n, ok := intCount(v); ok {
		return n
	}
	return json.Number("0")
}

// intCount is v when it is an integer (or a string or float that is one, as pydantic's lax int
// reads them).
func intCount(v any) (json.Number, bool) {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return json.Number(strconv.FormatInt(i, 10)), true
		}
		if f, err := x.Float64(); err == nil && f == float64(int64(f)) {
			return json.Number(strconv.FormatInt(int64(f), 10)), true
		}
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return json.Number(strconv.FormatInt(i, 10)), true
		}
	}
	return "", false
}
