package callback

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/mask"
)

// Blocked is what the logs of a call a guardrail refused say in place of what the client and the model
// wrote.
const Blocked = "[blocked by guardrail]"

// withoutBlocked is ev, the log of a call that a guardrail refused (see hook.Request.Block), as the
// callbacks get it: without anything the client or the model wrote. It decides alone what such a log
// holds, so it keeps what is known to be safe rather than drop what is known not to be:
//
//   - the messages and the answer are Blocked, whichever of them was refused: an answer repeats the
//     request it is of. The answer keeps its id, its model, why it ended and its usage; a guardrail's
//     reply in its place (ev.Reply) is kept, but for what it quotes of the call.
//   - the parameters keep their numbers and flags; those that may be text are Blocked.
//   - the client's own metadata is left out, and the headers no client or proxy sends by itself are Blocked, their
//     names too when they are made of a word of the call.
//     So is the host, a tag, a header, an end user, a session or a trace that repeats a text of the call.
//   - which guardrail refused the call and why is kept. The error of an attempt before it is not, but
//     for its class and code, as a provider's may quote the request.
//   - of the guardrails that were applied, those that the config does not have are left out: a request can
//     name any.
//   - the key of the response cache, a hash of the request, is left out.
func withoutBlocked(ev *LogEvent) *LogEvent {
	out := *ev
	req := *ev.Request
	block := *req.Block
	w := newWriting(&req)
	refusal := ev.Err != nil && block.Err != nil && errors.Is(ev.Err, block.Err)
	block.Texts, block.Err = nil, nil
	req.Block = &block
	req.Body = blockedBody(ev.Request.Body)
	req.Metadata = map[string]any{}
	req.Headers = w.header(req.Headers)
	req.Host = w.host(req.Host)
	req.AppliedGuardrails, req.UnknownGuardrails = applied(&req, req.AppliedGuardrails), nil
	req.TraceID = w.withheld(req.TraceID)
	req.Auth.EndUserID = w.withheld(req.Auth.EndUserID)
	req.GuardrailInformation = w.guardrails(req.GuardrailInformation)
	req.RoutingDecision = routing(req.RoutingDecision)
	out.Request = &req
	if ev.Err != nil {
		out.Err = w.err(ev.Err, refusal)
	}
	out.Response = w.answer(req.CallType, ev.Response, ev.Reply)
	if ev.Payload == nil {
		return &out
	}
	p := *ev.Payload
	if p.Messages != nil {
		p.Messages = blockedMessages()
	}
	p.Response = w.answer(req.CallType, p.Response, ev.Reply)
	p.ModelParameters = blockedParameters(p.ModelParameters)
	p.GuardrailInfo = w.guardrails(p.GuardrailInfo)
	p.CacheKey, p.HiddenParams.CacheKey = nil, nil
	p.TraceID, p.SessionID = w.withheld(p.TraceID), w.withheld(p.SessionID)
	p.EndUser = OptionalString(w.withheld(string(p.EndUser)))
	p.UserAgent = OptionalString(w.withheld(string(p.UserAgent)))
	p.RequestTags = slices.Clone(p.RequestTags)
	for i, tag := range p.RequestTags {
		p.RequestTags[i] = w.withheld(tag)
	}
	m := &p.Metadata
	m.AppliedGuardrails = applied(ev.Request, m.AppliedGuardrails)
	m.KeyEndUserID, m.UserAgent = p.EndUser, p.UserAgent
	m.RoutingDecision = routing(m.RoutingDecision)
	m.RequesterMetadata = w.requesterMetadata(req.CallType, m.RequesterMetadata)
	if m.RequesterCustomHeaders != nil {
		headers := make(map[string]string, len(m.RequesterCustomHeaders))
		for name, v := range m.RequesterCustomHeaders {
			headers[w.headerName(name)] = w.headerValue(name, v)
		}
		m.RequesterCustomHeaders = headers
	}
	if ev.Err != nil && p.ErrorStr != nil && p.ErrorInformation != nil {
		info := *p.ErrorInformation
		p.ErrorStr = new(Blocked)
		info.ErrorMessage = Blocked
		if refusal {
			_, _, info.ErrorMessage = errorCode(out.Err)
			p.ErrorStr = new(out.Err.Error())
		}
		p.ErrorInformation = &info
	}
	out.Payload = &p
	return &out
}

// Withhold has ev logged as a call that a guardrail refused, though none is known to: its log could not be checked.
func Withhold(ev *LogEvent) {
	if ev.Request == nil {
		ev.Request = &hook.Request{}
	}
	req := *ev.Request
	req.Refuse(hook.Block{Mode: string(guardrail.LoggingOnly)})
	ev.Request = &req
}

// uuid is the form of the ids the proxy makes.
var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// guarded is whether a guardrail refused or masked something of the call.
func guarded(req *hook.Request) bool {
	return req.Block != nil || len(req.Masked) > 0 || req.AnswerMasked || req.SentUnmasked
}

// CallID is the id of the call req for its log and for what else is kept of it: its own, or, once a guardrail refused
// or masked something of the call, its SafeCallID.
func CallID(req *hook.Request) string {
	if !guarded(req) {
		return req.CallID
	}
	return SafeCallID(req)
}

// SafeCallID is an id of the call req that holds nothing written in it, whatever a guardrail may still find: its own if
// that is a uuid, as a client can choose another and write a text in it, encoded or in parts. In its place is one of
// the proxy's, the same for all that is kept of the call, which says nothing of the one it is for.
func SafeCallID(req *hook.Request) string {
	id := req.CallID
	if id == "" || uuid.MatchString(id) && !repeats(id, req) {
		return id
	}
	h := hmac.New(sha256.New, idKey())
	_, _ = fmt.Fprintf(h, "%d %s", req.StartTime.UnixNano(), id)
	b := h.Sum(nil)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// repeats is whether the uuid id is a text of the call, or has one in it.
func repeats(id string, req *hook.Request) bool {
	if m := mask.New(req.Masked); m != nil && m.Text(id) != id {
		return true
	}
	return slices.ContainsFunc(textsOf(req), func(text string) bool {
		text = strings.TrimSpace(text)
		return len(text) <= len(id) && long(text) && strings.Contains(id, strings.ToLower(text))
	})
}

// idKey is a secret of this process: without it nobody can try which id one of CallID is for.
var idKey = sync.OnceValue(func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
})

// callIDHeader is the header a client names its call in.
const callIDHeader = "x-litellm-call-id"

// renamed is ev as the log of a call with the id id, also where the client's header says another that is no uuid. The
// trace of a call that is part of no other is its id.
func renamed(ev *LogEvent, id string) *LogEvent {
	out := *ev
	req := *ev.Request
	given := req.CallID
	of := func(s string) string {
		if s == given {
			return id
		}
		return s
	}
	header := func(v string) string {
		if v = of(v); v == redactedValue || uuid.MatchString(v) {
			return v
		}
		return id
	}
	req.CallID, req.TraceID = id, of(req.TraceID)
	req.Headers = maps.Clone(req.Headers)
	for name, values := range req.Headers {
		if strings.EqualFold(name, callIDHeader) {
			values = slices.Clone(values)
			for i, v := range values {
				values[i] = header(v)
			}
			req.Headers[name] = values
		}
	}
	out.Request = &req
	if ev.Payload == nil {
		return &out
	}
	p := *ev.Payload
	p.ID, p.LiteLLMCallID, p.TraceID = of(p.ID), OptionalString(of(string(p.LiteLLMCallID))), of(p.TraceID)
	p.Metadata.RequesterCustomHeaders = maps.Clone(p.Metadata.RequesterCustomHeaders)
	for name, v := range p.Metadata.RequesterCustomHeaders {
		if strings.EqualFold(name, callIDHeader) {
			p.Metadata.RequesterCustomHeaders[name] = header(v)
		}
	}
	if headers, ok := p.Metadata.RequesterMetadata["headers"].(map[string]any); ok {
		headers = maps.Clone(headers)
		for name, v := range headers {
			if s, ok := v.(string); ok && strings.EqualFold(name, callIDHeader) {
				headers[name] = header(s)
			}
		}
		p.Metadata.RequesterMetadata = maps.Clone(p.Metadata.RequesterMetadata)
		p.Metadata.RequesterMetadata["headers"] = headers
	}
	out.Payload = &p
	return &out
}

func blockedMessages() []any {
	return []any{map[string]any{"role": "user", "content": Blocked}}
}

// blockedBody is the body of a refused request for the callbacks that read it.
func blockedBody(body map[string]any) map[string]any {
	if body == nil {
		return nil
	}
	out := blockedParameters(body)
	for _, k := range []string{"messages", "input"} {
		if body[k] != nil {
			out[k] = blockedMessages()
		}
	}
	if body["system"] != nil {
		out["system"] = Blocked
	}
	return out
}

// settingParameters are the parameters whose numbers and flags say nothing of what the client wrote.
var settingParameters = nameSet(`
	background drop_params frequency_penalty logprobs max_completion_tokens max_output_tokens max_tokens
	max_tool_calls n parallel_tool_calls presence_penalty seed store stream temperature top_k top_logprobs top_p`)

// textParameters are the parameters that may hold what the client wrote, whose names a log may say. Any
// other is the client's own word, and left out.
var textParameters = nameSet(`
	audio container context_management conversation function_call functions include instructions logit_bias
	mcp_servers modalities output_config output_format prediction previous_response_id prompt prompt_cache_key
	reasoning reasoning_effort response_format safety_identifier service_tier stop stop_sequences stream_options
	text thinking tool_choice tools truncation user verbosity web_search_options`)

func nameSet(names string) map[string]bool {
	out := map[string]bool{}
	for name := range strings.FieldsSeq(names) {
		out[name] = true
	}
	return out
}

func blockedParameters(params map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range params {
		switch {
		case settingParameters[k] && isSetting(v):
			out[k] = v
		case settingParameters[k] || textParameters[k]:
			out[k] = Blocked
		}
	}
	if opts, ok := params["stream_options"].(map[string]any); ok && opts["include_usage"] == true {
		// the proxy sets it on every Chat Completions stream
		out["stream_options"] = map[string]any{"include_usage": true}
	}
	return out
}

// isSetting is whether v is a number or a flag.
func isSetting(v any) bool {
	switch v.(type) {
	case nil, bool, json.Number, float64, int, int64:
		return true
	}
	return false
}

// answerFields are the fields of an answer that say how it went, not what.
var answerFields = []string{
	"id", "object", "type", "role", "model", "created", "created_at", "completed_at", "status", "stop_reason",
	"service_tier", "system_fingerprint", "usage",
}

// answer is the answer v as a log holds it: a guardrail's reply without what it quotes of the texts, and
// blockedAnswer of the model's.
func (w writing) answer(callType hook.CallType, v any, reply bool) any {
	if reply {
		return w.finding(v, true)
	}
	return blockedAnswer(callType, v)
}

// blockedAnswer is the answer v as a log holds it: how it went, and Blocked as its text in the shape of its
// API. Nothing is made of an answer that is none.
func blockedAnswer(callType hook.CallType, v any) any {
	resp, ok := v.(map[string]any)
	if !ok {
		if v == nil {
			return nil
		}
		return Blocked
	}
	if len(resp) == 0 {
		return v
	}
	out := map[string]any{}
	for _, k := range answerFields {
		if field, ok := resp[k]; ok {
			out[k] = field
		}
	}
	switch callType {
	case hook.CallTypePassThrough:
		out["response"] = Blocked
	case hook.CallTypeResponses:
		out["output"] = []any{map[string]any{"type": "message", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": Blocked, "annotations": []any{}}}}}
	case hook.CallTypeCompletion:
		var reason any
		if choices, _ := resp["choices"].([]any); len(choices) > 0 {
			choice, _ := choices[0].(map[string]any)
			reason = choice["finish_reason"]
		}
		out["choices"] = []any{map[string]any{"index": 0, "finish_reason": reason,
			"message": map[string]any{"role": "assistant", "content": Blocked, "function_call": nil, "tool_calls": nil}}}
	default:
		out["content"] = []any{map[string]any{"type": "text", "text": Blocked}}
	}
	return out
}

// routingFields are the fields of an auto router's decision that say nothing of the request.
var routingFields = []string{
	"router_model_name", "router_type", "routed_model", "cause", "conversation_continuing", "tier", "tier_label", "score",
	"classifier_model", "classifier_cost", "classifier_confidence", "escalated",
}

func routing(decision map[string]any) map[string]any {
	if decision == nil {
		return nil
	}
	out := map[string]any{}
	for _, k := range routingFields {
		if v, ok := decision[k]; ok {
			out[k] = v
		}
	}
	return out
}

// writing are the texts of a refused call, to find them again where a log says something else.
type writing struct {
	// texts are the longest first, so that none is taken out in parts
	texts []string
	// said is all of them in lower case
	said string
	// written finds the texts of an ordinary length however they are written: in another case, with other spaces,
	// escaped
	written *mask.Mask
}

// maxWritten is how long a text is that is looked for as it may be written, and maxSearched, in bytes, what it is
// looked for in: the search takes the product of both.
const (
	maxWritten  = 256
	maxSearched = 4096
)

// minRepeated is how long a text is before it is looked for inside other words too, in characters: a shorter
// one is part of unrelated words, and looked for as a word of its own.
const minRepeated = 8

// textsOf are the texts of the call req: what a guardrail refused of it, and those of its request.
func textsOf(req *hook.Request) []string {
	callType := req.CallType
	if callType == hook.CallTypePassThrough {
		// a call of a guardrail alone, with the messages of a chat
		callType = hook.CallTypeCompletion
	}
	slots, _ := apiformat.RequestSlots(callType, req.Body)
	if req.Block == nil {
		return apiformat.Texts(slots)
	}
	return slices.Concat(req.Block.Texts, apiformat.Texts(slots))
}

func newWriting(req *hook.Request) writing {
	var w writing
	for _, text := range textsOf(req) {
		if text = strings.TrimSpace(text); text != "" && !slices.Contains(w.texts, text) {
			w.texts = append(w.texts, text)
		}
	}
	slices.SortStableFunc(w.texts, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	w.said = strings.ToLower(strings.Join(w.texts, "\n"))
	w.written = mask.New(slices.DeleteFunc(slices.Clone(w.texts), func(text string) bool {
		return !long(text) || utf8.RuneCountInString(text) > maxWritten
	}))
	return w
}

// withheld is s, or Blocked when it is one of the texts or holds one. A name that a text mentions is no copy
// of it.
func (w writing) withheld(s string) string {
	if len(s) > maxSearched || w.written.ID(s) != s {
		return Blocked
	}
	trimmed := strings.TrimSpace(s)
	for _, text := range w.texts {
		if strings.EqualFold(trimmed, text) || long(text) && strings.Contains(s, text) {
			return Blocked
		}
	}
	return s
}

// taken stands for Blocked while other texts are still looked for, so that none is found in Blocked itself.
const taken = "\x00"

// without is s with Blocked in place of what it quotes of the texts: a whole text, or a word with a digit in
// it, as a number, a password or an account is, out of a longer one.
func (w writing) without(s string) string {
	s = strings.ReplaceAll(s, taken, "")
	for _, text := range w.texts {
		if long(text) {
			s = strings.ReplaceAll(s, text, taken)
		} else {
			s = replaceWord(s, text)
		}
	}
	if len(s) <= maxSearched {
		s = w.written.ID(s)
	}
	return strings.ReplaceAll(w.withoutCodes(s), taken, Blocked)
}

func long(s string) bool { return utf8.RuneCountInString(s) >= minRepeated }

// replaceWord is s with taken in place of word where it is not part of a longer one.
func replaceWord(s, word string) string {
	var out strings.Builder
	first, _ := utf8.DecodeRuneInString(word)
	last, size := utf8.DecodeLastRuneInString(word)
	if size == len(word) && kindOf(first) == otherRune {
		// a character of a language without spaces, or a sign: it says nothing, and is everywhere
		return s
	}
	done := 0
	for at := 0; ; {
		i := strings.Index(s[at:], word)
		if i < 0 {
			break
		}
		start, end := at+i, at+i+len(word)
		before, _ := utf8.DecodeLastRuneInString(s[:start])
		after, _ := utf8.DecodeRuneInString(s[end:])
		if start > 0 && joined(before, first) || end < len(s) && joined(last, after) {
			at = start + utf8.RuneLen(first)
			continue
		}
		out.WriteString(s[done:start])
		out.WriteString(taken)
		at, done = end, end
	}
	out.WriteString(s[done:])
	return out.String()
}

type runeKind int

const (
	otherRune runeKind = iota
	letterRune
	digitRune
)

// kindOf is what r makes words of; the letters of the languages written without spaces make none.
func kindOf(r rune) runeKind {
	switch {
	case unicode.IsDigit(r):
		return digitRune
	case unicode.IsLetter(r) && !unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar):
		return letterRune
	}
	return otherRune
}

// joined is whether a and b, side by side, are of one word.
func joined(a, b rune) bool { return kindOf(a) != otherRune && kindOf(a) == kindOf(b) }

// minCode is how long a word with a digit is before it is looked for in the texts, in characters.
const minCode = 3

// withoutCodes is s with taken in place of the words with a digit that are in the texts.
func (w writing) withoutCodes(s string) string {
	var out strings.Builder
	for len(s) > 0 {
		end := strings.IndexFunc(s, func(r rune) bool { return kindOf(r) == otherRune })
		if end < 0 {
			end = len(s)
		}
		word := s[:end]
		if strings.ContainsFunc(word, unicode.IsDigit) && utf8.RuneCountInString(word) >= minCode &&
			strings.Contains(w.said, strings.ToLower(word)) {
			word = taken
		}
		out.WriteString(word)
		_, size := utf8.DecodeRuneInString(s[end:])
		out.WriteString(s[end : end+size])
		s = s[end+size:]
	}
	return out.String()
}

// plainHeaders are the headers that clients and proxies send by themselves, and those that say how the proxy
// is to handle the call. Any other may hold what the client likes.
var plainHeaders = nameSet(`
	accept accept-encoding accept-language anthropic-beta anthropic-dangerous-direct-browser-access anthropic-version
	connection content-encoding content-length content-type forwarded host openai-organization openai-project
	sec-fetch-mode traceparent transfer-encoding user-agent via x-amzn-trace-id x-api-key x-app
	x-claude-code-session-id x-forwarded-for x-forwarded-host x-forwarded-port x-forwarded-proto
	x-litellm-api-key x-litellm-call-id x-litellm-num-retries x-litellm-session-id x-litellm-stream-timeout
	x-litellm-tags x-litellm-timeout x-litellm-trace-id x-real-ip x-request-id`)

// headerValue is the value v of a header as a log holds it.
func (w writing) headerValue(name, v string) string {
	if name = strings.ToLower(name); v != redactedValue && !plainHeaders[name] && !strings.HasPrefix(name, "x-stainless-") {
		return Blocked
	}
	return w.withheld(v)
}

// host is the Host header h as a log holds it.
func (w writing) host(h string) string {
	if h == "" {
		return ""
	}
	return w.headerValue("host", h)
}

// applied is names without the guardrails that only the request req names.
func applied(req *hook.Request, names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(req.UnknownGuardrails, name) })
}

func (w writing) header(h http.Header) http.Header {
	out := http.Header{}
	for name, values := range h {
		logged := w.headerName(name)
		for _, v := range values {
			out[logged] = append(out[logged], w.headerValue(name, v))
		}
	}
	return out
}

// headerName is the name of a header as a log holds it: Blocked when the client made it of a word of its texts.
func (w writing) headerName(name string) string {
	lower := strings.ToLower(name)
	if plainHeaders[lower] || strings.HasPrefix(lower, "x-stainless-") {
		return name
	}
	for word := range strings.FieldsFuncSeq(lower, func(r rune) bool { return kindOf(r) == otherRune }) {
		if utf8.RuneCountInString(word) >= minCode && strings.Contains(w.said, word) {
			return Blocked
		}
	}
	return name
}

// requesterMetadata is what the proxy wrote of the requester metadata: the request's headers and the
// route. The rest is the client's.
func (w writing) requesterMetadata(callType hook.CallType, metadata map[string]any) map[string]any {
	if metadata == nil {
		return nil
	}
	out := map[string]any{}
	headers, _ := metadata["headers"].(map[string]any)
	if used, ok := metadata["used_client_oauth_token"].(bool); ok && headers != nil {
		// both are the proxy's own when it writes them (see chatRequesterMetadata)
		logged := map[string]any{}
		for name, v := range headers {
			if s, ok := v.(string); ok {
				logged[w.headerName(name)] = w.headerValue(name, s)
			}
		}
		out["headers"], out["used_client_oauth_token"] = logged, used
		if callType == hook.CallTypePassThrough {
			out["route"] = metadata["route"]
		}
	}
	return out
}

// guardrails are the runs infos without the texts that a guardrail answered with: a run that let the call go
// on may have answered with it, masked.
func (w writing) guardrails(infos []hook.GuardrailInformation) []hook.GuardrailInformation {
	out := slices.Clone(infos)
	for i := range out {
		out[i].GuardrailResponse = w.finding(out[i].GuardrailResponse, out[i].GuardrailStatus == hook.GuardrailIntervened)
	}
	return out
}

// labels are the fields of a guardrail's answer that hold its own names for what it found, and those of a
// reply that say what it is, not a quote: a text that says such a name must not take the reason out of the log.
var labels = nameSet(`
	action actionReason category confidence filterStrength finish_reason guardrailIdentifier guardrailVersion
	guardrail_mode guardrail_name id model name object policy role status stop_reason type`)

// quotes are the fields of a guardrail's findings that are a quote of what it checked or restate it, whole or in
// part: a match of a filter, and the statements of Bedrock's automated reasoning.
var quotes = nameSet(`
	logic match naturalLanguage regex untranslatedClaims untranslatedPremises`)

// redactedQuote is what guardrail.Redact left of one already.
const redactedQuote = "[REDACTED]"

// finding is v, what a guardrail answered, without the texts; its own words for a refusal are kept.
func (w writing) finding(v any, refusal bool) any {
	switch n := v.(type) {
	case nil, bool, float64, int, int64, json.Number:
		return v
	case string:
		return w.without(n)
	case map[string]any:
		out := make(map[string]any, len(n))
		for k, child := range n {
			if quotes[k] && child != nil && child != redactedQuote {
				out[k] = Blocked
				continue
			}
			if s, ok := child.(string); ok && k == "text" && !refusal && s != "" {
				out[k] = Blocked
				continue
			} else if ok && labels[k] {
				out[k] = s
				continue
			}
			out[k] = w.finding(child, refusal)
		}
		return out
	case []any:
		out := make([]any, len(n))
		for i, child := range n {
			out[i] = w.finding(child, refusal)
		}
		return out
	}
	// another type: as JSON shows it
	b, err := json.Marshal(v)
	if err != nil {
		return Blocked
	}
	var plain any
	if json.Unmarshal(b, &plain) != nil {
		return Blocked
	}
	return w.finding(plain, refusal)
}

// err is err without the texts: the words of a refusal but for the texts in them, and none of any other error.
func (w writing) err(err error, refusal bool) error {
	if he, ok := errors.AsType[*hook.HTTPError](err); ok {
		out := *he
		out.Detail = Blocked
		if refusal {
			out.Detail = w.finding(he.Detail, true)
		}
		return &out
	}
	if se, ok := errors.AsType[*hook.ServiceError](err); ok {
		out := hook.ServiceError{Service: se.Service, StatusCode: se.StatusCode, Class: se.Class, Code: se.ProviderCode(), Type: se.Type,
			Unreached: se.Unreached, Message: Blocked}
		if refusal {
			out.Message = w.without(se.Message)
		}
		return &out
	}
	if re, ok := errors.AsType[*hook.GuardrailRaisedError](err); ok && refusal {
		out := *re
		out.Message = w.without(re.Message)
		return &out
	}
	if refusal {
		return errors.New(w.without(err.Error()))
	}
	return errors.New(Blocked)
}
