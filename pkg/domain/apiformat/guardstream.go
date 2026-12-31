package apiformat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/thinking"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// Stream is a whole stream held back while the post_call guardrails check it.
type Stream struct {
	// Events are what the client gets once the guardrails let the stream through.
	Events []sse.Event
	// Response is the response the events carry.
	Response map[string]any
	// Earlier is the text the client gets ahead of the answer of a Responses stream: the text of the
	// streams a fallback continued. A guardrail that masks it puts it into the answer, masked, and
	// leaves this empty.
	Earlier string
	// Refused is whether the events only say that a guardrail refused the answer.
	Refused bool

	// joined is whether the answer starts with what Earlier was.
	joined bool
}

// Guard runs g over the texts of s and changes s to what the client may get. How a stream is checked
// and masked is LiteLLM's, by API:
//
//   - Chat Completions: the answer is sent as one chunk, masked; what a chunk cannot say of it (a
//     refusal, which is not checked) is left out.
//   - Messages: the text blocks are checked as one text. A mask is applied only with
//     mask_response_content, by sending the answer again as a stream; a block is then an error event
//     of a stream that is otherwise a success.
//   - Responses: the texts of the final event are masked; those of the events before it only with
//     mask_response_content.
func (s *Stream) Guard(ctx context.Context, g guardrail.Guardrail, req *hook.Request) error {
	switch req.CallType {
	case hook.CallTypeCompletion:
		return s.guardChat(ctx, g, req)
	case hook.CallTypeAnthropicMessages:
		return s.guardMessages(ctx, g, req)
	case hook.CallTypeResponses:
		return s.guardResponses(ctx, g, req)
	}
	return nil
}

func guardStreamed(ctx context.Context, g guardrail.Guardrail, req *hook.Request, slots []Slot) error {
	return guard(ctx, g, req, guardrail.InputResponse, guardrail.PostCall, slots, nil, nil)
}

func (s *Stream) guardChat(ctx context.Context, g guardrail.Guardrail, req *hook.Request) error {
	if len(asList(s.Response["choices"])) == 0 {
		return nil
	}
	for _, c := range asList(s.Response["choices"]) {
		if choice, ok := asMap(c); ok {
			if msg, ok := asMap(choice["message"]); ok {
				delete(msg, "refusal")
			}
		}
	}
	if err := guardStreamed(ctx, g, req, chatResponseSlots(s.Response)); err != nil {
		return err
	}
	s.Events = chatAsChunk(s.Response)
	return nil
}

// chatAsChunk is a chat completion as a stream of one chunk (convert_model_response_to_streaming). As
// LiteLLM's, it has no logprobs, which would name the tokens a guardrail masked.
func chatAsChunk(resp map[string]any) []sse.Event {
	choices := []any{}
	for _, c := range asList(resp["choices"]) {
		choice, ok := asMap(c)
		if !ok {
			continue
		}
		msg, _ := asMap(choice["message"])
		delta := withoutNull(msg)
		for _, k := range []string{"tool_calls", "thinking_blocks"} {
			entries := asList(delta[k])
			if len(entries) == 0 {
				continue
			}
			numbered := make([]any, len(entries))
			for i, e := range entries {
				entry, _ := asMap(e)
				entry = maps.Clone(entry)
				entry["index"] = i
				numbered[i] = entry
			}
			delta[k] = numbered
		}
		choices = append(choices, map[string]any{"index": choice["index"], "delta": delta, "finish_reason": choice["finish_reason"]})
	}
	chunk := map[string]any{
		"id": resp["id"], "object": "chat.completion.chunk", "created": resp["created"], "model": resp["model"], "choices": choices,
	}
	for _, k := range []string{"system_fingerprint", "service_tier"} {
		if resp[k] != nil {
			chunk[k] = resp[k]
		}
	}
	if usage, ok := asMap(resp["usage"]); ok {
		chunk["usage"] = withoutNull(usage)
	}
	return []sse.Event{event("", chunk), {Data: "[DONE]", Raw: sse.Encode("", []byte("[DONE]"))}}
}

// withoutNull is a copy of m without its null values, at any depth of objects.
func withoutNull(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if inner, ok := asMap(v); ok {
			v = withoutNull(inner)
		}
		if v != nil {
			out[k] = v
		}
	}
	return out
}

func event(name string, data map[string]any) sse.Event {
	b, _ := translate.Marshal(data)
	return sse.Event{Name: name, Data: string(b), Raw: sse.Encode(name, b)}
}

func messagesEvent(data map[string]any) sse.Event {
	return event(data["type"].(string), data)
}

func (s *Stream) guardMessages(ctx context.Context, g guardrail.Guardrail, req *hook.Request) error {
	masks := g.Base().MaskResponseContent
	if masks && !s.wholeMessage() {
		s.refuse(g.Base().Name + ": streamed response could not be assembled for scanning, blocking it")
		return nil
	}
	var texts []string
	for _, slot := range anthropicResponseSlots(s.Response) {
		texts = append(texts, slot.Text)
	}
	if len(texts) == 0 {
		return nil
	}
	var masked *string
	joined := Slot{Text: strings.Join(texts, ""), Set: func(v string) { masked = &v }}
	err := guardStreamed(ctx, g, req, []Slot{joined})
	if !masks {
		return err
	}
	if block, ok := errors.AsType[*hook.HTTPError](err); ok {
		message, _ := block.MessageAndFields()
		s.refuse(message)
		return nil
	}
	if err == nil && masked != nil {
		s.Response = maskedMessage(s.Response, *masked)
		s.Events = messageAsStream(s.Response)
	}
	return err
}

func (s *Stream) refuse(message string) {
	s.Events, s.Refused = []sse.Event{guardrailErrorEvent(message)}, true
}

// guardrailErrorEvent is how LiteLLM refuses a Messages stream whose headers are out
// (anthropic_sse_error_frames).
func guardrailErrorEvent(message string) sse.Event {
	return messagesEvent(map[string]any{"type": "error", "error": map[string]any{"type": "guardrail_error", "message": message}})
}

// wholeMessage is whether the events carry a message that did not fail.
func (s *Stream) wholeMessage() bool {
	started := false
	for _, ev := range s.Events {
		var data struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(ev.Data), &data) != nil {
			continue
		}
		switch data.Type {
		case "message_start":
			started = true
		case "error":
			return false
		}
	}
	return started
}

// maskedMessage is msg with text as its text, in the order LiteLLM rebuilds a message from the chat
// response it assembled: what the model thought, the server's tool calls, the text (without its
// citations), and the tool calls.
func maskedMessage(msg map[string]any, text string) map[string]any {
	var thought, server, calls, others []any
	for _, b := range asList(msg["content"]) {
		block, _ := asMap(b)
		switch block["type"] {
		case "text":
		case "thinking", "redacted_thinking":
			thought = append(thought, b)
		case "tool_use":
			calls = append(calls, b)
		case "server_tool_use":
			server = append(server, b)
		default:
			others = append(others, b)
		}
	}
	out := maps.Clone(msg)
	out["content"] = slices.Concat(thought, server, others, []any{map[string]any{"type": "text", "text": text}}, calls)
	return out
}

// messageAsStream is a message as a stream (LiteLLM's FakeAnthropicMessagesStreamIterator).
func messageAsStream(msg map[string]any) []sse.Event {
	usage := map[string]any{}
	reported, _ := asMap(msg["usage"])
	for _, k := range []string{"input_tokens", "output_tokens"} {
		usage[k] = 0
		if reported[k] != nil {
			usage[k] = reported[k]
		}
	}
	for _, k := range []string{"cache_creation_input_tokens", "cache_read_input_tokens"} {
		if tokens(reported[k]) > 0 {
			usage[k] = reported[k]
		}
	}
	events := []sse.Event{messagesEvent(map[string]any{"type": "message_start", "message": map[string]any{
		"id": msg["id"], "type": "message", "role": "assistant", "model": msg["model"], "content": []any{},
		"stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": usage["input_tokens"], "output_tokens": 0},
	}})}
	for i, b := range asList(msg["content"]) {
		block, _ := asMap(b)
		start, deltas := blockAsStream(block)
		events = append(events, messagesEvent(map[string]any{"type": "content_block_start", "index": i, "content_block": start}))
		for _, d := range deltas {
			events = append(events, messagesEvent(map[string]any{"type": "content_block_delta", "index": i, "delta": d}))
		}
		events = append(events, messagesEvent(map[string]any{"type": "content_block_stop", "index": i}))
	}
	return append(events,
		messagesEvent(map[string]any{"type": "message_delta", "usage": usage, "delta": map[string]any{
			"stop_reason": msg["stop_reason"], "stop_sequence": msg["stop_sequence"],
		}}),
		messagesEvent(map[string]any{"type": "message_stop", "usage": usage}))
}

// blockAsStream is the block a content_block_start announces for block, and the deltas that fill it.
func blockAsStream(block map[string]any) (start map[string]any, deltas []map[string]any) {
	switch block["type"] {
	case "text":
		return map[string]any{"type": "text", "text": ""}, []map[string]any{{"type": "text_delta", "text": block["text"]}}
	case "thinking":
		if text, _ := block["thinking"].(string); text != "" {
			deltas = append(deltas, map[string]any{"type": "thinking_delta", "thinking": text})
		}
		signature, _ := block["signature"].(string)
		return map[string]any{"type": "thinking", "thinking": "", "signature": ""},
			append(deltas, map[string]any{"type": "signature_delta", "signature": signature})
	case "tool_use", "server_tool_use":
		start = maps.Clone(block)
		start["input"] = map[string]any{}
		input := block["input"]
		if input == nil {
			input = map[string]any{}
		}
		return start, []map[string]any{{"type": "input_json_delta", "partial_json": pytext.Dumps(input)}}
	}
	return block, nil
}

// responsesStream is a Responses stream whose texts can be written back into its events.
type responsesStream struct {
	events  []sse.Event
	parsed  []map[string]any
	changed []bool
	// last is where the stream that answered starts: the events before it are of the streams a
	// fallback continued. final is the index of the event with the whole response, -1 without one.
	last, final int
	// blanked is whether the text of the events before last is told by those after them
	blanked bool
}

func parseResponsesStream(events []sse.Event) *responsesStream {
	rs := &responsesStream{events: events, parsed: make([]map[string]any, len(events)), changed: make([]bool, len(events)), final: -1}
	for i, ev := range events {
		dec := json.NewDecoder(strings.NewReader(ev.Data))
		dec.UseNumber()
		if dec.Decode(&rs.parsed[i]) != nil {
			rs.parsed[i] = nil
			continue
		}
		switch rs.parsed[i]["type"] {
		case "response.created":
			rs.last, rs.final = i, -1
		case "response.completed", "response.incomplete", "response.failed":
			rs.final = i
		}
	}
	return rs
}

func (s *Stream) guardResponses(ctx context.Context, g guardrail.Guardrail, req *hook.Request) error {
	rs := parseResponsesStream(s.Events)
	var to deliver
	if g.Base().MaskResponseContent {
		to = rs.deliver
	}
	streamed := rs.streamed(rs.last, len(rs.events))
	envelope := map[string]any{}
	if rs.final >= 0 {
		envelope, _ = asMap(rs.parsed[rs.final]["response"])
	}

	answer, reasoning := responsesResponseSlots(envelope, to), reasoningSlots(envelope, to)
	inFinal := len(answer) > 0
	if len(answer) == 0 {
		answer = responsesResponseSlots(streamed, to)
	}
	if s.Earlier != "" || s.joined {
		answer = s.withEarlier(answer, func(v string, written bool) {
			switch {
			case written && to != nil:
				s.Earlier, s.joined = "", true
				rs.blanked = true
				rs.writeEarlier("")
			case written && inFinal:
				s.Earlier, s.joined = "", true
			case !written && to != nil:
				s.Earlier = v
				rs.writeEarlier(v)
			}
		})
	}
	// what streamed without coming back in the final response
	var outside []Slot
	for _, slot := range slices.Concat(responsesResponseSlots(streamed, to), reasoningSlots(streamed, to), rs.strays(rs.last, len(rs.events), to)) {
		if !slices.ContainsFunc(slices.Concat(answer, reasoning), func(held Slot) bool { return held.holds(slot) }) {
			outside = append(outside, slot)
		}
	}
	outside = append(outside, rs.earlierSlots(s.Earlier, to != nil)...)

	var masked []rewritten
	noting(&masked, answer, reasoning, outside)
	for _, slots := range [][]Slot{rs.finalChanges(answer), rs.finalChanges(distinct(reasoning)), distinct(outside)} {
		if err := guardStreamed(ctx, g, req, slots); err != nil {
			return err
		}
	}
	rs.dropRemains(masked, to != nil)
	switch {
	case rs.final < 0 && to != nil && streamed != nil:
		s.Response = streamed
		s.Response["output"] = slices.DeleteFunc(asList(streamed["output"]), func(item any) bool { return item == nil })
	case rs.final >= 0 && rs.changed[rs.final]:
		s.Response = maskedAnswer(s.Response, plain(envelope))
	}
	s.Events = rs.encoded()
	return nil
}

// rewritten is a text a guardrail masked, and what it made of it.
type rewritten struct{ from, to string }

// noting adds what becomes of the texts of slots to masked.
func noting(masked *[]rewritten, slots ...[]Slot) {
	for _, list := range slots {
		for i, slot := range list {
			list[i].Set = func(v string) {
				*masked = append(*masked, rewritten{slot.Text, v})
				slot.Set(v)
			}
		}
	}
}

// dropRemains takes the parts of masked texts out of the provider_specific_fields of the final event, and with all of
// the others: a stream gathers there what the last chunk with each field had, such as the last piece of what a Converse
// model thought. On their own the guardrail may not see them for what they are.
func (rs *responsesStream) dropRemains(masked []rewritten, all bool) {
	if len(masked) == 0 {
		return
	}
	for i, ev := range rs.parsed {
		if i != rs.final && !all {
			continue
		}
		resp, _ := asMap(ev["response"])
		if fields, ok := asMap(resp["provider_specific_fields"]); ok && dropParts(fields, masked) {
			rs.changed[i] = true
		}
	}
}

// dropParts empties the strings in v that are part of a text in masked and not of what it became, but for names of
// the API. It reports whether it did.
func dropParts(v any, masked []rewritten) bool {
	changed := false
	part := func(s string) bool {
		return s != "" && slices.ContainsFunc(masked, func(r rewritten) bool {
			return strings.Contains(r.from, s) && !strings.Contains(r.to, s)
		})
	}
	switch n := v.(type) {
	case map[string]any:
		for k, child := range n {
			if s, ok := child.(string); ok && k != "type" && k != "id" && part(s) {
				n[k], changed = "", true
			} else if dropParts(child, masked) {
				changed = true
			}
		}
	case []any:
		for i, child := range n {
			if s, ok := child.(string); ok && part(s) {
				n[i], changed = "", true
			} else if dropParts(child, masked) {
				changed = true
			}
		}
	}
	return changed
}

// earlierSlots are the texts of the streams that a fallback continued, but for checked, their joined answers; they are
// written into the events of their stream when masks is set.
func (rs *responsesStream) earlierSlots(checked string, masks bool) []Slot {
	var out []Slot
	from := 0
	for i := 1; i <= rs.last; i++ {
		if i < rs.last && rs.parsed[i]["type"] != "response.created" {
			continue
		}
		start, end := from, i
		from = i
		var to deliver
		if masks {
			to = func(at place, v string) { rs.write(start, end, at, v) }
		}
		resp := rs.streamed(start, end)
		for _, slot := range slices.Concat(responsesResponseSlots(resp, to), reasoningSlots(resp, to), rs.strays(start, end, to)) {
			if !answers(slot) {
				out = append(out, slot)
				continue
			}
			if isRefusal(resp, slot.at) {
				out = append(out, slot)
			} else if !strings.Contains(checked, slot.Text) {
				set := slot.Set
				slot.Set = func(v string) {
					if rs.blanked {
						v = ""
					}
					set(v)
				}
				out = append(out, slot)
			}
		}
	}
	return out
}

// isRefusal is whether the part at of the answer resp is a refusal.
func isRefusal(resp map[string]any, at place) bool {
	if at.output == noOutput {
		return false
	}
	item, _ := asMap(asList(resp["output"])[at.output])
	part, _ := asMap(asList(item["content"])[at.part])
	return partTextField(part) == "refusal"
}

// writeEarlier writes v as the answer of the streams that a fallback continued: the first event with a part of
// it says all, and the others nothing.
func (rs *responsesStream) writeEarlier(v string) {
	said := map[any]bool{}
	for i, ev := range rs.parsed[:rs.last] {
		typ := ev["type"]
		say := func(m map[string]any, field string) {
			m[field] = v
			if said[typ] {
				m[field] = ""
			}
			said[typ], rs.changed[i] = true, true
			hideTokens(m)
		}
		var parts []any
		switch item, _ := asMap(ev["item"]); {
		case typ == "response.output_text.delta":
			say(ev, "delta")
		case typ == "response.output_text.done":
			say(ev, "text")
		case ev["part"] != nil:
			parts = []any{ev["part"]}
		case item["type"] == "message":
			parts = asList(item["content"])
		}
		for _, p := range parts {
			if part, _ := asMap(p); part["type"] == "output_text" && part["text"] != "" {
				say(part, "text")
			}
		}
	}
}

// answers is whether s is a text of the answer.
func answers(s Slot) bool { return s.at.kind == placeAnswer }

// holds is whether other, a text that streamed, is of the text s of the final response.
func (s Slot) holds(other Slot) bool {
	a, b := s.at, other.at
	same := a == b || a.output == b.output && a.part == b.part && a.reasoning() && b.reasoning() &&
		(a.kind == placeContentOnly || b.kind == placeContentOnly || a.kind == b.kind)
	return same && (strings.HasPrefix(s.Text, other.Text) || strings.HasSuffix(s.Text, other.Text))
}

func (p place) reasoning() bool {
	return p.kind == placeSummary || p.kind == placeContent || p.kind == placeContentOnly
}

// streamed is the response the events from up to to carry, without the final event's. Its items are where the
// events say, with nil for one that they skip.
func (rs *responsesStream) streamed(from, to int) map[string]any {
	asm := NewStreamAssembler(hook.CallTypeResponses)
	for i := from; i < to; i++ {
		if i != rs.final {
			asm.Add([]byte(rs.events[i].Data))
		}
	}
	asm.final = false
	resp := asm.Response()
	if len(asm.output) > 0 {
		resp["output"] = asm.output
	}
	return resp
}

// noOutput is the output item of a text whose events do not say which item it is of.
const noOutput = -1

// strays are the texts of the events from up to to that do not say which output item they are of.
func (rs *responsesStream) strays(from, to int, set deliver) []Slot {
	asm := NewStreamAssembler(hook.CallTypeResponses)
	for i := from; i < to; i++ {
		ev := rs.parsed[i]
		if typ, _ := ev["type"].(string); i != rs.final && ev["response"] == nil && ev["output_index"] == nil {
			// an answer and what the model thought are of two items
			item := 0
			if strings.Contains(typ, "reasoning") {
				item = 1
			}
			ev = maps.Clone(ev)
			ev["output_index"] = item
			b, _ := json.Marshal(ev)
			asm.Add(b)
		}
	}
	var deliverStray deliver
	if set != nil {
		deliverStray = func(at place, v string) {
			at.output = noOutput
			set(at, v)
		}
	}
	resp := map[string]any{"output": asm.output}
	slots := slices.Concat(responsesResponseSlots(resp, deliverStray), reasoningSlots(resp, deliverStray))
	for i := range slots {
		slots[i].at.output = noOutput
	}
	return slots
}

// withEarlier puts the text of the streams a fallback continued ahead of the first text of slots, so
// a text that runs over the seam is checked as one. When it is masked the client gets it in the
// stream that answered, and nothing of the earlier ones; masked is then called with the
// text, and with whether it was written into one of slots.
func (s *Stream) withEarlier(slots []Slot, masked func(v string, written bool)) []Slot {
	for i, slot := range slots {
		if !answers(slot) {
			continue
		}
		slots[i].Text = s.Earlier + slot.Text
		slots[i].Set = func(v string) {
			slot.Set(v)
			masked(v, true)
		}
		return slots
	}
	if s.Earlier == "" {
		return slots
	}
	return append([]Slot{{Text: s.Earlier, Set: func(v string) { masked(v, false) }}}, slots...)
}

// finalChanges are slots of the final event, which changes when one is set.
func (rs *responsesStream) finalChanges(slots []Slot) []Slot {
	if rs.final < 0 {
		return slots
	}
	for i, slot := range slots {
		slots[i].Set = func(v string) {
			slot.Set(v)
			rs.changed[rs.final] = true
		}
	}
	return slots
}

// deliver writes v into the events of the text at (OpenAIResponsesHandler's
// _sync_stream_events_with_rewrites): the first delta says all of it and the others nothing.
func (rs *responsesStream) deliver(at place, v string) {
	if at.kind == placeProvider {
		rs.deliverProvider(at.part, v)
		return
	}
	rs.write(rs.last, len(rs.events), at, v)
}

// write writes v into the events from up to to of the text at.
func (rs *responsesStream) write(from, to int, at place, v string) {
	next := v
	for i := from; i < to; i++ {
		if ev := rs.parsed[i]; i != rs.final && ev != nil && index(ev["output_index"]) == at.output {
			rs.changed[i] = at.write(ev, v, &next) || rs.changed[i]
		}
	}
}

// deliverProvider writes v into the thinking block at block of provider_specific_fields, in the events
// before the final one that carry them.
func (rs *responsesStream) deliverProvider(block int, v string) {
	for i := rs.last; i < len(rs.events); i++ {
		if i == rs.final || rs.parsed[i] == nil {
			continue
		}
		resp, _ := asMap(rs.parsed[i]["response"])
		fields, _ := asMap(resp["provider_specific_fields"])
		if blocks := asList(fields["thinking_blocks"]); block < len(blocks) {
			if b, ok := asMap(blocks[block]); ok {
				thinking.SetText(b, v)
				rs.changed[i] = true
			}
		}
	}
}

// partIndex is the index of a part an event names; the first when it names none.
func partIndex(v any) int {
	if v == nil {
		return 0
	}
	return index(v)
}

// index is the output index an event names; noOutput when it names none.
func index(v any) int {
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return noOutput
}

// write writes v into ev when it carries the text at p, and next, v until a delta said it, into a
// delta. It reports whether it did.
func (p place) write(ev map[string]any, v string, next *string) bool {
	typ, _ := ev["type"].(string)
	if item, ok := asMap(ev["item"]); ok && (typ == "response.output_item.added" || typ == "response.output_item.done") {
		return p.writeItem(item, v)
	}
	field := ""
	switch {
	case p.kind == placeAnswer && typ == "response.content_part.added" && partIndex(ev["content_index"]) == p.part:
		// a part that is announced with text says the start of it
		part, _ := asMap(ev["part"])
		if part[partTextField(part)] == "" {
			return hideTokens(part)
		}
		said := writePart(part, *next)
		if said {
			*next = ""
		}
		return said
	case p.kind == placeAnswer && partIndex(ev["content_index"]) == p.part:
		field = map[string]string{
			"response.output_text.delta": "delta", "response.refusal.delta": "delta",
			"response.output_text.done": "text", "response.refusal.done": "refusal", "response.content_part.done": "part",
		}[typ]
	case (p.kind == placeContent || p.kind == placeContentOnly) && partIndex(ev["content_index"]) == p.part:
		field = map[string]string{
			"response.reasoning_text.delta": "delta", "response.reasoning_text.done": "text",
			"response.content_part.added": "part", "response.content_part.done": "part",
		}[typ]
	}
	if (p.kind == placeSummary || p.kind == placeContentOnly) && partIndex(ev["summary_index"]) == p.part && field == "" {
		field = map[string]string{
			"response.reasoning_summary_text.delta": "delta", "response.reasoning_summary_text.done": "text",
			"response.reasoning_summary_part.added": "part", "response.reasoning_summary_part.done": "part",
		}[typ]
	}
	switch field {
	case "":
		return false
	case "part":
		return writePart(ev["part"], v)
	case "delta":
		ev["delta"], *next = *next, ""
		hideTokens(ev)
	default:
		ev[field] = v
		hideTokens(ev)
	}
	return true
}

// writePart writes v as the text of a part that has one: a part that was only announced stays empty, without the
// tokens of what follows.
func writePart(p any, v string) bool {
	part, ok := asMap(p)
	if !ok {
		return false
	}
	field := partTextField(part)
	if text, ok := part[field].(string); !ok || text == "" {
		return hideTokens(part)
	}
	part[field] = v
	hideTokens(part)
	return true
}

// hideTokens empties the logprobs beside a masked text, which name the tokens of the original.
// It reports whether there were any.
func hideTokens(m map[string]any) bool {
	if len(asList(m["logprobs"])) == 0 {
		return false
	}
	m["logprobs"] = []any{}
	return true
}

func (p place) writeItem(item map[string]any, v string) bool {
	part := func(field string) bool {
		parts := asList(item[field])
		return p.part < len(parts) && writePart(parts[p.part], v)
	}
	switch p.kind {
	case placeAnswer, placeContent:
		return part("content")
	case placeSummary:
		return part("summary")
	case placeContentOnly:
		content, summary := part("content"), part("summary")
		return content || summary
	case placeThinking:
		setThinking(item, p.part, v)
		return true
	case placeCompaction:
		if slot, ok := compactionSlot(item); ok {
			slot.Set(v)
			return true
		}
	}
	return false
}

// encoded are the events as the client gets them.
func (rs *responsesStream) encoded() []sse.Event {
	out := slices.Clone(rs.events)
	for i, changed := range rs.changed {
		if changed {
			out[i] = event(rs.events[i].Name, rs.parsed[i])
		}
	}
	return out
}

// maskedAnswer is the response provider with what the final event has of the answer, masked. All else stays the
// provider's: the event names the model that the client asked for, and its usage holds the proxy's cost and the tokens
// of the streams that a fallback continued, which are not of this response.
func maskedAnswer(provider, final map[string]any) map[string]any {
	if provider == nil {
		return final
	}
	out := maps.Clone(provider)
	for _, k := range []string{"output", "provider_specific_fields"} {
		if v, ok := final[k]; ok {
			out[k] = v
		}
	}
	return out
}

// plain is m as json.Unmarshal reads it.
func plain(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.NewDecoder(bytes.NewReader(b)).Decode(&out)
	return out
}
