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
}

// Guard runs g over the texts of s and changes s to what the client may get. How a stream is checked
// and masked is LiteLLM's, by API:
//
//   - Chat Completions: the answer is sent as one chunk, masked; what a chunk cannot say of it (a
//     refusal, which is not checked) is left out.
//   - Messages: the text blocks are checked as one text, and a mask is applied by sending the answer again
//     as a stream. With mask_response_content a block is an error event of a stream that is otherwise a success.
//   - Responses: the texts of the final event are masked, and those of the events before it.
//
// What no guardrail reads of a masked answer is masked too (see unreadMask).
//
// LiteLLM masks a Messages stream, and the events of a Responses stream before its last, only with
// mask_response_content: without it the client gets what the guardrail masked.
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

func guardStreamed(ctx context.Context, g guardrail.Guardrail, req *hook.Request, slots []Slot, resp map[string]any, calls bool) error {
	return guardAnswer(ctx, g, req, guardrail.PostCall, slots, resp, calls)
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
	if err := guardStreamed(ctx, g, req, chatResponseSlots(s.Response), s.Response, false); err != nil {
		return err
	}
	unreadOf(req).in(s.Response)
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
		if calls := asList(delta["tool_calls"]); len(calls) > 0 {
			numbered := make([]any, len(calls))
			for i, tc := range calls {
				call, _ := asMap(tc)
				call = maps.Clone(call)
				call["index"] = i
				numbered[i] = call
			}
			delta["tool_calls"] = numbered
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
		u := withoutNull(usage)
		// of a cached answer: written as the other events of its stream
		switch spent := u["cost"].(type) {
		case float64:
			u["cost"] = json.Number(pytext.OrjsonFloat(spent))
		case json.Number:
			if f, err := spent.Float64(); err == nil {
				u["cost"] = json.Number(pytext.OrjsonFloat(f))
			}
		}
		chunk["usage"] = u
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
		req.AddAppliedGuardrail(g.Base().Name)
		s.refuse(unassembled(g))
		return nil
	}
	var texts []string
	for _, b := range asList(s.Response["content"]) {
		if block, _ := asMap(b); block["type"] == "text" {
			text, _ := block["text"].(string)
			texts = append(texts, text)
		}
	}
	var changed bool
	slots := anthropicStreamSlots(s.Response)
	for i, slot := range slots {
		slots[i].Set = func(v string) { changed = true; slot.Set(v) }
	}
	var text *string
	if joined := strings.Join(texts, ""); joined != "" {
		slots = append(slots, Slot{Text: joined, Set: func(v string) { changed, text = true, &v }})
	}
	err := guardAnswer(ctx, g, req, guardrail.PostCall, slots, s.Response, !masks && len(asList(s.Response["content"])) > 0)
	if block, ok := errors.AsType[*hook.HTTPError](err); ok && masks {
		message, _ := block.MessageAndFields()
		s.refuse(message)
		return nil
	}
	if err != nil || !changed {
		return err
	}
	if text != nil {
		s.Response = maskedMessage(s.Response, *text)
	}
	if i := s.lastOf("error"); i >= 0 {
		// it failed after what was masked, which no other event may tell
		s.Events = []sse.Event{s.Events[i]}
		return nil
	}
	if !masks && s.lastOf("message_stop") < 0 {
		s.refuse(unassembled(g))
		return nil
	}
	unreadOf(req).in(s.Response)
	s.Events = messageAsStream(s.Response)
	return nil
}

// unassembled is how a Messages stream that failed before its answer was whole is refused.
func unassembled(g guardrail.Guardrail) string {
	return g.Base().Name + ": streamed response could not be assembled for scanning, blocking it"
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
func (s *Stream) wholeMessage() bool { return s.lastOf("message_start") >= 0 && s.lastOf("error") < 0 }

// lastOf is the index of the last event of the type typ, -1 without any.
func (s *Stream) lastOf(typ string) int {
	for i, ev := range slices.Backward(s.Events) {
		var data struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(ev.Data), &data) == nil && data.Type == typ {
			return i
		}
	}
	return -1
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
	if out["stop_reason"] == nil {
		out["stop_reason"] = "end_turn"
	}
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
	to := deliver(rs.deliver)
	streamed := rs.streamed(rs.last, len(rs.events))
	envelope := map[string]any{}
	if rs.final >= 0 {
		envelope, _ = asMap(rs.parsed[rs.final]["response"])
	}

	answer, reasoning := responsesResponseSlots(envelope, to), reasoningSlots(envelope, to)
	if len(answer) == 0 {
		answer = responsesResponseSlots(streamed, to)
	}
	if s.Earlier != "" {
		answer = s.withEarlier(answer, func(rest string) {
			s.Earlier = rest
			rs.writeEarlier(rest)
		})
	}
	// what streamed without coming back in the final response
	var outside []Slot
	for _, slot := range slices.Concat(responsesResponseSlots(streamed, to), reasoningSlots(streamed, to)) {
		if !slices.ContainsFunc(slices.Concat(answer, reasoning), func(held Slot) bool { return held.holds(slot) }) {
			outside = append(outside, slot)
		}
	}
	outside = append(outside, rs.earlierSlots(s.Earlier)...)

	calls := []map[string]any{envelope, nil, nil}
	if g.Base().Tools.Calls {
		calls[2] = callsOutside(append(rs.earlierOutputs(), asList(streamed["output"])...), envelope)
	}
	for i, slots := range [][]Slot{rs.finalChanges(answer), rs.finalChanges(distinct(reasoning)), distinct(outside)} {
		if err := guardStreamed(ctx, g, req, slots, calls[i], i == 0 && callsTools(req.CallType, envelope)); err != nil {
			return err
		}
	}
	rs.maskUnread(unreadOf(req), streamed)
	switch {
	case rs.final < 0 && streamed != nil:
		s.Response = streamed
		s.Response["output"] = slices.DeleteFunc(asList(streamed["output"]), func(item any) bool { return item == nil })
	case rs.final >= 0 && rs.changed[rs.final]:
		s.Response = plain(envelope)
	}
	s.Events = rs.encoded()
	return nil
}

// earlierStreams are where the streams that a fallback continued start, and where the one that answered does.
func (rs *responsesStream) earlierStreams() []int {
	starts := []int{0}
	for i := 1; i <= rs.last; i++ {
		if i == rs.last || rs.parsed[i]["type"] == "response.created" {
			starts = append(starts, i)
		}
	}
	return starts
}

// earlierOutputs are the items of the streams that a fallback continued.
func (rs *responsesStream) earlierOutputs() []any {
	var out []any
	starts := rs.earlierStreams()
	for i, end := range starts[1:] {
		out = append(out, asList(rs.streamed(starts[i], end)["output"])...)
	}
	return out
}

// earlierSlots are the texts of the streams that a fallback continued, but for checked, their joined answers.
func (rs *responsesStream) earlierSlots(checked string) []Slot {
	var out []Slot
	starts := rs.earlierStreams()
	for i, end := range starts[1:] {
		start := starts[i]
		to := func(at place, v string) { rs.write(start, end, at, v) }
		resp := rs.streamed(start, end)
		for _, slot := range slices.Concat(responsesResponseSlots(resp, to), reasoningSlots(resp, to)) {
			if !answers(slot) || isRefusal(resp, slot.at) || !strings.Contains(checked, slot.Text) {
				out = append(out, slot)
			}
		}
	}
	return out
}

// isRefusal is whether the part at of the answer resp is a refusal.
func isRefusal(resp map[string]any, at place) bool {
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

// withEarlier puts the text of the streams a fallback continued ahead of the first text of slots, so
// a text that runs over the seam is checked as one. When it is masked the client gets it in the
// stream that answered, and nothing of the earlier ones; masked is then called
// with the text that none of slots took.
func (s *Stream) withEarlier(slots []Slot, masked func(rest string)) []Slot {
	for i, slot := range slots {
		if !answers(slot) {
			continue
		}
		slots[i].Text = s.Earlier + slot.Text
		slots[i].Set = func(v string) {
			slot.Set(v)
			masked("")
		}
		return slots
	}
	return append([]Slot{{Text: s.Earlier, Set: masked}}, slots...)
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

func index(v any) int {
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return -1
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
	case p.kind == placeAnswer && index(ev["content_index"]) == p.part:
		field = map[string]string{
			"response.output_text.delta": "delta", "response.refusal.delta": "delta",
			"response.output_text.done": "text", "response.refusal.done": "refusal", "response.content_part.done": "part",
		}[typ]
	case (p.kind == placeContent || p.kind == placeContentOnly) && index(ev["content_index"]) == p.part:
		field = map[string]string{
			"response.reasoning_text.delta": "delta", "response.reasoning_text.done": "text",
			"response.content_part.added": "part", "response.content_part.done": "part",
		}[typ]
	}
	if (p.kind == placeSummary || p.kind == placeContentOnly) && max(index(ev["summary_index"]), 0) == p.part && field == "" {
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

// writePart writes v as the text of a part that has one: a part that was only announced stays empty.
func writePart(p any, v string) bool {
	part, ok := asMap(p)
	if !ok {
		return false
	}
	field := partTextField(part)
	if text, ok := part[field].(string); !ok || text == "" {
		return false
	}
	part[field] = v
	hideTokens(part)
	return true
}

// hideTokens empties the logprobs beside a masked text, which name the tokens of the original.
func hideTokens(m map[string]any) {
	if len(asList(m["logprobs"])) > 0 {
		m["logprobs"] = []any{}
	}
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

// plain is m as json.Unmarshal reads it.
func plain(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.NewDecoder(bytes.NewReader(b)).Decode(&out)
	return out
}
