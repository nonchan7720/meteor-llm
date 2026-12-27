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
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/apiformat"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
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
//     names too, and the values of the others that are not of their form.
//   - what an operator tells a client by is Blocked if it repeats a text of the call: the host, a tag, an end user, a
//     user agent. The ids the client gave are replaced already (see renamed).
//   - which guardrail refused the call and why is kept. The error of an attempt before it is not, but
//     for its class and code, as a provider's may quote the request.
//   - of the guardrails that were applied, those that the config does not have are left out: a request can
//     name any.
//   - the key of the response cache, a hash of the request, is left out.
func withoutBlocked(ev *LogEvent) *LogEvent {
	out := *ev
	req := *ev.Request
	block := *req.Block
	w := newWriting(ev)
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
	p.CostBreakdown = withTier(p.CostBreakdown, func(string) string { return Blocked })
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

// Guarded is whether a guardrail refused or masked something of the call.
func Guarded(req *hook.Request) bool {
	return req.Block != nil || len(req.Masked) > 0 || req.AnswerMasked || req.SentUnmasked
}

// CallID is the id of the call req for its log and for what else is kept of it: its own, or, once a guardrail refused
// or masked something of the call, its SafeCallID.
func CallID(req *hook.Request) string {
	if !Guarded(req) {
		return req.CallID
	}
	return SafeCallID(req)
}

// SafeCallID is an id of the call req that holds nothing written in it, whatever a guardrail may still find: its own if
// that is a uuid, as a client can choose another and write a text in it, encoded or in parts. In its place is one of
// the proxy's, the same for all that is kept of the call, which says nothing of the one it is for.
func SafeCallID(req *hook.Request) string { return writtenOf(req).call(req) }

// SessionID is the session or trace id that a client gave the call req, as its log and what else is kept of it say it:
// id itself, or, once a guardrail refused or masked something of the call, its SafeSessionID.
func SessionID(req *hook.Request, id string) string {
	if !Guarded(req) {
		return id
	}
	return SafeSessionID(req, id)
}

// SafeSessionID is SafeCallID for a session or trace id that a client gave the call req: what is in its place is the
// same for every call the client gave it, so that they can still be told to belong together.
func SafeSessionID(req *hook.Request, id string) string { return writtenOf(req).session(id) }

// written is what a call says, to tell the ids that say it too.
type written struct {
	texts  map[string]bool
	masked *mask.Mask
}

func writtenOf(req *hook.Request) written {
	w := written{texts: map[string]bool{}, masked: mask.New(req.Masked)}
	for _, text := range textsOf(req) {
		if text = strings.TrimSpace(text); long(text) {
			w.texts[strings.ToLower(text)] = true
		}
	}
	return w
}

// in is whether the id, a short one, is a text of the call, or has one in it.
func (w written) in(id string) bool {
	if w.masked != nil && w.masked.Text(id) != id {
		return true
	}
	lower := strings.ToLower(id)
	for start := range lower {
		for end := start + minRepeated; end <= len(lower); end++ {
			if w.texts[lower[start:end]] {
				return true
			}
		}
	}
	return false
}

func (w written) call(req *hook.Request) string {
	if w.safe(req.CallID) {
		return req.CallID
	}
	return replacement(fmt.Sprintf("%d %s", req.StartTime.UnixNano(), req.CallID))
}

func (w written) session(id string) string {
	if w.safe(id) {
		return id
	}
	return replacement("session " + id)
}

// safe is whether id can be kept: there is none, or it is a uuid and no text of the call.
func (w written) safe(id string) bool { return id == "" || uuid.MatchString(id) && !w.in(id) }

// replacement is a uuid that stands for s: only who has the idKey can tell that it does.
func replacement(s string) string {
	h := hmac.New(sha256.New, *idKey.Load())
	_, _ = h.Write([]byte(s))
	b := h.Sum(nil)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// idKey is the secret of the ids that replace a client's: without it nobody can try which id one of them is for. It is
// one of this process until SetIDKey is given another.
var idKey = func() *atomic.Pointer[[]byte] {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	var p atomic.Pointer[[]byte]
	p.Store(&key)
	return &p
}()

// IDPurpose is what the key of SetIDKey is derived for, from a secret that has other uses too.
const IDPurpose = "meteor-llm/client-ids/v1"

// SetIDKey sets the secret of the ids that replace a client's, for the processes that share it to give a session the
// same id. It is for the start of a program.
func SetIDKey(key []byte) {
	key = slices.Clone(key)
	idKey.Store(&key)
}

// callIDHeader is the header a client names its call in.
const callIDHeader = "x-litellm-call-id"

// idName finds the names of the headers and the metadata that hold an id a client chose.
var idName = regexp.MustCompile(`(?i)(session|trace|thread|conversation|request|correlation|call)[-_]?id$|^trace(parent|state)$`)

// idForms are the forms of the ids of a header that has its own.
var idForms = map[string]*regexp.Regexp{
	"traceparent":     regexp.MustCompile(`^[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$`),
	"x-amzn-trace-id": regexp.MustCompile(`^Root=1-[0-9a-f]{8}-[0-9a-f]{24}(;Parent=[0-9a-f]{16})?(;Sampled=[01])?$`),
}

// renaming is what the log of a guarded call says in place of the ids that the client gave it.
type renaming struct {
	written
	// callID is the id the client gave the call, renamed what the log says
	callID, renamed string
	// given are the ids that are replaced, the longest first
	given []string
}

// maxGiven is how many ids of a call are looked for in its tags and what else is made of them: a request can name any
// number.
const maxGiven = 100

func newRenaming(req *hook.Request) renaming {
	r := renaming{written: writtenOf(req), callID: req.CallID, renamed: req.CallID}
	if Guarded(req) {
		r.renamed = r.call(req)
	}
	given := map[string]bool{req.CallID: r.renamed != req.CallID, req.TraceID: true}
	for name, values := range req.Headers {
		for _, v := range values {
			given[v] = given[v] || idName.MatchString(name) && r.header(name, v) != v
		}
	}
	for _, m := range append(slices.Collect(maps.Values(clientFields(req.Body))), req.Metadata) {
		for name, v := range m {
			if id, ok := v.(string); ok && idName.MatchString(name) {
				given[id] = true
			}
		}
	}
	for id, is := range given {
		if is && r.id(id) != id {
			r.given = append(r.given, id)
		}
	}
	slices.SortFunc(r.given, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	r.given = r.given[:min(len(r.given), maxGiven)]
	return r
}

// id is the id s of the call, or of its session or trace.
func (r renaming) id(s string) string {
	if s == r.callID {
		return r.renamed
	}
	return r.session(s)
}

// text is s without the ids that are replaced, a tag that is made of one.
func (r renaming) text(s string) string {
	// each id is found before any is replaced, as one may be a word of another's replacement
	mark := func(i int) string { return string(rune(0xF0000 + i)) }
	for i, id := range r.given {
		if long(id) {
			s = strings.ReplaceAll(s, id, mark(i))
		} else {
			s = strings.ReplaceAll(replaceWord(strings.ReplaceAll(s, taken, ""), id), taken, mark(i))
		}
	}
	for i, id := range r.given {
		s = strings.ReplaceAll(s, mark(i), r.id(id))
	}
	return s
}

// header is the value v of the header name.
func (r renaming) header(name, v string) string {
	name = strings.ToLower(name)
	switch form := idForms[name]; {
	case v == redactedValue || form != nil && form.MatchString(v) && !r.in(v):
		return v
	case name == callIDHeader && !uuid.MatchString(v):
		// what no call can be named: the client's log does not say it either
		return r.renamed
	case idName.MatchString(name):
		return r.id(v)
	}
	return r.text(v)
}

// fields is the object m, whose fields are the client's or headers, with the ids in it replaced.
func (r renaming) fields(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for name, v := range m {
		out[name] = r.field(name, v)
	}
	return out
}

func (r renaming) field(name string, v any) any {
	switch n := v.(type) {
	case string:
		return r.header(name, n)
	case json.Number:
		if idName.MatchString(name) {
			return r.id(n.String())
		}
	case map[string]any:
		return r.fields(n)
	case []any:
		out := make([]any, len(n))
		for i, item := range n {
			out[i] = r.field(name, item)
		}
		return out
	}
	return v
}

// clientFields is what the client says of the call in the body m: its metadata, and, under no name, the ids beside it.
func clientFields(m map[string]any) map[string]map[string]any {
	ids := map[string]any{}
	out := map[string]map[string]any{"": ids}
	for name, v := range m {
		of, ok := v.(map[string]any)
		switch {
		case ok && (name == "metadata" || name == "litellm_metadata"):
			out[name] = of
		case idName.MatchString(name):
			ids[name] = v
		}
	}
	return out
}

// body is m, a body or its parameters, with the ids in its metadata and beside it replaced.
func (r renaming) body(m map[string]any) map[string]any {
	out := maps.Clone(m)
	for name, of := range clientFields(m) {
		if name == "" {
			maps.Copy(out, r.fields(of))
		} else {
			out[name] = r.fields(of)
		}
	}
	return out
}

// answer is the answer v, which may repeat the metadata of its request.
func (r renaming) answer(v any) any {
	resp, ok := v.(map[string]any)
	if metadata, has := resp["metadata"].(map[string]any); ok && has {
		resp = maps.Clone(resp)
		resp["metadata"] = r.fields(metadata)
		return resp
	}
	return v
}

// renamed is ev, the log of a guarded call, without the ids that a client chose for the call, its session or its trace
// and that are no uuid: it could write a text in them, encoded or in parts.
func renamed(ev *LogEvent) *LogEvent {
	r := newRenaming(ev.Request)
	out := *ev
	req := *ev.Request
	req.CallID, req.TraceID = r.renamed, r.id(req.TraceID)
	req.Headers = maps.Clone(req.Headers)
	for name, values := range req.Headers {
		values = slices.Clone(values)
		for i, v := range values {
			values[i] = r.header(name, v)
		}
		req.Headers[name] = values
	}
	req.Body, req.Metadata, req.Auth.EndUserID = r.body(req.Body), r.fields(req.Metadata), r.text(req.Auth.EndUserID)
	out.Request, out.Response = &req, r.answer(ev.Response)
	if ev.Payload == nil {
		return &out
	}
	p := *ev.Payload
	p.ID, p.LiteLLMCallID, p.TraceID, p.SessionID = r.id(p.ID), OptionalString(r.id(string(p.LiteLLMCallID))), r.id(p.TraceID), r.id(p.SessionID)
	p.EndUser, p.UserAgent = OptionalString(r.text(string(p.EndUser))), OptionalString(r.text(string(p.UserAgent)))
	p.RequestTags = maskedAll(r.text, p.RequestTags)
	p.ModelParameters, p.Response = r.body(p.ModelParameters), r.answer(p.Response)
	p.Metadata.KeyEndUserID, p.Metadata.UserAgent = OptionalString(r.text(string(p.Metadata.KeyEndUserID))), p.UserAgent
	p.Metadata.RequesterMetadata = r.fields(p.Metadata.RequesterMetadata)
	p.Metadata.RequesterCustomHeaders = maps.Clone(p.Metadata.RequesterCustomHeaders)
	for name, v := range p.Metadata.RequesterCustomHeaders {
		p.Metadata.RequesterCustomHeaders[name] = r.header(name, v)
	}
	p.CostBreakdown = withTier(p.CostBreakdown, r.masked.Text)
	out.Payload = &p
	return &out
}

// withTier is b with what logged makes of its service tier, when that is the client's own word.
func withTier(b *cost.Breakdown, logged func(string) string) *cost.Breakdown {
	if b == nil || b.ServiceTier == nil || cost.KnownTier(*b.ServiceTier) {
		return b
	}
	out := *b
	out.ServiceTier = new(logged(*b.ServiceTier))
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
	max_tool_calls n parallel_tool_calls presence_penalty store stream temperature top_k top_logprobs top_p`)

// textParameters are the parameters that may hold what the client wrote, whose names a log may say. Any
// other is the client's own word, and left out.
var textParameters = nameSet(`
	audio container context_management conversation function_call functions include instructions logit_bias
	mcp_servers modalities output_config output_format prediction previous_response_id prompt prompt_cache_key
	reasoning reasoning_effort response_format safety_identifier seed service_tier stop stop_sequences stream_options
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

// isSetting is whether v is a flag, or a number as short as settings are: a longer one can spell a text.
func isSetting(v any) bool {
	switch v.(type) {
	case nil, bool:
		return true
	case json.Number, float64, int, int64:
		return len(fmt.Sprint(v)) <= maxSetting
	}
	return false
}

const maxSetting = 8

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
	// long are those that are looked for inside other words too, the longest first, short those that are not
	long  []string
	short map[string]bool
	// folded are the texts, but for their case, that a name of the log may be
	folded map[string]bool
	// codes are the words with a digit in the texts, in lower case, a line each
	codes string
	// written finds the texts of an ordinary length however they are written: in another case, with other spaces,
	// escaped
	written *mask.Mask
	// masked finds what a guardrail masked of the call, of which a text may be a part
	masked *mask.Mask
	// size is how many characters written has, and left what the search may still cost (see spend)
	size int
	left *int
}

// maxSearch is what the search for the texts of a call in its log may cost, in about the bytes that are compared: a
// client chooses how many texts there are, and may choose how much there is to search. It is much more than the log of
// a long conversation takes.
const maxSearch = 1 << 28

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

// answerTexts are the texts of ev's answer, which a guardrail may quote though another refused the call. A
// guardrail's reply in its place is none.
func answerTexts(ev *LogEvent) []string {
	if ev.Reply {
		return nil
	}
	var out []string
	answers := []any{ev.Response}
	if ev.Payload != nil {
		answers = append(answers, ev.Payload.Response)
	}
	for _, answer := range answers {
		if resp, ok := answer.(map[string]any); ok {
			for _, name := range answered {
				out = appendTexts(out, resp[name], true)
			}
			continue
		}
		out = appendTexts(out, answer, true)
	}
	return out
}

// answered are the fields of an answer that hold what the model wrote.
var answered = []string{"choices", "content", "output", "output_text", "response"}

// appendTexts appends the texts in v to out: every string, but, where the API names the fields, for the labels among
// them and the log probabilities, which spell the text token by token.
func appendTexts(out []string, v any, named bool) []string {
	switch n := v.(type) {
	case nil, bool, float64, int, int64, json.Number:
	case string:
		out = append(out, n)
	case []any:
		for _, child := range n {
			out = appendTexts(out, child, named)
		}
	case map[string]any:
		for name, child := range n {
			switch s, ok := child.(string); {
			case named && (name == "logprobs" || ok && labels[name]):
			case named && name == "arguments" && ok:
				// a tool's arguments, as JSON
				var arguments any
				if out = append(out, s); json.Unmarshal([]byte(s), &arguments) == nil {
					out = appendTexts(out, arguments, false)
				}
			default:
				out = appendTexts(out, child, named && name != "input")
			}
		}
	default:
		// another type: as JSON shows it
		var plain any
		if b, err := json.Marshal(v); err == nil && json.Unmarshal(b, &plain) == nil {
			out = appendTexts(out, plain, named)
		}
	}
	return out
}

func newWriting(ev *LogEvent) writing {
	w := writing{short: map[string]bool{}, folded: map[string]bool{}, left: new(maxSearch)}
	seen, codes := map[string]bool{}, map[string]bool{}
	var written []string
	for _, text := range slices.Concat(textsOf(ev.Request), answerTexts(ev)) {
		if text = strings.TrimSpace(text); text == "" || seen[text] {
			continue
		}
		seen[text] = true
		if len(text) <= maxSearched {
			w.folded[folded(text)] = true
		}
		for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return kindOf(r) == otherRune }) {
			if isCode(word) {
				codes[strings.ToLower(word)] = true
			}
		}
		if !long(text) {
			w.short[text] = true
			continue
		}
		w.long = append(w.long, text)
		if size := utf8.RuneCountInString(text); size <= maxWritten {
			written, w.size = append(written, text), w.size+size
		}
	}
	slices.SortStableFunc(w.long, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	w.codes = strings.Join(slices.Collect(maps.Keys(codes)), "\n")
	w.written, w.masked = mask.New(written), mask.New(ev.Request.Masked)
	return w
}

// folded is s but for the case of its letters: that of two texts is one when strings.EqualFold says they are equal.
func folded(s string) string {
	return strings.Map(func(r rune) rune {
		least := r
		if r >= utf8.RuneSelf {
			for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
				least = min(least, f)
			}
		}
		if 'A' <= least && least <= 'Z' {
			least += 'a' - 'A'
		}
		return least
	}, s)
}

// spend is whether the search may go on for what costs n more. What is not searched must not be logged.
func (w writing) spend(n int) bool {
	*w.left = max(*w.left-n, 0)
	return *w.left > 0
}

// inside are the long texts that may be in s.
func (w writing) inside(s string) []string {
	first, _ := slices.BinarySearchFunc(w.long, len(s), func(text string, size int) int { return cmp.Compare(size, len(text)) })
	return w.long[first:]
}

// searchable is whether s can be searched for all the texts: it is no longer than what is, and the search has not
// cost too much.
func (w writing) searchable(s string) bool {
	return w.spend(len(w.inside(s))*(len(s)+16) + min(len(s), maxSearched)*(w.size/16+16))
}

// withheld is s, or Blocked when it is one of the texts or holds one. A name that a text mentions is no copy
// of it.
func (w writing) withheld(s string) string {
	if len(s) > maxSearched || !w.searchable(s) || w.written.ID(s) != s || w.folded[folded(strings.TrimSpace(s))] {
		return Blocked
	}
	for _, text := range w.inside(s) {
		if strings.Contains(s, text) {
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
	if !w.searchable(s) {
		return Blocked
	}
	s = strings.ReplaceAll(s, taken, "")
	for _, text := range w.inside(s) {
		s = strings.ReplaceAll(s, text, taken)
	}
	if len(s) <= maxSearched {
		s = w.written.ID(s)
	}
	// what is short is the last: it may be a part of the others
	return strings.ReplaceAll(w.withoutCodes(w.withoutShort(w.masked.Text(s))), taken, Blocked)
}

// withoutShort is s with taken in place of the short texts where they are words of their own.
func (w writing) withoutShort(s string) string {
	if len(w.short) == 0 {
		return s
	}
	var out strings.Builder
	// from is where the last of them starts that is not written yet, to where it ends, and done what is written
	from, to, done := 0, 0, 0
	for start := range s {
		end := start
		for range minRepeated - 1 {
			if end == len(s) {
				break
			}
			_, size := utf8.DecodeRuneInString(s[end:])
			end += size
			if end <= to || !w.short[s[start:end]] || !isWord(s, start, end) {
				continue
			}
			if start >= to {
				if to > done {
					out.WriteString(s[done:from] + taken)
					done = to
				}
				from = start
			}
			to = end
		}
	}
	if to > done {
		out.WriteString(s[done:from] + taken)
		done = to
	}
	return out.String() + s[done:]
}

func long(s string) bool { return utf8.RuneCountInString(s) >= minRepeated }

// isWord is whether s[start:end] is not part of a longer word. A character of a language without spaces, or a sign, is
// none: it says nothing, and is everywhere.
func isWord(s string, start, end int) bool {
	first, _ := utf8.DecodeRuneInString(s[start:end])
	last, size := utf8.DecodeLastRuneInString(s[start:end])
	if size == end-start && kindOf(first) == otherRune {
		return false
	}
	before, _ := utf8.DecodeLastRuneInString(s[:start])
	after, _ := utf8.DecodeRuneInString(s[end:])
	return (start == 0 || !joined(before, first)) && (end == len(s) || !joined(last, after))
}

// replaceWord is s with taken in place of word where it is not part of a longer one.
func replaceWord(s, word string) string {
	var out strings.Builder
	done := 0
	for at := 0; ; {
		i := strings.Index(s[at:], word)
		if i < 0 {
			break
		}
		start, end := at+i, at+i+len(word)
		if !isWord(s, start, end) {
			_, size := utf8.DecodeRuneInString(word)
			at = start + size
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

// isCode is whether word is one with a digit that is looked for in the texts.
func isCode(word string) bool {
	return strings.ContainsFunc(word, unicode.IsDigit) && utf8.RuneCountInString(word) >= minCode
}

// withoutCodes is s with taken in place of the words with a digit that are in the texts.
func (w writing) withoutCodes(s string) string {
	var out strings.Builder
	for len(s) > 0 {
		end := strings.IndexFunc(s, func(r rune) bool { return kindOf(r) == otherRune })
		if end < 0 {
			end = len(s)
		}
		word := s[:end]
		if isCode(word) && (!w.spend(len(w.codes)/4+len(word)) || strings.Contains(w.codes, strings.ToLower(word))) {
			word = taken
		}
		out.WriteString(word)
		_, size := utf8.DecodeRuneInString(s[end:])
		out.WriteString(s[end : end+size])
		s = s[end+size:]
	}
	return out.String()
}

// The headers that clients and proxies send by themselves, and those that say how the proxy is to handle the call: any
// other, its name too, may be what the client likes. Of these a log says the values that hold no text.
var (
	// plainHeaders are all of them.
	plainHeaders = nameSet(`
	accept accept-encoding accept-language anthropic-beta anthropic-dangerous-direct-browser-access anthropic-version
	conversation_id connection content-encoding content-length content-type forwarded host openai-organization openai-project
	sec-fetch-mode session-id session_id thread-id traceparent tracestate transfer-encoding user-agent via x-amzn-trace-id
	x-api-key x-app x-claude-code-session-id x-correlation-id x-forwarded-for x-forwarded-host x-forwarded-port
	x-forwarded-proto x-litellm-api-key x-litellm-call-id x-litellm-num-retries x-litellm-session-id
	x-litellm-stream-timeout x-litellm-tags x-litellm-timeout x-litellm-trace-id x-real-ip x-request-id x-session-id
	x-stainless-arch x-stainless-async x-stainless-custom-poll-interval x-stainless-helper x-stainless-helper-method
	x-stainless-lang x-stainless-os x-stainless-package-version x-stainless-poll-helper x-stainless-raw-response
	x-stainless-read-timeout x-stainless-retry-count x-stainless-runtime x-stainless-runtime-version
	x-stainless-stream-helper x-stainless-timeout`)
	// namingHeaders are those an operator tells the clients apart by, which only the client's own word can be in.
	namingHeaders = nameSet(`host user-agent x-forwarded-host x-litellm-tags`)
	// wordHeaders have values of headerWords.
	wordHeaders = nameSet(`
	accept accept-encoding anthropic-dangerous-direct-browser-access connection content-encoding content-type
	transfer-encoding x-forwarded-proto`)
	headerWords = nameSet(`
	* */* application/json br charset=utf-8 chunked close deflate gzip http https identity keep-alive text/event-stream
	text/plain true zstd`)
	// numberHeaders have a number or a date, addressHeaders the addresses of the client and of the proxies before.
	numberHeaders = nameSet(`
	anthropic-version content-length x-forwarded-port x-litellm-num-retries x-litellm-stream-timeout x-litellm-timeout
	x-stainless-read-timeout x-stainless-retry-count x-stainless-timeout`)
	headerNumber   = regexp.MustCompile(`^(\d{1,8}(\.\d{1,3})?|\d{4}-\d{2}-\d{2})$`)
	addressHeaders = nameSet(`x-forwarded-for x-real-ip`)
)

// headerValue is the value v of a header as a log holds it. The ids are replaced already (see renamed).
func (w writing) headerValue(name, v string) string {
	name = strings.ToLower(name)
	each := func(says func(string) bool) bool {
		for word := range strings.FieldsFuncSeq(v, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
			if !says(word) {
				return false
			}
		}
		return true
	}
	switch {
	case v == redactedValue:
		return v
	case idName.MatchString(name), namingHeaders[name],
		wordHeaders[name] && each(func(word string) bool { return headerWords[strings.ToLower(word)] }),
		numberHeaders[name] && headerNumber.MatchString(v),
		addressHeaders[name] && each(func(word string) bool { _, err := netip.ParseAddr(word); return err == nil }):
		return w.withheld(v)
	}
	return Blocked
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

// headerName is the name of a header as a log holds it: Blocked when it is not a known one.
func (writing) headerName(name string) string {
	if plainHeaders[strings.ToLower(name)] {
		return name
	}
	return Blocked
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
