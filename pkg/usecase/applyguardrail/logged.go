package applyguardrail

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/blockedtext"
	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// maskedText stands in the log for what a guardrail masked in a way that cannot be put back.
const maskedText = "[REDACTED]"

// checkLogged has the logging_only guardrails check what ev, the log of a call that answered body, holds, as they
// check the calls of a model: only the log tells what they found, and what they mask or block is not in it.
// LiteLLM asks them about the JSON of the logged request and of the answer, and changes nothing. Their cost is not
// the call's.
func (s *Applier) checkLogged(ctx context.Context, ev *callback.LogEvent, body any) {
	if len(s.loggingOnly) == 0 {
		return
	}
	req := *ev.Request
	messages, answer := req.Body["messages"], any(map[string]any{"response": body})
	// a guardrail that masks them may quote them as they were
	said := append(texts(messages), texts(answer)...)
	// what is found counts even if the rest fails
	defer func() {
		req.Body = maps.Clone(req.Body)
		req.Body["messages"] = messages
		if req.Block = hook.LoggedBlock(req.LogRefusals); req.Block != nil {
			req.Block.Texts = slices.Concat(req.Block.Texts, said, texts(messages), texts(answer))
		}
		req.LogRefusals = nil
		ev.Request, ev.Response = &req, answer
		ev.Payload.Messages, ev.Payload.Response = callback.LoggedMessages(&req), answer
	}()
	scan := func(g guardrail.Guardrail) {
		logged := req
		logged.GuardrailInformation, logged.Masked = nil, nil
		defer func() {
			for i := len(req.LogRefusals); i < len(logged.LogRefusals); i++ {
				// the guardrail was asked about JSON; the log is searched for the texts in it
				b := &logged.LogRefusals[i]
				if b.Answer {
					b.Texts = texts(answer)
				} else {
					b.Texts = texts(messages)
				}
			}
			ev.Payload.GuardrailInfo = append(slices.Clip(ev.Payload.GuardrailInfo), logged.GuardrailInformation...)
			req.Masked = append(slices.Clip(req.Masked), logged.Masked...)
			refused := logged.LogRefusals[len(req.LogRefusals):]
			req.LogRefusals = logged.LogRefusals
			stored := req
			stored.Body = map[string]any{"messages": messages}
			blockedtext.Keep(s.blocked, &stored, ev.StartTime, refused...)
		}()
		check := func(text string, inputType guardrail.InputType, key string, v *any) bool {
			out, err := guardrail.Apply(ctx, g, guardrail.Inputs{Texts: []string{text}}, &logged, inputType, guardrail.LoggingOnly)
			if err != nil {
				return false
			}
			if !slices.Equal(out.Texts, []string{text}) {
				*v = rewritten(out.Texts, key)
			}
			return true
		}
		base := g.Base()
		passed := base.LoggingOnlyScope == "output" || check(requestText(messages, req.CallID), guardrail.InputRequest, "messages", &messages)
		if base.LoggingOnlyScope != "input" && (passed || base.LoggingOnlyContinue) {
			check(pyJSON(answer), guardrail.InputResponse, "", &answer)
		}
		guardrail.Price(logged.GuardrailInformation, s.prices)
	}
	for _, g := range s.loggingOnly {
		scan(g)
	}
}

// texts are the texts in v, a decoded JSON value, but for the role, the types and the images of a message.
func texts(v any) []string {
	var out []string
	switch v := v.(type) {
	case string:
		if v != "" {
			out = []string{v}
		}
	case []any:
		for _, item := range v {
			out = append(out, texts(item)...)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if k != "role" && k != "type" && k != "image_url" {
				out = append(out, texts(v[k])...)
			}
		}
	case json.RawMessage:
		out = []string{string(v)}
	}
	return out
}

// rewritten is what a guardrail made of a JSON text: its value under key, or all of it.
func rewritten(texts []string, key string) any {
	var v any
	if len(texts) == 1 && json.Unmarshal([]byte(texts[0]), &v) == nil {
		m, ok := v.(map[string]any)
		switch {
		case ok && key == "":
			return m
		case ok && m[key] != nil:
			return m[key]
		}
	}
	if key == "" {
		return map[string]any{"response": maskedText}
	}
	return []any{map[string]any{"role": "user", "content": maskedText}}
}

// requestText is the logged request as LiteLLM's pass-through handler has it checked.
func requestText(messages any, callID string) string {
	var list []string
	for _, m := range asList(messages) {
		list = append(list, messageText(m))
	}
	text := "[" + strings.Join(list, ", ") + "]"
	return `{"model": null, "messages": ` + text + `, "input": ` + text + `, "tools": null, "litellm_call_id": ` + pyJSON(callID) + `}`
}

func asList(v any) []any {
	list, _ := v.([]any)
	return list
}

// messageText is the JSON of a message, its role and content first, as clients write it.
func messageText(m any) string {
	message, ok := m.(map[string]any)
	if !ok {
		return pyJSON(m)
	}
	keys := slices.Sorted(maps.Keys(message))
	slices.SortStableFunc(keys, func(a, b string) int { return order(a) - order(b) })
	fields := make([]string, len(keys))
	for i, k := range keys {
		fields[i] = pyJSON(k) + ": " + pyJSON(message[k])
	}
	return "{" + strings.Join(fields, ", ") + "}"
}

func order(key string) int {
	switch key {
	case "role":
		return 0
	case "content":
		return 1
	}
	return 2
}

// pyJSON is json.dumps(v), but for the characters LiteLLM escapes: a guardrail cannot read those.
func pyJSON(v any) string {
	var b strings.Builder
	pytext.EncodeJSON(&b, v, ", ", ": ", false)
	return b.String()
}
