package threads

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// masterKeyToken is the token of a master key's caller (LITELLM_PROXY_MASTER_KEY_ALIAS).
const masterKeyToken = "litellm_proxy_master_key"

// Caller is who a message belongs to: the key, or for a call without one the identity of its caller
// (_owner). endUser is the end user the request names.
func Caller(auth hook.UserAPIKeyAuth, endUser string) string {
	if auth.UserRole == hook.RoleProxyAdmin {
		return "key:" + masterKeyToken
	}
	if auth.APIKeyHash != "" {
		return "key:" + auth.APIKeyHash
	}
	identity := make([]any, 5) // user, team, end user, and an organization and an agent no caller has here
	for i, id := range []string{auth.UserID, auth.TeamID, endUser} {
		if id != "" {
			identity[i] = id
		}
	}
	return "identity:" + pytext.Dumps(identity)
}

// field is a body's field at its top level, then in its extra_body; nil where it is not sent.
func field(body map[string]any, name string) [2]any {
	extra, _ := body["extra_body"].(map[string]any)
	return [2]any{body[name], extra[name]}
}

// Recorded is whether the answer to a request is remembered as its caller's: it is part of a thread, or
// compared with another message (_records_owner).
func Recorded(body map[string]any) bool {
	threads, diagnostics := field(body, "thread"), field(body, "diagnostics")
	return slices.ContainsFunc(append(threads[:], diagnostics[:]...), func(v any) bool { return v != nil })
}

// Check refuses a request that continues a thread owner does not own (404), or that compares its answer
// with a message another owns (403), as LiteLLM's hook does before the call. A comparison with a message
// no one is known to own starts over instead: its previous_message_id is null in body from then on. beta
// is the anthropic-beta header the continued message was made with, which the call needs too.
func (o *Owners) Check(ctx context.Context, owner string, body map[string]any) (beta string, err error) {
	forgotten := map[string]bool{}
	for _, diagnostics := range field(body, "diagnostics") {
		id := comparedMessage(diagnostics)
		if id == "" {
			continue
		}
		b, known := o.binding(ctx, id)
		if known && b.Owner != owner {
			return "", notComparable()
		}
		if !known {
			forgotten[id] = true
		}
	}
	restartComparisons(body, forgotten)
	for _, thread := range field(body, "thread") {
		if !Continues(thread) {
			continue
		}
		id, set := thread.(map[string]any)["previous_message_id"].(string)
		if !set {
			continue
		}
		b, known := o.binding(ctx, id)
		if !known || b.Owner != owner {
			return "", notOwned()
		}
		if beta == "" {
			beta = b.AnthropicBeta
		}
	}
	return beta, nil
}

func comparedMessage(diagnostics any) string {
	fields, _ := diagnostics.(map[string]any)
	id, _ := fields["previous_message_id"].(string)
	return id
}

func restartComparisons(body map[string]any, forgotten map[string]bool) {
	if len(forgotten) == 0 {
		return
	}
	restart := func(in map[string]any) map[string]any {
		if !forgotten[comparedMessage(in["diagnostics"])] {
			return in
		}
		restarted := maps.Clone(in["diagnostics"].(map[string]any))
		restarted["previous_message_id"] = nil
		in["diagnostics"] = restarted
		return in
	}
	restart(body)
	if extra, ok := body["extra_body"].(map[string]any); ok {
		body["extra_body"] = restart(maps.Clone(extra))
	}
}

// Record remembers message, an answer of the Messages API, as made for owner with the anthropic-beta
// header beta, unless it is someone's already. Any other answer is no one's.
func (o *Owners) Record(ctx context.Context, owner, beta string, message map[string]any) {
	id, _ := message["id"].(string)
	if message["type"] != "message" || id == "" {
		return
	}
	o.claim(ctx, id, Binding{Owner: owner, AnthropicBeta: beta})
}

// StreamedMessage is the message a frame of the Messages API's event stream starts. settled is whether
// the frame says what the stream answers with, message or not: LiteLLM looks no further than the first
// event that is no ping.
func StreamedMessage(frame []byte) (message map[string]any, settled bool) {
	var data strings.Builder
	for line := range strings.Lines(string(frame)) {
		if payload, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
			data.WriteString(strings.TrimSpace(payload))
		}
	}
	var event map[string]any
	if json.Unmarshal([]byte(data.String()), &event) != nil || event == nil || event["type"] == "ping" {
		return nil, false
	}
	if event["type"] == "message_start" {
		message, _ = event["message"].(map[string]any)
	}
	return message, true
}

// WithBeta is extra_headers with beta among its anthropic-beta header's (_with_anthropic_beta): the
// headers LiteLLM sends a call that continues a thread with, in place of its deployment's own. merge
// unites the betas of two headers.
func WithBeta(extraHeaders any, beta string, merge func(...string) string) map[string]any {
	headers, _ := extraHeaders.(map[string]any)
	out := map[string]any{}
	var own string
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		if http.CanonicalHeaderKey(name) != "Anthropic-Beta" {
			out[name] = headers[name]
		} else if v, ok := headers[name].(string); ok && own == "" {
			own = v
		}
	}
	out["anthropic-beta"] = merge(own, beta)
	return out
}
