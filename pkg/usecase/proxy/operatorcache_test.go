package proxy_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

type gatewayReply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error)

func newCache() (*memStore, proxy.Option) {
	cache := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
	return cache, proxy.WithResponseCache(responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes,
		MaxMessages: responsecache.DefaultMaxMessages, TTL: time.Minute}, cache, 0)
}

// idIn is the id of the response the caller got, streamed or not.
func idIn(t *testing.T, body string) string {
	t.Helper()
	_, rest, _ := strings.Cut(body, `"id":"resp_`)
	id, _, ok := strings.Cut(rest, `"`)
	if !ok {
		t.Fatalf("no id in %s", body)
	}
	return "resp_" + id
}

// asStream is the reply of a whole answer, or of the stream of it.
func asStream(streamed bool, answer string) gatewayReply {
	if !streamed {
		return reply(200, "application/json", answer)
	}
	return reply(200, "text/event-stream", sseBody(`{"type":"response.completed","response":`+answer+`}`))
}

// A cached answer of a call that ran in the operator's container, a tier's or a fallback's, is served to its caller, but
// what goes on from it makes the container no one's.
func TestCachedAnswersOfTheOperators(t *testing.T) {
	t.Parallel()
	company := map[string]any{"tools": codeIn("cntr_company")}
	down := reply(500, "application/json", `{"error":{"message":"down"}}`)
	for name, tt := range map[string]struct {
		model string
		env   func(cached proxy.Option) *ownedEnv
		first []gatewayReply
	}{
		"tier": {"smart", func(cached proxy.Option) *ownedEnv {
			return operatedEnv(t, tiered(llm.ProviderOpenAI, company), nil, nil, cached)
		}, nil},
		"fallback": {"gpt", func(cached proxy.Option) *ownedEnv {
			return operatedEnv(t, threeGroups, []any{map[string]any{"gpt": []any{map[string]any{"model": "gpt-b", "tools": codeIn("cntr_company")}}}}, nil, cached)
		}, []gatewayReply{down}},
	} {
		for _, streamed := range []bool{false, true} {
			for says, answer := range map[string]string{"text": storedReply, "the container": ranIn("cntr_company", "resp_up")} {
				cache, cached := newCache()
				e := tt.env(cached)
				ask := `{"model":"` + tt.model + `","input":"hi","max_output_tokens":9}`
				if streamed {
					ask = strings.Replace(ask, "{", `{"stream":true,`, 1)
				}
				e.gw.reply = replies(append(tt.first, asStream(streamed, answer))...)
				if _, err := e.as(bobKey, ask); err != nil {
					t.Fatal(err)
				}
				cache.wait(t, 1)
				sent := e.sent()
				w, err := e.as(bobKey, ask)
				if err != nil || e.sent() != sent {
					t.Fatalf("%s, streamed %v, with %s: no hit: sent %d times, %v", name, streamed, says, e.sent()-sent, err)
				}
				e.gw.reply = reply(200, "application/json", ranIn("cntr_company", "resp_next"))
				other := map[string]string{"smart": "small", "gpt": "gpt"}[tt.model]
				if _, err := e.as(bobKey, `{"model":"`+other+`","input":"y","previous_response_id":"`+idIn(t, w.Body.String())+`","tools":[{"type":"code_interpreter","container":{"type":"auto"}}]}`); err != nil {
					t.Fatal(err)
				}
				if _, err := e.as(bobKey, `{"model":"`+other+`","input":"x","tools":[{"type":"code_interpreter","container":"cntr_company"}]}`); !isForbidden(err) {
					t.Errorf("%s, streamed %v, with %s: the container became the caller's: %v", name, streamed, says, err)
				}
			}
		}
	}
}

// What goes on from a cached answer is the caller's when the answer was: made for the same caller, from its own, and by
// a proxy that said so.
func TestCachedAnswersSayWhoseTheyAre(t *testing.T) {
	t.Parallel()
	one, two := hook.UserAPIKeyAuth{APIKeyHash: "k", UserID: "u1"}, hook.UserAPIKeyAuth{APIKeyHash: "k", UserID: "u2"}
	for name, tt := range map[string]struct {
		hits     hook.UserAPIKeyAuth
		unmarked bool
		refused  bool
	}{
		"the same caller":               {hits: one},
		"another user of the key":       {hits: two, refused: true},
		"an entry that does not say so": {hits: one, unmarked: true, refused: true},
	} {
		cache, cached := newCache()
		e := operatedEnv(t, threeGroups, nil, nil, cached)
		const ask = `{"model":"gpt","input":"hi"}`
		e.gw.reply = reply(200, "application/json", storedReply)
		if _, err := e.as(one, ask); err != nil {
			t.Fatal(err)
		}
		cache.wait(t, 1)
		if tt.unmarked {
			cache.mu.Lock()
			for k, v := range cache.m {
				var entry map[string]json.RawMessage
				if err := json.Unmarshal(v, &entry); err != nil {
					t.Fatal(err)
				}
				cache.m[k], _ = json.Marshal(map[string]any{"timestamp": entry["timestamp"], "response": entry["response"]})
			}
			cache.mu.Unlock()
		}
		w, err := e.as(tt.hits, ask)
		if err != nil || e.sent() != 1 {
			t.Fatalf("%s: sent %d times: %v", name, e.sent(), err)
		}
		e.gw.reply = reply(200, "application/json", ranIn("cntr_new", "resp_next"))
		if _, err := e.as(tt.hits, `{"model":"gpt","input":"y","previous_response_id":"`+idIn(t, w.Body.String())+`","tools":[{"type":"code_interpreter","container":{"type":"auto"}}]}`); err != nil {
			t.Fatal(err)
		}
		if _, err := e.as(tt.hits, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_new"}]}`); isForbidden(err) != tt.refused {
			t.Errorf("%s: names the container: %v", name, err)
		}
	}
}

// A fallback that was asked to go on with a cut stream and failed leaves nothing of what it named.
func TestNotesOfFailedContinuations(t *testing.T) {
	t.Parallel()
	cut := reply(200, "text/event-stream", sseBody(append(append(responsesStart, responsesText...), responsesServerError)...))
	run := func(container string) string {
		return `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"code_interpreter_call","id":"ci_` + container + `","status":"in_progress","container_id":"` + container + `"}}`
	}
	fails := reply(500, "application/json", `{"error":{"message":"down"}}`)
	serves := reply(200, "text/event-stream", sseBody(run("cntr_new"), `{"type":"response.output_text.delta","sequence_number":2,"output_index":1,"content_index":0,"item_id":"msg_b","delta":" there"}`,
		`{"type":"response.completed","sequence_number":3,"response":`+ranIn("cntr_new", "resp_b")+`}`))
	e := operatedEnv(t, threeGroups, []any{map[string]any{"gpt": []any{
		map[string]any{"model": "gpt-b", "previous_response_id": "resp_company", "tools": codeIn("cntr_company")},
		map[string]any{"model": "gpt-c", "previous_response_id": nil, "tools": codeIn(map[string]any{"type": "auto"})}}}}, nil)
	e.gw.reply = replies(cut, fails, serves)
	w, err := e.as(bobKey, `{"model":"gpt","input":"x","stream":true}`)
	if err != nil || e.sent() != 3 {
		t.Fatalf("sent %d times, %v: %s", e.sent(), err, w.Body)
	}
	e.gw.reply = reply(200, "application/json", storedReply)
	for container, refused := range map[string]bool{"cntr_new": false, "cntr_company": true} {
		if _, err := e.as(bobKey, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"`+container+`"}]}`); isForbidden(err) != refused {
			t.Errorf("%s: %v", container, err)
		}
	}
	for item, refused := range map[string]bool{"ci_cntr_new": false, "ci_cntr_company": true} {
		if _, err := e.as(bobKey, `{"model":"gpt","input":[{"type":"item_reference","id":"`+item+`"}]}`); isForbidden(err) != refused {
			t.Errorf("%s: %v", item, err)
		}
	}
}
