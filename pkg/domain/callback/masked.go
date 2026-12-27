package callback

import (
	"maps"
	"net/http"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/mask"
)

// withoutMasked is ev as the callbacks get it when a guardrail masked something of the call: without what it
// masked (hook.Request.Masked), wherever the call repeats it. The guardrail's own rewrite reaches the texts it
// checked; a provider may quote the request a during_call guardrail masked meanwhile, an answer may repeat a name
// in what no guardrail reads (its reasoning, a tool's arguments, a citation), and a client in what it says of
// itself (its user, metadata, tags, headers).
func withoutMasked(ev *LogEvent) *LogEvent {
	m := mask.New(ev.Request.Masked)
	if m == nil {
		return ev
	}
	out := *ev
	req := *ev.Request
	req.Body = m.Map(req.Body)
	if req.Metadata != nil {
		req.Metadata, _ = m.Free(req.Metadata).(map[string]any)
	}
	req.Headers, req.Host = maskedHeader(m, req.Headers), m.Text(req.Host)
	req.TraceID, req.Auth.EndUserID = m.Text(req.TraceID), m.Text(req.Auth.EndUserID)
	req.AppliedGuardrails = maskedAll(m.ID, req.AppliedGuardrails)
	req.GuardrailInformation = maskedRuns(m, req.GuardrailInformation)
	req.RoutingDecision = m.Map(req.RoutingDecision)
	answerMasked := req.AnswerMasked
	req.Masked = nil
	out.Request = &req
	out.Response = maskedAnswer(m, ev.Response, answerMasked)
	out.Err = m.Err(ev.Err)
	if ev.Payload == nil {
		return &out
	}
	p := *ev.Payload
	p.TraceID, p.SessionID = m.Text(p.TraceID), m.Text(p.SessionID)
	p.EndUser, p.UserAgent = OptionalString(m.Text(string(p.EndUser))), OptionalString(m.Text(string(p.UserAgent)))
	p.RequestTags = maskedAll(m.Text, p.RequestTags)
	p.Messages, p.Response = m.Value(p.Messages), maskedAnswer(m, p.Response, answerMasked)
	p.ModelParameters = m.Map(p.ModelParameters)
	p.GuardrailInfo = maskedRuns(m, p.GuardrailInfo)
	meta := &p.Metadata
	meta.KeyEndUserID, meta.UserAgent = OptionalString(m.Text(string(meta.KeyEndUserID))), OptionalString(m.Text(string(meta.UserAgent)))
	meta.AppliedGuardrails = maskedAll(m.ID, meta.AppliedGuardrails)
	meta.RoutingDecision = m.Map(meta.RoutingDecision)
	if meta.RequesterMetadata != nil {
		meta.RequesterMetadata, _ = m.Free(meta.RequesterMetadata).(map[string]any)
	}
	if meta.RequesterCustomHeaders != nil {
		headers := make(map[string]string, len(meta.RequesterCustomHeaders))
		for _, name := range slices.Sorted(maps.Keys(meta.RequesterCustomHeaders)) {
			masked := m.ID(name)
			if masked != name {
				masked = mask.Unused(masked, meta.RequesterCustomHeaders, headers)
			}
			headers[masked] = m.Text(meta.RequesterCustomHeaders[name])
		}
		meta.RequesterCustomHeaders = headers
	}
	if p.ErrorStr != nil {
		p.ErrorStr = new(m.Text(*p.ErrorStr))
	}
	if p.ErrorInformation != nil {
		info := *p.ErrorInformation
		info.ErrorMessage = m.Text(info.ErrorMessage)
		info.NormalizedError = OptionalString(m.Text(string(info.NormalizedError)))
		p.ErrorInformation = &info
	}
	out.Payload = &p
	return &out
}

// maskedAnswer is the answer v without what m masks. The log probabilities of a masked one spell it token by
// token, so they are left out.
func maskedAnswer(m *mask.Mask, v any, answerMasked bool) any {
	v = m.Value(v)
	if answerMasked {
		mask.DropLogprobs(v)
	}
	return v
}

func maskedRuns(m *mask.Mask, infos []hook.GuardrailInformation) []hook.GuardrailInformation {
	out := slices.Clone(infos)
	for i := range out {
		out[i].GuardrailResponse = m.Finding(out[i].GuardrailResponse)
	}
	return out
}

func maskedAll(masked func(string) string, list []string) []string {
	out := slices.Clone(list)
	for i := range out {
		out[i] = masked(out[i])
	}
	return out
}

func maskedHeader(m *mask.Mask, h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for name, values := range h {
		name = m.ID(name)
		out[name] = append(out[name], maskedAll(m.Text, values)...)
	}
	return out
}
