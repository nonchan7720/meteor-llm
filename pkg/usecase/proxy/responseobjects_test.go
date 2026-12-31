package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

const (
	interpreted = `{"id":"resp_up","object":"response","model":"gpt-4o","status":"completed","output":[{"type":"code_interpreter_call","id":"ci_1","status":"completed","code":"1","container_id":"cntr_1","outputs":null},` +
		`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"a","annotations":[{"type":"container_file_citation","container_id":"cntr_1","file_id":"cfile_1"}]}]}],` +
		`"tools":[{"type":"code_interpreter","container":"cntr_echoed"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	executed = `{"id":"msg_up","type":"message","role":"assistant","model":"claude","container":{"id":"container_1","expires_at":"2027-01-01T00:00:00Z"},"stop_reason":"end_turn","content":[{"type":"text","text":"a"},` +
		`{"type":"bash_code_execution_tool_result","tool_use_id":"t","content":{"type":"bash_code_execution_result","stdout":"","stderr":"","return_code":0,"content":[{"type":"bash_code_execution_output","file_id":"file_made"}]}}],` +
		`"usage":{"input_tokens":1,"output_tokens":1}}`
)

// asks sends the body as a call of the type.
func (e *ownedEnv) asks(t *testing.T, ct hook.CallType, who hook.UserAPIKeyAuth, body string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	w := httptest.NewRecorder()
	call := e.svc.Create
	if ct == hook.CallTypeAnthropicCountTokens {
		call = e.svc.CountTokens
	}
	return w, call(t.Context(), proxy.CallInput{CallType: ct, Route: "/route", Body: []byte(body), Header: http.Header{}, Auth: who}, w)
}

func TestContainersOfResponses(t *testing.T) {
	t.Parallel()
	inTool := func(id string) string {
		return `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"` + id + `"}]}`
	}
	history := `[{"type":"code_interpreter_call","id":"ci_1","code":"1","container_id":"cntr_1","outputs":null},{"role":"user","content":"more"}]`
	for _, streamed := range []bool{false, true} {
		e, store := newItemsEnv(t)
		ask := `{"model":"gpt","input":"x","store":false}`
		e.gw.reply = reply(200, "application/json", interpreted)
		if streamed {
			ask = strings.Replace(ask, "{", `{"stream":true,`, 1)
			e.gw.reply = reply(200, "text/event-stream", sseBody(`{"type":"response.created","response":{"id":"resp_up","status":"in_progress","output":[]}}`,
				`{"type":"response.output_item.added","item":{"type":"code_interpreter_call","id":"ci_1","container_id":"cntr_1"}}`,
				`{"type":"response.completed","response":`+interpreted+`}`))
		}
		if _, err := e.asks(t, hook.CallTypeResponses, aliceKey, ask); err != nil {
			t.Fatal(err)
		}
		if w, r := store.counts(); w != 1 || r != 0 {
			t.Errorf("%d writes, %d reads", w, r)
		}
		e.gw.reply = reply(200, "application/json", storedReply)
		before := e.sent()
		for _, body := range []string{
			inTool("cntr_1"), inTool("cntr_unknown"), inTool("cntr_echoed"),
			`{"model":"gpt","input":"x","tools":[{"type":"shell","environment":{"type":"container_reference","container_id":"cntr_1"}}]}`,
			`{"model":"gpt","input":"x","extra_body":{"tools":[{"type":"code_interpreter","container":"cntr_1"}]}}`,
			`{"model":"gpt","input":"x","fallbacks":[{"model":"gpt","tools":[{"type":"code_interpreter","container":"cntr_1"}]}]}`,
			`{"model":"claude","input":"x","extra_body":{"container":"cntr_1"}}`,
			`{"model":"none","input":"x","container":"cntr_1"}`,
		} {
			if w, err := e.asks(t, hook.CallTypeResponses, bobKey, body); !isForbidden(err) {
				t.Errorf("%s: %v, %s", body, err, w.Body)
			}
		}
		if e.sent() != before {
			t.Errorf("%d refused calls were sent", e.sent()-before)
		}
		if _, err := e.asks(t, hook.CallTypeResponses, aliceKey, inTool("cntr_1")); err != nil {
			t.Error(err)
		}
		// the next call would run in the container of an earlier one: another's is not named
		for who, kept := range map[*hook.UserAPIKeyAuth]bool{&aliceKey: true, &bobKey: false, &adminKey: true} {
			for _, body := range []string{`{"model":"gpt","input":` + history + `}`, `{"model":"gpt","input":"x","extra_body":{"input":` + history + `}}`} {
				if _, err := e.asks(t, hook.CallTypeResponses, *who, body); err != nil {
					t.Fatal(err)
				}
				_, sent := e.gw.last(t)
				if b, _ := json.Marshal(sent); strings.Contains(string(b), "cntr_1") != kept || strings.Count(string(b), `"container_id":"cntr_`) != 1 {
					t.Errorf("%s: sent %s", who.APIKeyHash, b)
				}
			}
		}
	}
}

func TestContainersOfMessages(t *testing.T) {
	t.Parallel()
	const start = `{"type":"message_start","message":{"id":"msg_up","type":"message","role":"assistant","model":"claude","content":[],"container":null,"usage":{"input_tokens":1,"output_tokens":1}}}`
	streams := map[string]string{
		"": "",
		"whole": sseBody(start,
			`{"type":"content_block_start","index":0,"content_block":{"type":"bash_code_execution_tool_result","tool_use_id":"t","content":{"type":"bash_code_execution_result","content":[{"type":"bash_code_execution_output","file_id":"file_made"}]}}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","container":{"id":"container_1","expires_at":"x"}},"usage":{"output_tokens":1}}`, `{"type":"message_stop"}`),
		"cut": sseBody(strings.Replace(start, `"container":null`, `"container":{"id":"container_1"}`, 1),
			`{"type":"content_block_start","index":0,"content_block":{"type":"bash_code_execution_tool_result","tool_use_id":"t","content":{"type":"bash_code_execution_result","content":[{"type":"bash_code_execution_output","file_id":"file_made"}]}}}`),
	}
	const ask = `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":"x"}]`
	for name, stream := range streams {
		e, store := newItemsEnv(t)
		e.gw.reply = reply(200, "application/json", executed)
		first := ask + `}`
		if stream != "" {
			e.gw.reply, first = reply(200, "text/event-stream", stream), ask+`,"stream":true}`
		}
		if _, err := e.asks(t, hook.CallTypeAnthropicMessages, aliceKey, first); err != nil {
			t.Fatal(name, err)
		}
		if w, _ := store.counts(); w != 1 || len(store.items) != 2 {
			t.Errorf("%s: %d writes of %+v", name, w, store.items)
		}
		e.gw.reply = reply(200, "application/json", strings.NewReplacer("container_1", "container_new", "file_made", "file_new").Replace(executed))
		for body, want := range map[string]bool{
			ask + `,"container":"container_1"}`:                                                                                                                 false,
			ask + `,"container":{"id":"container_1","skills":[]}}`:                                                                                              false,
			ask + `,"container":"container_unknown"}`:                                                                                                           false,
			ask + `,"extra_body":{"container":"container_1"}}`:                                                                                                  false,
			ask + `,"fallbacks":[{"model":"claude","container":"container_1"}]}`:                                                                                false,
			ask + `,"container":{"skills":[{"type":"anthropic","skill_id":"pptx"}]}}`:                                                                           true,
			`{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"container_upload","file_id":"file_made"}]}]}`:                      false,
			`{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"file_made"}}]}]}`:     false,
			`{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"file_uploaded"}}]}]}`: true,
			// a history says what its calls made, whoever's they were
			`{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":"x"},{"role":"assistant","content":[{"type":"bash_code_execution_tool_result","tool_use_id":"t",` +
				`"content":{"type":"bash_code_execution_result","content":[{"type":"bash_code_execution_output","file_id":"file_made"}]}}]},{"role":"user","content":"y"}]}`: true,
		} {
			for _, ct := range []hook.CallType{hook.CallTypeAnthropicMessages, hook.CallTypeAnthropicCountTokens} {
				if ct == hook.CallTypeAnthropicCountTokens && strings.Contains(body, "fallbacks") {
					// it has none, and sends none on
					continue
				}
				before := e.sent()
				if _, err := e.asks(t, ct, bobKey, body); (err == nil) != want || !want && (!isForbidden(err) || e.sent() != before) {
					t.Errorf("%s: %s: %v", name, body, err)
				}
				if _, err := e.asks(t, ct, aliceKey, strings.ReplaceAll(body, "container_unknown", "container_1")); err != nil {
					t.Errorf("%s: %s of its owner: %v", name, body, err)
				}
			}
		}
		// what another API is asked for
		for _, field := range []string{"file_id", "file_url"} {
			before := e.sent()
			body := `{"model":"claude","input":[{"role":"user","content":[{"type":"input_file","` + field + `":"file_made"}]}]}`
			if _, err := e.asks(t, hook.CallTypeResponses, bobKey, body); !isForbidden(err) || e.sent() != before {
				t.Errorf("%s: %s: err = %v", name, field, err)
			}
		}
		for _, typ := range []string{"", `"type":"code_execution_output",`, `"type":"bash_code_execution_output",`} {
			before := e.sent()
			body := `{"model":"gpt","messages":[{"role":"user","content":[{"type":"file","file":{` + typ + `"file_id":"file_made"}}]}]}`
			if _, err := e.asks(t, hook.CallTypeCompletion, bobKey, body); !isForbidden(err) || e.sent() != before {
				t.Errorf("%s: %s: err = %v", name, body, err)
			}
		}
	}
}

// What a call only named is not its own: with allow_unmanaged_response_ids, or as the admin, a caller names a container
// or a file of nobody known, which stays that.
func TestNamedObjectsAreNotRecorded(t *testing.T) {
	t.Parallel()
	for _, who := range []hook.UserAPIKeyAuth{aliceKey, adminKey} {
		store := &itemStore{}
		security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: store, AllowUnmanaged: true})
		e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(security))
		e.gw.reply = reply(200, "application/json", executed)
		body := `{"model":"claude","max_tokens":9,"container":"container_1","messages":[{"role":"user","content":[{"type":"container_upload","file_id":"file_made"}]}]}`
		if _, err := e.asks(t, hook.CallTypeAnthropicMessages, who, body); err != nil {
			t.Fatal(err)
		}
		if len(store.items) != 0 {
			t.Errorf("%s: recorded %+v", who.APIKeyHash, store.items)
		}
		if _, err := e.asks(t, hook.CallTypeAnthropicMessages, bobKey, body); err != nil {
			t.Error(err)
		}
	}
}

// A container a request named without proof is never recorded as its caller's, though a later answer that has it does
// not say it was named: one of the same response, or of one that goes on from it. What was made is recorded.
func TestNamedContainersAreNotClaimed(t *testing.T) {
	t.Parallel()
	const auto = `"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]`
	past := `"input":[{"type":"code_interpreter_call","id":"ci_0","code":"1","container_id":"cntr_1","outputs":null},` +
		`{"type":"code_interpreter_call","id":"ci_2","code":"1","container_id":"cntr_1","outputs":null},{"role":"user","content":"x"}]`
	response := strings.Replace(interpreted, `[{"type":"code_interpreter","container":"cntr_echoed"}]`, `[{"type":"code_interpreter","container":{"type":"auto"}}]`, 1)
	for name, c := range map[string]struct {
		ask   string
		claim bool
	}{
		"past call": {`{"model":"gpt",` + past + `,` + auto + `}`, false},
		"extra":     {`{"model":"gpt","input":"x",` + auto + `,"extra_body":{` + past + `}}`, false},
		"named":     {`{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_1"}]}`, false},
		"not named": {`{"model":"gpt","input":"x","background":true,` + auto + `}`, true},
	} {
		for _, then := range []string{"read", "continue", "stream", "reference"} {
			store := &itemStore{}
			security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: store, AllowUnmanaged: true})
			e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(security))
			if then == "reference" {
				e.gw.reply = reply(200, "application/json", response)
			}
			w, err := e.asks(t, hook.CallTypeResponses, aliceKey, c.ask)
			if err != nil {
				t.Fatal(name, err)
			}
			id, _ := decode(t, w.Body.Bytes())["id"].(string)
			e.gw.reply = reply(200, "application/json", response)
			switch then {
			case "read":
				_, err = e.op(aliceKey, hook.CallTypeGetResponses, id)
			case "stream":
				e.gw.reply = reply(200, "text/event-stream", sseBody(`{"type":"response.completed","response":`+response+`}`))
				_, err = e.op(aliceKey, hook.CallTypeGetResponses, id)
			case "continue":
				_, err = e.asks(t, hook.CallTypeResponses, aliceKey, `{"model":"gpt","input":"x","previous_response_id":"`+id+`",`+auto+`}`)
			case "reference":
				_, err = e.asks(t, hook.CallTypeResponses, aliceKey, `{"model":"gpt","input":[{"type":"item_reference","id":"ci_1"}],`+auto+`}`)
			}
			if err != nil {
				t.Fatal(name, then, err)
			}
			e.gw.reply = reply(200, "application/json", storedReply)
			_, err = e.asks(t, hook.CallTypeResponses, bobKey, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_1"}]}`)
			if isForbidden(err) != c.claim || !c.claim && err != nil {
				t.Errorf("%s, %s: its owner names it: %v", name, then, err)
			}
		}
	}
}

// Who names a container before the record of the call that made it is there does not keep it from being its maker's.
func TestMakersOwnWhatWasNamedBefore(t *testing.T) {
	t.Parallel()
	const names = `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_1"}]}`
	background := strings.Replace(interpreted, `"object":"response"`, `"object":"response","background":true`, 1)
	for _, c := range []struct {
		allow bool
		who   hook.UserAPIKeyAuth
	}{{false, adminKey}, {true, adminKey}, {true, aliceKey}, {true, bobKey}} {
		security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}, AllowUnmanaged: c.allow})
		e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(security))
		id := e.made(t, aliceKey)
		e.gw.reply = reply(200, "application/json", interpreted)
		if _, err := e.as(c.who, names); err != nil {
			t.Fatal(err)
		}
		e.gw.reply = reply(200, "application/json", background)
		if _, err := e.op(aliceKey, hook.CallTypeGetResponses, id); err != nil {
			t.Fatal(err)
		}
		e.gw.reply = reply(200, "application/json", storedReply)
		if _, err := e.as(aliceKey, names); err != nil {
			t.Errorf("%s named it: %v", c.who.APIKeyHash, err)
		}
		if _, err := e.as(bobKey, names); !isForbidden(err) {
			t.Errorf("%s named it: another: %v", c.who.APIKeyHash, err)
		}
	}
}

// Nor is a container of a history that is not known to be the caller's: the provider runs a later call in it, and
// neither that call nor its answer tells whose it was. That goes for every response that goes on from it.
func TestUnprovenHistoriesClaimNothing(t *testing.T) {
	t.Parallel()
	const (
		auto  = `"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]`
		plain = `{"id":"resp_up","object":"response","model":"gpt-4o","status":"completed","output":[],"tools":[]}`
	)
	ran := strings.Replace(interpreted, `[{"type":"code_interpreter","container":"cntr_echoed"}]`, `[{"type":"code_interpreter","container":{"type":"auto"}}]`, 1)
	mate := hook.UserAPIKeyAuth{APIKeyHash: "mate", UserID: "mate", TeamID: "red"}
	for name, first := range map[string]string{
		"a response":             `"previous_response_id":"` + routedID + `"`,
		"a response in extra":    `"extra_body":{"previous_response_id":"` + routedID + `"}`,
		"a conversation":         `"extra_body":{"conversation":"conv_1"}`,
		"an item":                `"input":[{"role":"user","content":"x"},{"type":"item_reference","id":"ci_1"}]`,
		"a response, a fallback": `"num_retries":0,"fallbacks":[{"model":"gpt-b","previous_response_id":"` + routedID + `"}]`,
		"its own":                "",
		"a team-mate's":          "TEAM",
		"a read one":             "READ",
	} {
		for _, steps := range []string{"", "read", "stream", "continue", "continue read", "continue continue", "reference"} {
			store := &itemStore{}
			security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: store, AllowUnmanaged: true})
			e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(security))
			who := aliceKey
			ask := func(fields string) string {
				t.Helper()
				body := `{"model":"gpt",` + auto + `,` + fields
				if !strings.Contains(fields, `"input"`) {
					body += `,"input":"x"`
				}
				w, err := e.as(who, strings.Replace(body, ",,", ",", 1)+`}`)
				if err != nil {
					t.Fatal(name, steps, err)
				}
				id, _ := decode(t, w.Body.Bytes())["id"].(string)
				return id
			}
			fields := first
			switch first {
			case "":
				fields = `"previous_response_id":"` + e.made(t, aliceKey) + `"`
			case "TEAM":
				w, err := e.as(hook.UserAPIKeyAuth{APIKeyHash: "team", TeamID: "red"}, `{"model":"gpt","input":"x"}`)
				if err != nil {
					t.Fatal(err)
				}
				id, _ := decode(t, w.Body.Bytes())["id"].(string)
				who, fields = mate, `"previous_response_id":"`+id+`"`
			}
			if first == "READ" {
				// the caller gets an id of its own for what it read by the provider's
				w, err := e.op(aliceKey, hook.CallTypeGetResponses, routedID)
				if err != nil {
					t.Fatal(err)
				}
				id, _ := decode(t, w.Body.Bytes())["id"].(string)
				e.gw.reply = reply(200, "application/json", ran)
				if _, err := e.op(aliceKey, hook.CallTypeGetResponses, id); err != nil || id == routedID || len(store.items) != 0 {
					t.Errorf("%s: %v, recorded %+v", name, err, store.items)
				}
				fields = `"previous_response_id":"` + id + `"`
			}
			made := 0
			answer := func(response string) func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				return func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
					made++
					return reply(200, "application/json", strings.Replace(response, "resp_up", fmt.Sprintf("resp_up%d", made), 1))(ctx, req)
				}
			}
			whole, last := answer(plain), strings.Fields(steps)
			if len(last) == 0 || last[0] == "reference" {
				whole = answer(ran)
			}
			e.gw.reply = whole
			if strings.Contains(first, "fallbacks") {
				calls := 0
				e.gw.reply = func(ctx context.Context, req llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
					if calls++; calls == 1 {
						return reply(500, "application/json", `{"error":{"message":"down"}}`)(ctx, req)
					}
					return whole(ctx, req)
				}
			}
			id := ask(fields)
			for i, step := range last {
				if i == len(last)-1 {
					e.gw.reply = answer(ran)
				}
				var err error
				switch step {
				case "stream":
					e.gw.reply = reply(200, "text/event-stream", sseBody(`{"type":"response.completed","response":`+ran+`}`))
					_, err = e.op(who, hook.CallTypeGetResponses, id)
				case "read":
					_, err = e.op(who, hook.CallTypeGetResponses, id)
				case "continue":
					id = ask(`"previous_response_id":"` + id + `"`)
				case "reference":
					// the call that ran in the container
					ask(`"input":[{"type":"item_reference","id":"ci_1"}]`)
				}
				if err != nil {
					t.Fatal(name, steps, err)
				}
			}
			e.gw.reply = reply(200, "application/json", storedReply)
			_, err := e.asks(t, hook.CallTypeResponses, bobKey, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_1"}]}`)
			if own := name == "its own"; isForbidden(err) != own || !own && err != nil {
				t.Errorf("%s, then %q: another names the container: %v", name, steps, err)
			}
		}
	}
}

// What a background response has is its maker's, whoever reads it first.
func TestReadsRecordForTheMaker(t *testing.T) {
	t.Parallel()
	response := strings.Replace(interpreted, `"object":"response"`, `"object":"response","background":true`, 1)
	teamKey := hook.UserAPIKeyAuth{APIKeyHash: "team", TeamID: "red"}
	mateKey := hook.UserAPIKeyAuth{APIKeyHash: "mate", UserID: "mate", TeamID: "red"}
	named := []string{`{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_1"}]}`, referencing("msg_1")}
	for _, c := range []struct{ maker, reader hook.UserAPIKeyAuth }{{aliceKey, adminKey}, {teamKey, mateKey}, {teamKey, adminKey}, {aliceKey, aliceKey}} {
		for _, ct := range []hook.CallType{hook.CallTypeGetResponses, hook.CallTypeCancelResponses} {
			e, _ := newItemsEnv(t)
			e.gw.reply = reply(200, "application/json", `{"id":"resp_up","object":"response","model":"gpt-4o","status":"queued","background":true,"output":[]}`)
			w, err := e.as(c.maker, `{"model":"gpt","input":"x","background":true,"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]}`)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := decode(t, w.Body.Bytes())["id"].(string)
			e.gw.reply = reply(200, "application/json", response)
			if _, err := e.op(c.reader, ct, id); err != nil {
				t.Fatal(err)
			}
			e.gw.reply = reply(200, "application/json", storedReply)
			for _, body := range named {
				if _, err := e.as(c.maker, body); err != nil {
					t.Errorf("read by %s: its maker %s: %s: %v", c.reader.APIKeyHash, c.maker.APIKeyHash, body, err)
				}
				if _, err := e.as(bobKey, body); !isForbidden(err) {
					t.Errorf("read by %s: another: %s: %v", c.reader.APIKeyHash, body, err)
				}
			}
		}
	}
	// nobody knows whose this one is: its maker may go on as before
	store := &itemStore{}
	e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: store, AllowUnmanaged: true})))
	e.gw.reply = reply(200, "application/json", response)
	for _, who := range []hook.UserAPIKeyAuth{bobKey, adminKey} {
		if _, err := e.op(who, hook.CallTypeGetResponses, routedID); err != nil || len(store.items) != 0 {
			t.Errorf("%s: %v, recorded %+v", who.APIKeyHash, err, store.items)
		}
	}
}

// The container of an earlier call that is not the caller's has one stand-in, whichever provider it goes to.
func TestStandInOnAzure(t *testing.T) {
	t.Parallel()
	security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}})
	var sent []string
	for _, model := range []string{"gpt-az", "gpt"} {
		e := newEnvOf(t, azureDeployments)
		e.svc = proxy.New(azureDeployments, e.gw, nil, e.cbs, proxy.WithResponseIDSecurity(security))
		e.gw.reply = reply(200, "application/json", storedReply)
		if _, err := (&ownedEnv{e}).as(bobKey, `{"model":"`+model+`","input":[{"type":"code_interpreter_call","id":"ci_1","code":"1","container_id":"cntr_1","outputs":null}]}`); err != nil {
			t.Fatal(err)
		}
		_, body := e.gw.last(t)
		sent = append(sent, fmt.Sprint(body["input"]))
	}
	if sent[0] != sent[1] || strings.Contains(sent[0], "cntr_1 ") {
		t.Errorf("sent %s to Azure, %s to OpenAI", sent[0], sent[1])
	}
	// the client that writes a stand-in names a container no one made
	_, id, _ := strings.Cut(sent[0], "container_id:")
	id, _, _ = strings.Cut(id, " ")
	e := newEnvOf(t, azureDeployments)
	e.svc = proxy.New(azureDeployments, e.gw, nil, e.cbs, proxy.WithResponseIDSecurity(security))
	body := `{"model":"gpt-az","input":[{"type":"code_interpreter_call","id":"ci_1","code":"1","container_id":"cntr_1","outputs":null}],"tools":[{"type":"code_interpreter","container":"` + id + `"}]}`
	if _, err := (&ownedEnv{e}).as(bobKey, body); !isForbidden(err) {
		t.Errorf("a stand-in %q to run in: %v", id, err)
	}
}

// What is sent is checked as the provider gets it: Azure's gets the fields of a tool's function in the tool.
func TestObjectsAzureIsSent(t *testing.T) {
	t.Parallel()
	security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}})
	for _, tool := range []string{
		`{"type":"x_code_execution_output","function":{"type":"code_interpreter","container":"cntr_1"}}`,
		`{"type":"code_execution_output","file_id":"x","function":{"type":"code_interpreter","container":"cntr_1"}}`,
		`{"type":"tool_use","function":{"type":"code_interpreter","container":"cntr_1"}}`,
		// seen only once the type is raised
		`{"type":"tool_use","input":{"container":"cntr_1"},"function":{"type":"code_interpreter"}}`,
	} {
		e := newEnvOf(t, azureDeployments)
		e.svc = proxy.New(azureDeployments, e.gw, nil, e.cbs, proxy.WithResponseIDSecurity(security))
		for _, body := range []string{`{"tools":[` + tool + `],"model":"gpt-az","input":"x"}`, `{"type":"code_execution_output","tools":[` + tool + `],"model":"gpt-az","input":"x"}`} {
			if _, err := (&ownedEnv{e}).as(bobKey, body); !isForbidden(err) || (&ownedEnv{e}).sent() != 0 {
				t.Errorf("%s: %v", body, err)
			}
		}
	}
}

// Converse has no containers and no files: the arguments of a call are any names. The client's own body is checked.
func TestObjectsOfConverse(t *testing.T) {
	t.Parallel()
	const args = `{"container_id":"x","container":"x","file_id":"x"}`
	tools := `"tools":[{"name":"f","input_schema":{"type":"object","properties":{"container":{"type":"string"}}}}]`
	history := `[{"role":"user","content":"x"},{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"f","input":` + args + `}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"ok"}]}]`
	chat := `[{"role":"user","content":"x"},{"role":"assistant","content":null,"tool_calls":[{"id":"t","type":"function","function":{"name":"f","arguments":` + strconv.Quote(args) + `}}]},` +
		`{"role":"tool","tool_call_id":"t","content":"ok"}]`
	calls := `[{"role":"user","content":"x"},{"type":"function_call","call_id":"t","name":"f","arguments":` + strconv.Quote(args) + `},{"type":"function_call_output","call_id":"t","output":"ok"}]`
	e, _ := newItemsEnv(t)
	e.gw.reply = reply(200, "application/json", `{"output":{"message":{"role":"assistant","content":[{"text":"a"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`)
	for ct, body := range map[hook.CallType]string{
		hook.CallTypeAnthropicMessages: `{"model":"bedrock-nova","max_tokens":9,"messages":` + history + `,` + tools + `}`,
		hook.CallTypeCompletion:        `{"model":"bedrock-nova","messages":` + chat + `,"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{}}}}]}`,
		hook.CallTypeResponses:         `{"model":"bedrock-nova","input":` + calls + `,"tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}]}`,
	} {
		if _, err := e.asks(t, ct, bobKey, body); err != nil {
			t.Errorf("%s: %v", ct, err)
		} else if _, sent := e.gw.last(t); !strings.Contains(fmt.Sprint(sent), "toolUse") {
			t.Errorf("%s: sent %v", ct, sent)
		}
		before := e.sent()
		if _, err := e.asks(t, ct, bobKey, strings.Replace(body, "{", `{"container":"cntr_1",`, 1)); !isForbidden(err) || e.sent() != before {
			t.Errorf("%s: with a container: %v", ct, err)
		}
		if _, err := e.asks(t, ct, bobKey, strings.Replace(body, "{", `{"fallbacks":[{"model":"bedrock-nova","container":"cntr_1"}],`, 1)); !isForbidden(err) || e.sent() != before {
			t.Errorf("%s: with a container of a fallback's: %v", ct, err)
		}
	}
}

// A read of a response records no container the call only named: its owner would be refused from then on.
func TestReadsClaimNoContainer(t *testing.T) {
	t.Parallel()
	for tools, want := range map[string]int{
		`[{"type":"code_interpreter","container":"cntr_1"}]`:        0,
		`[{"type":"code_interpreter","container":{"type":"auto"}}]`: 1,
	} {
		for _, ct := range []hook.CallType{hook.CallTypeGetResponses, hook.CallTypeCancelResponses} {
			store := &itemStore{}
			security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: store, AllowUnmanaged: true})
			e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(security))
			id := e.made(t, aliceKey)
			response := strings.Replace(interpreted, `[{"type":"code_interpreter","container":"cntr_echoed"}]`, tools, 1)
			answers := map[string]func(){"whole": func() { e.gw.reply = reply(200, "application/json", response) }, "stream": func() {
				e.gw.reply = reply(200, "text/event-stream", sseBody(`{"type":"response.output_item.done","item":{"type":"code_interpreter_call","id":"ci_1","container_id":"cntr_1"}}`,
					`{"type":"response.completed","response":`+response+`}`))
			}}
			for name, answer := range answers {
				if name == "stream" && ct != hook.CallTypeGetResponses {
					continue
				}
				store.items = nil
				answer()
				if _, err := e.op(aliceKey, ct, id); err != nil {
					t.Fatal(err)
				}
				// the call and the message are Alice's in any case
				if got := len(store.items) - 2; got != want {
					t.Errorf("%s, %s, %s: %d containers recorded, want %d", ct, name, tools, got, want)
				}
			}
			body := `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_1"}]}`
			e.gw.reply = reply(200, "application/json", storedReply)
			if _, err := e.asks(t, hook.CallTypeResponses, bobKey, body); isForbidden(err) != (want == 1) {
				t.Errorf("%s: %s: its owner: %v", ct, tools, err)
			}
		}
	}
}

// A cached answer with a container is its owner's alone: another gets one of its own.
func TestCachedContainers(t *testing.T) {
	t.Parallel()
	const claude, gpt = `{"model":"claude","max_tokens":9,"messages":[{"role":"user","content":"x"}]}`, `{"model":"gpt","input":"x"}`
	streamed := func(body string) string { return strings.Replace(body, "{", `{"stream":true,`, 1) }
	for name, tt := range map[string]struct {
		ct          hook.CallType
		body, reply string
	}{
		"messages":           {hook.CallTypeAnthropicMessages, claude, executed},
		"responses":          {hook.CallTypeResponses, gpt, interpreted},
		"streamed responses": {hook.CallTypeResponses, streamed(gpt), sseBody(`{"type":"response.created","response":{"id":"resp_up","output":[]}}`, `{"type":"response.completed","response":`+interpreted+`}`)},
		"streamed messages": {hook.CallTypeAnthropicMessages, streamed(claude), sseBody(`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude","content":[],"container":{"id":"container_1"},"usage":{"input_tokens":1,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a"}}`, `{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","container":{"id":"container_1"}},"usage":{"output_tokens":1}}`, `{"type":"message_stop"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cache := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
			settings := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes, MaxMessages: responsecache.DefaultMaxMessages, TTL: time.Minute}
			e, store := newItemsEnv(t, proxy.WithResponseCache(settings, cache, 0))
			one, two := hook.UserAPIKeyAuth{APIKeyHash: "k", UserID: "u1"}, hook.UserAPIKeyAuth{APIKeyHash: "k", UserID: "u2"}
			answer := func(who hook.UserAPIKeyAuth, id string, calls int) {
				t.Helper()
				kind := "application/json"
				if strings.HasPrefix(name, "streamed") {
					kind = "text/event-stream"
				}
				mine := strings.NewReplacer("container_1", "container_"+id, "cntr_1", "cntr_"+id, "file_made", "file_"+id).Replace(tt.reply)
				e.gw.reply = reply(200, kind, mine)
				w, err := e.asks(t, tt.ct, who, tt.body)
				if err != nil {
					t.Fatal(err)
				}
				if e.sent() != calls || !strings.Contains(w.Body.String(), "_"+id+`"`) {
					t.Errorf("%s: %d calls: %s", who.UserID, e.sent(), w.Body)
				}
			}
			stored := func(id string) {
				t.Helper()
				for range 100 {
					cache.mu.Lock()
					for _, v := range cache.m {
						if text := strings.ReplaceAll(string(v), `\`, ""); strings.Contains(text, "_"+id+`"`) {
							cache.mu.Unlock()
							return
						}
					}
					cache.mu.Unlock()
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatalf("the answer of %s is not stored", id)
			}
			answer(one, "a", 1)
			stored("a")
			writes, _ := store.counts()
			answer(one, "a", 1) // a hit
			if w, _ := store.counts(); name[len(name)-8:] == "messages" && w != writes {
				t.Errorf("a hit wrote %d records", w-writes)
			}
			answer(two, "b", 2)
			stored("b")
			answer(two, "b", 2)
			// the store is down: no one is given what may be another's
			store.err = errors.New("down")
			answer(two, "c", 3)
		})
	}
}

func TestObjectStoreDown(t *testing.T) {
	t.Parallel()
	e, store := newItemsEnv(t)
	store.err = errors.New("down")
	_, err := e.asks(t, hook.CallTypeAnthropicMessages, aliceKey, `{"model":"claude","max_tokens":9,"container":"container_1","messages":[]}`)
	if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusServiceUnavailable || e.sent() != 0 {
		t.Errorf("err = %v after %d calls", err, e.sent())
	}
}

// What a System One call has is its client's own data, whatever its names are.
func TestObjectsOfSystemOne(t *testing.T) {
	t.Parallel()
	security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}})
	jev := llm.NewDeployments([]llm.Deployment{{ModelName: "jev", ID: "jev-dep", Provider: llm.ProviderTypeSafe, UpstreamModel: "jev-latest", APIKey: "k"}})
	const own = `"state":{"container_id":"MSKU123","event":{"file_ids":["f"]}},"questions":{"q":{"type":"choice","instructions":"what is it?","criteria":{"box":"a box","container":"a shipping container"}}}`
	for _, body := range []string{`{"model":"jev",` + own + `}`, `{"model":"jev",` + own + `,"fallbacks":[{"model":"jev",` + own + `}]}`} {
		e := newEnvOf(t, jev)
		e.svc = proxy.New(jev, e.gw, nil, e.cbs, proxy.WithResponseIDSecurity(security))
		e.gw.reply = reply(200, "application/json", `{"model":"jev-1","answers":{"q":{"type":"choice","choice":"box","confidence":0.9,"probabilities":{"box":0.9,"container":0.1}}},"usage":{"input_tokens":1,"output_tokens":1}}`)
		if _, err := (&ownedEnv{e}).asks(t, hook.CallTypeSystemOne, bobKey, body); isForbidden(err) || (&ownedEnv{e}).sent() != 1 {
			t.Errorf("%s: sent %d times, %v", body, (&ownedEnv{e}).sent(), err)
		}
	}
}

// A container the operator's fallback runs in is not asked of the caller, one the client names there is.
func TestObjectsOfTheOperators(t *testing.T) {
	t.Parallel()
	const runs = `"tools":[{"type":"code_interpreter","container":"cntr_company"}]`
	ran := func(id string) []any {
		return []any{map[string]any{"type": "code_interpreter", "container": id}}
	}
	for _, target := range []string{"gpt-az", "gpt"} {
		for _, tt := range []struct {
			fields string
			sent   int
		}{
			{"", 2},
			// refused as it is
			{"," + runs, 0},
			{`,"fallbacks":[{"model":"` + target + `",` + runs + `}]`, 0},
		} {
			settings := router.DefaultSettings()
			settings.NumRetries = 0
			var err error
			if settings.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{"gpt": []any{map[string]any{"model": target, "tools": ran("cntr_company")}}}}); err != nil {
				t.Fatal(err)
			}
			r, err := router.New(azureDeployments.All(), settings, noWait)
			if err != nil {
				t.Fatal(err)
			}
			e := &ownedEnv{newEnvOf(t, azureDeployments)}
			e.svc = proxy.New(azureDeployments, e.gw, nil, e.cbs, proxy.WithRouter(r),
				proxy.WithResponseIDSecurity(responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}})))
			e.gw.reply = replies(reply(500, "application/json", `{"error":{"message":"down"}}`),
				reply(200, "application/json", strings.ReplaceAll(interpreted, "cntr_1", "cntr_company")))
			_, err = e.as(bobKey, `{"model":"gpt","input":"x"`+tt.fields+`}`)
			if (err == nil) != (tt.sent == 2) || e.sent() != tt.sent {
				t.Errorf("to %s%s: sent %d times, want %d: %v", target, tt.fields, e.sent(), tt.sent, err)
			}
			if tt.sent == 0 {
				continue
			}
			if _, body := e.gw.last(t); !strings.Contains(fmt.Sprint(body["tools"]), "cntr_company") {
				t.Errorf("to %s%s: sent %v", target, tt.fields, body)
			}
			if _, err := e.as(bobKey, `{"model":"gpt","input":"x",`+runs+`}`); !isForbidden(err) {
				t.Errorf("to %s: the container became the caller's: %v", target, err)
			}
		}
	}
}

// A fallback of the client's that names what may be another's says nothing of an answer it did not make.
func TestUnprovenFallbacksThatNeverRun(t *testing.T) {
	t.Parallel()
	for _, runs := range []bool{false, true} {
		for _, params := range []string{`"previous_response_id":"` + routedID + `"`, `"tools":[{"type":"code_interpreter","container":"cntr_1"}]`} {
			e := newOwnedEnv(t, nil, proxy.WithResponseIDSecurity(responseid.New(
				responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}, AllowUnmanaged: true})))
			ok := reply(200, "application/json", strings.Replace(interpreted, "cntr_echoed", "cntr_1", 1))
			e.gw.reply = ok
			if runs {
				e.gw.reply = replies(reply(400, "application/json", `{"error":{"message":"no"}}`), ok)
			}
			if _, err := e.as(aliceKey, `{"model":"gpt","input":"x","fallbacks":[{"model":"gpt-b",`+params+`}]}`); err != nil {
				t.Fatal(err)
			}
			e.gw.reply = reply(200, "application/json", storedReply)
			_, err := e.as(bobKey, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_1"}]}`)
			if isForbidden(err) == runs {
				t.Errorf("%s, sent with it: %v: another names the container: %v", params, runs, err)
			}
		}
	}
}

// The id of a cached answer with a container no record is of says so, streamed or not: a call that goes on from it
// makes its container no one's.
func TestCachedUnprovenContainers(t *testing.T) {
	t.Parallel()
	for _, streamed := range []bool{false, true} {
		cache := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
		settings := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes, MaxMessages: responsecache.DefaultMaxMessages, TTL: time.Minute}
		store := &itemStore{}
		e := newOwnedEnv(t, nil, proxy.WithResponseCache(settings, cache, 0), proxy.WithResponseIDSecurity(responseid.New(
			responseid.Settings{SigningKeys: []string{"sk-master"}, Items: store, AllowUnmanaged: true})))
		ask := `{"model":"gpt","input":"x"}`
		e.gw.reply = reply(200, "application/json", interpreted)
		if streamed {
			ask = `{"model":"gpt","input":"x","stream":true}`
			e.gw.reply = reply(200, "text/event-stream", sseBody(`{"type":"response.completed","response":`+interpreted+`}`))
		}
		if _, err := e.as(aliceKey, ask); err != nil {
			t.Fatal(err)
		}
		for range 200 {
			cache.mu.Lock()
			stored := len(cache.m)
			cache.mu.Unlock()
			if stored > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		store.items = nil
		w, err := e.as(aliceKey, ask)
		if err != nil || e.sent() != 1 {
			t.Fatalf("sent %d times, %v", e.sent(), err)
		}
		_, rest, _ := strings.Cut(w.Body.String(), `"id":"resp_`)
		id, _, _ := strings.Cut(rest, `"`)
		e.gw.reply = reply(200, "application/json", interpreted)
		if _, err := e.as(aliceKey, `{"model":"gpt","input":"y","previous_response_id":"resp_`+id+`"}`); err != nil {
			t.Fatal(err)
		}
		if _, err := e.as(bobKey, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_1"}]}`); err != nil {
			t.Errorf("streamed %v: the container became the caller's: %v", streamed, err)
		}
	}
}

// codeIn are the tools that run code in the container.
func codeIn(container any) []any {
	return []any{map[string]any{"type": "code_interpreter", "container": container}}
}

// operatedEnv is an ownedEnv of the deployments, whose router has these fallbacks and never retries.
func operatedEnv(t *testing.T, ds *llm.Deployments, fallbacks, contextWindow []any, opts ...proxy.Option) *ownedEnv {
	t.Helper()
	settings := router.DefaultSettings()
	settings.NumRetries = 0
	for dst, entries := range map[*router.FallbackList][]any{&settings.Fallbacks: fallbacks, &settings.ContextWindowFallbacks: contextWindow} {
		l, err := router.ParseFallbacks(entries)
		if err != nil {
			t.Fatal(err)
		}
		*dst = l
	}
	r, err := router.New(ds.All(), settings, noWait, router.WithRandom(func() float64 { return 0 }))
	if err != nil {
		t.Fatal(err)
	}
	e := &ownedEnv{newEnvOf(t, ds)}
	e.svc = proxy.New(ds, e.gw, nil, e.cbs, append([]proxy.Option{proxy.WithRouter(r),
		proxy.WithResponseIDSecurity(responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: &itemStore{}}))}, opts...)...)
	return e
}

// ranIn is the answer of a call that ran in the container, as the deployment's id for it is.
func ranIn(container, id string) string {
	return strings.NewReplacer("cntr_1", container, "ci_1", "ci_"+container, "msg_1", "msg_"+container, "resp_up", id, "cntr_echoed", container).Replace(interpreted)
}

var threeGroups = llm.NewDeployments([]llm.Deployment{
	{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
	{ModelName: "gpt-b", ID: "b-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
	{ModelName: "gpt-c", ID: "c-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
})

// What a fallback of the client's says beside what is checked takes nothing from the operator's.
func TestOperatorsContainerIsNoCallers(t *testing.T) {
	t.Parallel()
	down := reply(500, "application/json", `{"error":{"message":"down"}}`)
	long := reply(400, "application/json", `{"error":{"message":"This model's maximum context length is 1 token","code":"context_length_exceeded"}}`)
	for _, says := range []string{`"metadata":{"x":"cntr_company"}`, `"metadata":{"x":"y"}`, `"tools":[{"type":"function","name":"cntr_company"}]`, `"user":"cntr_company"`} {
		e := operatedEnv(t, threeGroups, nil, []any{map[string]any{"gpt-b": []any{map[string]any{"model": "gpt-c", "tools": codeIn("cntr_company")}}}})
		e.gw.reply = replies(down, long, reply(200, "application/json", ranIn("cntr_company", "resp_up")))
		if _, err := e.as(bobKey, `{"model":"gpt","input":"x","fallbacks":[{"model":"gpt-b",`+says+`}]}`); e.sent() != 3 {
			t.Fatalf("%s: sent %d times: %v", says, e.sent(), err)
		}
		e.gw.reply = reply(200, "application/json", storedReply)
		if _, err := e.as(bobKey, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"cntr_company"}]}`); !isForbidden(err) {
			t.Errorf("%s: the container became the caller's: %v", says, err)
		}
	}
}

// What a fallback that failed named says nothing of the answer of the next.
func TestNotesOfAFailedFallback(t *testing.T) {
	t.Parallel()
	down := reply(500, "application/json", `{"error":{"message":"down"}}`)
	for name, tt := range map[string]struct {
		first, second map[string]any
		own           bool
	}{
		"a container of its own":   {map[string]any{"model": "gpt-b", "tools": codeIn("cntr_company")}, map[string]any{"model": "gpt-c", "tools": codeIn(map[string]any{"type": "auto"})}, true},
		"the operator's container": {map[string]any{"model": "gpt-b", "tools": codeIn(map[string]any{"type": "auto"})}, map[string]any{"model": "gpt-c", "tools": codeIn("cntr_fresh")}, false},
		"the operator's response": {map[string]any{"model": "gpt-b"},
			map[string]any{"model": "gpt-c", "previous_response_id": "resp_company", "tools": codeIn(map[string]any{"type": "auto"})}, false},
		"after the operator's response": {map[string]any{"model": "gpt-b", "previous_response_id": "resp_company"},
			map[string]any{"model": "gpt-c", "previous_response_id": nil, "tools": codeIn(map[string]any{"type": "auto"})}, true},
	} {
		e := operatedEnv(t, threeGroups, []any{map[string]any{"gpt": []any{tt.first, tt.second}}}, nil)
		tools := strings.NewReplacer(`"container":"cntr_echoed"`, `"container":{"type":"auto"}`)
		e.gw.reply = replies(down, down, reply(200, "application/json", tools.Replace(strings.ReplaceAll(interpreted, "cntr_1", "cntr_fresh"))))
		w, err := e.as(bobKey, `{"model":"gpt","input":"x"}`)
		if err != nil || e.sent() != 3 {
			t.Fatalf("%s: sent %d times: %v", name, e.sent(), err)
		}
		id, _ := decode(t, w.Body.Bytes())["id"].(string)
		names := func(container string) error {
			t.Helper()
			e.gw.reply = reply(200, "application/json", storedReply)
			_, err := e.as(bobKey, `{"model":"gpt","input":"x","tools":[{"type":"code_interpreter","container":"`+container+`"}]}`)
			return err
		}
		if err := names("cntr_fresh"); isForbidden(err) == tt.own {
			t.Errorf("%s: names the container: %v", name, err)
		}
		// and the answer that goes on from it
		e.gw.reply = reply(200, "application/json", tools.Replace(ranIn("cntr_next", "resp_next")))
		if _, err := e.as(bobKey, `{"model":"gpt","input":"y","previous_response_id":"`+id+`","tools":[{"type":"code_interpreter","container":{"type":"auto"}}]}`); err != nil {
			t.Fatal(name, err)
		}
		if err := names("cntr_next"); isForbidden(err) == tt.own {
			t.Errorf("%s: names the container of the next answer: %v", name, err)
		}
	}
}

// tiered are small, a deployment of the provider's, and smart, an auto router all of whose tiers are small with the
// parameters.
func tiered(provider llm.Provider, params map[string]any) *llm.Deployments {
	small := llm.Deployment{ModelName: "small", ID: "small-dep", Provider: provider, UpstreamModel: "gpt-small"}
	if provider == llm.ProviderAzure {
		small.UpstreamModel, small.APIBase = "responses/small", "https://res.openai.azure.com"
	}
	entry := []any{map[string]any{"model_name": "small", "litellm_params": params}}
	return llm.NewDeployments([]llm.Deployment{small, {ModelName: "smart", ID: "smart-dep", Provider: llm.ProviderAutoRouter, UpstreamModel: "complexity_router",
		ComplexityRouter: &llm.ComplexityRouter{Config: map[string]any{"classifier_type": "heuristic", "context_compaction": false,
			"tiers": map[string]any{"SIMPLE": entry, "MEDIUM": entry, "COMPLEX": entry, "REASONING": entry}}}}})
}

// What an auto router's tier sets is the operator's.
func TestObjectsOfATier(t *testing.T) {
	t.Parallel()
	const runs = `"tools":[{"type":"code_interpreter","container":"cntr_company"}]`
	for _, provider := range []llm.Provider{llm.ProviderOpenAI, llm.ProviderAzure} {
		e := operatedEnv(t, tiered(provider, map[string]any{"tools": codeIn("cntr_company")}), nil, nil)
		e.gw.reply = reply(200, "application/json", ranIn("cntr_company", "resp_up"))
		if _, err := e.as(bobKey, `{"model":"smart","input":"hi"}`); err != nil {
			t.Errorf("%s: %v", provider, err)
		} else if _, sent := e.gw.last(t); !strings.Contains(fmt.Sprint(sent["tools"]), "cntr_company") {
			t.Errorf("%s: sent %v", provider, sent)
		}
		if _, err := e.as(bobKey, `{"model":"small","input":"hi",`+runs+`}`); !isForbidden(err) {
			t.Errorf("%s: the container became the caller's: %v", provider, err)
		}
		// what the client names there is asked for
		if _, err := e.as(bobKey, `{"model":"smart","input":"hi",`+runs+`}`); !isForbidden(err) {
			t.Errorf("%s: %v", provider, err)
		}
	}
}
