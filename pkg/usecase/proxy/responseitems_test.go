package proxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responseid"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

type itemStore struct {
	mu            sync.Mutex
	items         []responseid.Item
	writes, reads int
	err           error
}

func (m *itemStore) AddItems(_ context.Context, items []responseid.Item) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes++
	if m.err == nil {
		m.items = append(m.items, items...)
	}
	return m.err
}

func (m *itemStore) Items(_ context.Context, hashes []string, _ time.Time) (out []responseid.Item, _ error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	for _, i := range m.items {
		if slices.Contains(hashes, i.Hash) {
			out = append(out, i)
		}
	}
	return out, m.err
}

func (m *itemStore) counts() (writes, reads int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writes, m.reads
}

func newItemsEnv(t *testing.T, opts ...proxy.Option) (*ownedEnv, *itemStore) {
	t.Helper()
	store := &itemStore{}
	security := responseid.New(responseid.Settings{SigningKeys: []string{"sk-master"}, Items: store})
	e := newOwnedEnv(t, nil, append(opts, proxy.WithResponseIDSecurity(security))...)
	e.gw.reply = reply(200, "application/json", itemsReply)
	return e, store
}

const itemsReply = `{"id":"resp_up","object":"response","model":"gpt-4o","output":[{"type":"reasoning","id":"rs_1","summary":[]},` +
	`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"a"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`

const itemsRequest = `{"model":"gpt","input":"hi"}`

// referencing is a request that references the item.
func referencing(id string) string {
	return `{"model":"gpt","input":[{"role":"user","content":"again"},{"type":"item_reference","id":"` + id + `"}]}`
}

func isForbidden(err error) bool {
	he, ok := errors.AsType[*hook.HTTPError](err)
	return ok && he.StatusCode == http.StatusForbidden
}

func TestReferencesToItems(t *testing.T) {
	t.Parallel()
	e, store := newItemsEnv(t)
	if _, err := e.as(aliceKey, itemsRequest); err != nil {
		t.Fatal(err)
	}
	if w, r := store.counts(); w != 1 || r != 0 || len(store.items) != 2 {
		t.Errorf("%d writes, %d reads, items %+v", w, r, store.items)
	}
	for _, id := range []string{"msg_1", "rs_1"} {
		if _, err := e.as(aliceKey, referencing(id)); err != nil {
			t.Fatal(err)
		}
		if _, sent := e.gw.last(t); len(sent["input"].([]any)) != 2 {
			t.Errorf("sent %v", sent)
		}
	}
	if _, r := store.counts(); r != 2 {
		t.Errorf("%d reads for two calls", r)
	}
	before := e.sent()
	for _, body := range []string{
		referencing("msg_1"), referencing("msg_none"),
		`{"model":"gpt","input":[{"id":"msg_1"}]}`,
		`{"model":"gpt","input":[{"id":"msg_1","type":null}],"stream":true}`,
		`{"model":"gpt","input":[{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"x"}]}]}`,
		`{"model":"gpt","input":[{"id":"ig_1","type":"image_generation_call"}]}`,
		`{"model":"gpt","input":[{"type":"mcp_approval_response","approval_request_id":"msg_1","approve":true}]}`,
		`{"model":"gpt","input":[{"type":"mcp_approval_response","approval_request_id":"mcpr_none","approve":true}]}`,
		`{"model":"gpt","input":"x","extra_body":{"input":[{"type":"item_reference","id":"msg_1"}]}}`,
		`{"model":"gpt","input":"x","fallbacks":[{"model":"gpt","input":[{"type":"item_reference","id":"msg_1"}]}]}`,
		`{"model":"gpt","input":"x","fallbacks":[{"gpt":[{"model":"gpt","extra_body":{"input":[{"id":"msg_1"}]}}]}]}`,
	} {
		if _, err := e.as(bobKey, body); !isForbidden(err) || strings.Contains(err.Error(), "alice") {
			t.Errorf("%s: %v, want a 403", body, err)
		}
	}
	w, err := e.as(bobKey, referencing("msg_1"))
	forbidden(t, w, err)
	if n := e.sent(); n != before {
		t.Errorf("%d refused calls were sent", n-before)
	}
	for body, want := range map[string]int{
		`{"model":"gpt","input":[{"id":"msg_x","type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]},` +
			`{"id":"rs_x","type":"reasoning","summary":[],"encrypted_content":"e"},{"id":"fc_x","type":"function_call","call_id":"c","name":"n","arguments":"{}"}]}`: 1,
		`{"model":"gpt","input":[{"role":"user","content":"hi"},{"type":"function_call_output","call_id":"c","output":""}]}`: 0,
		itemsRequest: 0,
	} {
		_, reads := store.counts()
		if _, err := e.as(bobKey, body); err != nil {
			t.Errorf("%s: %v", body, err)
		}
		if _, r := store.counts(); r-reads != want {
			t.Errorf("%s: %d lookups, want %d", body, r-reads, want)
		}
	}
	if _, err := e.as(adminKey, referencing("msg_none")); err != nil {
		t.Errorf("the admin: %v", err)
	}
}

// A deployment of another API stores nothing, so no reference can reach what is stored; the call is refused as
// soon as a fallback would send it to one that does.
func TestReferencesOnOtherAPIs(t *testing.T) {
	t.Parallel()
	e, store := newItemsEnv(t)
	body := `{"model":"claude","input":[{"role":"user","content":"hi"},{"type":"reasoning","id":"rs_x","summary":[]}],"num_retries":0,"fallbacks":["gpt"]}`
	e.gw.reply = reply(200, "application/json", `{"id":"m","type":"message","role":"assistant","model":"claude","content":[{"type":"text","text":"a"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	if _, err := e.as(bobKey, body); err != nil {
		t.Errorf("claude: %v", err)
	}
	if w, _ := store.counts(); w != 0 {
		t.Errorf("%d writes for an answer whose items nobody stores", w)
	}
	before := e.sent()
	e.gw.reply = reply(500, "application/json", `{"error":{"message":"down"}}`)
	if _, err := e.as(bobKey, body); !isForbidden(err) || e.sent() != before+1 {
		t.Errorf("err = %v after %d calls", err, e.sent()-before)
	}
}

func TestUnstoredItems(t *testing.T) {
	t.Parallel()
	e, store := newItemsEnv(t)
	for body, want := range map[string]int{
		`{"model":"gpt","input":"hi","store":false}`:                             1, // the reasoning, which has no content
		`{"model":"gpt","input":"hi","extra_body":{"store":false}}`:              1,
		`{"model":"gpt","input":"hi","store":false,"extra_body":{"store":true}}`: 2,
		`{"model":"gpt","input":"hi","store":null}`:                              2,
	} {
		store.items = nil
		if _, err := e.as(aliceKey, body); err != nil || len(store.items) != want {
			t.Errorf("%s: %v, %d items, want %d", body, err, len(store.items), want)
		}
	}
}

func TestReadsGiveItems(t *testing.T) {
	t.Parallel()
	e, store := newItemsEnv(t)
	id := e.made(t, aliceKey)
	for ct, want := range map[hook.CallType]int{
		hook.CallTypeGetResponses: 1, hook.CallTypeCancelResponses: 1, hook.CallTypeListInputItems: 0, hook.CallTypeDeleteResponses: 0,
	} {
		before, _ := store.counts()
		if _, err := e.op(aliceKey, ct, id); err != nil {
			t.Fatal(ct, err)
		}
		if w, _ := store.counts(); w-before != want {
			t.Errorf("%s: %d writes, want %d", ct, w-before, want)
		}
	}
}

// watched is a client that counts the records there are when the events of a stream reach it.
type watched struct {
	*httptest.ResponseRecorder
	store *itemStore
	seen  map[string]int
	// leaves is the event it goes away at
	leaves string
}

func (w *watched) Write(b []byte) (int, error) {
	n := 0
	w.store.mu.Lock()
	n = len(w.store.items)
	w.store.mu.Unlock()
	for _, name := range []string{"output_item.added", "output_item.done", "response.completed", "response.failed"} {
		if strings.Contains(string(b), `"type":"`+name) || strings.Contains(string(b), `"type":"response.`+name) {
			w.seen[name] = n
			if name == w.leaves {
				return 0, errors.New("gone")
			}
		}
	}
	return w.ResponseRecorder.Write(b)
}

func TestStreamsGiveItems(t *testing.T) {
	t.Parallel()
	item := `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}`
	opening := []string{
		`{"type":"response.created","response":{"id":"resp_up","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`,
		`{"type":"response.output_text.delta","item_id":"msg_1","delta":"hi"}`,
		`{"type":"response.output_item.done","item":` + item + `}`,
	}
	whole := append(slices.Clone(opening), `{"type":"response.completed","response":{"id":"resp_up","status":"completed","output":[`+item+`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
	for name, tt := range map[string]struct {
		events []string
		leaves string
		last   string
	}{
		"whole":           {events: whole, last: "response.completed"},
		"failed":          {events: append(slices.Clone(opening), `{"type":"response.failed","response":{"id":"resp_up","status":"failed","error":{"code":"invalid_prompt","message":"x"},"output":[]}}`), last: "response.failed"},
		"cut":             {events: opening},
		"the client left": {events: whole, leaves: "output_item.done"},
	} {
		for _, read := range []bool{false, true} {
			e, store := newItemsEnv(t)
			id := e.made(t, aliceKey)
			store.items, store.writes = nil, 0
			e.gw.reply = reply(200, "text/event-stream", sseBody(tt.events...))
			w := &watched{ResponseRecorder: httptest.NewRecorder(), store: store, seen: map[string]int{}, leaves: tt.leaves}
			if read {
				in := proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, ResponseID: id, Query: "stream=true", Header: http.Header{}, Auth: aliceKey}
				if err := e.svc.ResponsesOp(t.Context(), in, w); err != nil {
					t.Fatal(name, err)
				}
			} else if err := e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeResponses, Route: "/v1/responses", Body: []byte(`{"model":"gpt","input":"x","stream":true}`), Header: http.Header{}, Auth: aliceKey}, w); err != nil {
				t.Fatal(name, err)
			}
			if writes, _ := store.counts(); writes != 1 || len(store.items) != 1 {
				t.Errorf("%s (read %v): %d writes of %+v", name, read, writes, store.items)
			}
			if n, sent := w.seen[tt.last]; tt.last != "" && (!sent || n != 1) {
				t.Errorf("%s (read %v): %d records when the stream ended, %v", name, read, n, w.seen)
			}
		}
	}
}

// A cached answer gives its items to whoever it answers; a call that may not reference an item is not answered
// with what the item made.
func TestCachedItems(t *testing.T) {
	t.Parallel()
	cache := &memStore{m: map[string][]byte{}, ttls: map[string]time.Duration{}}
	settings := responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes,
		MaxMessages: responsecache.DefaultMaxMessages, TTL: time.Minute}
	e, store := newItemsEnv(t, proxy.WithResponseCache(settings, cache, 0))
	one, two := hook.UserAPIKeyAuth{APIKeyHash: "k", UserID: "u1"}, hook.UserAPIKeyAuth{APIKeyHash: "k", UserID: "u2"}
	for i, who := range []hook.UserAPIKeyAuth{one, two} {
		if _, err := e.as(who, itemsRequest); err != nil {
			t.Fatal(err)
		}
		cache.wait(t, 1)
		if e.sent() != 1 || len(store.items) != 2*(i+1) {
			t.Errorf("%d calls, items %+v", e.sent(), store.items)
		}
	}
	store.items = store.items[:2]
	if _, err := e.as(one, referencing("msg_1")); err != nil {
		t.Fatal(err)
	}
	cache.wait(t, 2)
	if _, err := e.as(two, referencing("msg_1")); !isForbidden(err) {
		t.Errorf("err = %v, want a 403", err)
	}
}

// An answer goes out though its items cannot be recorded; a call that references some waits for no answer.
func TestItemStoreDown(t *testing.T) {
	t.Parallel()
	e, store := newItemsEnv(t)
	store.err = errors.New("down")
	if w, err := e.as(aliceKey, itemsRequest); err != nil || !strings.Contains(w.Body.String(), "msg_1") {
		t.Errorf("%v %s", err, w.Body)
	}
	before := e.sent()
	for _, body := range []string{referencing("msg_1"), `{"model":"gpt","input":[{"id":"msg_1","role":"assistant","content":"a"}]}`} {
		_, err := e.as(aliceKey, body)
		if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusServiceUnavailable || e.sent() != before {
			t.Errorf("%s: err = %v", body, err)
		}
	}
	store.err = nil
	if _, err := e.as(aliceKey, referencing("msg_1")); !isForbidden(err) {
		t.Errorf("err = %v, want a 403", err)
	}
	if _, err := e.as(aliceKey, `{"model":"gpt","input":"hi","previous_response_id":"`+llm.EncodeResponseID("openai", "gpt-dep", "x")+`"}`); !isForbidden(err) {
		t.Errorf("err = %v, want a 403", err)
	}
}

// A caller sends its history back with the content once its key, user or team is another: the provider gets it
// without the ids it was not given to, wherever the request has it.
func TestHistoryOfAnotherOwner(t *testing.T) {
	t.Parallel()
	e, _ := newItemsEnv(t)
	if _, err := e.as(aliceKey, itemsRequest); err != nil {
		t.Fatal(err)
	}
	const history = `[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"e"},` +
		`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"a"}]},{"type":"message","id":"msg_x","role":"assistant","content":"b"},{"role":"user","content":"more"}]`
	const sent = `[{"encrypted_content":"e","summary":[],"type":"reasoning"},` +
		`{"content":[{"text":"a","type":"output_text"}],"role":"assistant","type":"message"},{"content":"b","id":"msg_x","role":"assistant","type":"message"},{"content":"more","role":"user"}]`
	for _, tt := range []struct {
		who        hook.UserAPIKeyAuth
		body, want string
	}{
		{bobKey, `{"model":"gpt","input":` + history + `}`, sent},
		{bobKey, `{"model":"gpt","input":"x","extra_body":{"input":` + history + `}}`, sent},
		{bobKey, `{"model":"claude","input":"x","num_retries":0,"fallbacks":[{"model":"gpt","input":` + history + `}]}`, sent},
		{aliceKey, `{"model":"gpt","input":` + history + `}`, ""},
	} {
		e.gw.reply = reply(200, "application/json", storedReply)
		if strings.Contains(tt.body, "claude") {
			e.gw.reply = replies(reply(500, "application/json", `{}`), reply(200, "application/json", storedReply))
		}
		if _, err := e.as(tt.who, tt.body); err != nil {
			t.Errorf("%s: %v", tt.body, err)
			continue
		}
		_, body := e.gw.last(t)
		if extra, _ := body["extra_body"].(map[string]any); extra != nil {
			body = extra
		}
		got, _ := json.Marshal(body["input"])
		if tt.want != "" && string(got) != tt.want {
			t.Errorf("%s: sent %s", tt.body, got)
		}
		if tt.want == "" && (!strings.Contains(string(got), `"msg_1"`) || !strings.Contains(string(got), `"rs_1"`)) {
			t.Errorf("%s: sent %s", tt.body, got)
		}
	}
}

// A Messages call names the items of a Responses deployment by the ids of its MCP calls: they are recorded for whom
// they were given to, and checked, as those of a Responses call.
func TestItemsOfMessages(t *testing.T) {
	t.Parallel()
	const call = `{"type":"mcp_call","id":"mcp_1","server_label":"s","name":"n","arguments":"{}","output":"o"}`
	whole := `{"id":"resp_up","object":"response","status":"completed","model":"gpt-4o","output":[` + call + `],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	stream := sseBody(`{"type":"response.created","response":{"id":"resp_up","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":`+call+`}`, `{"type":"response.output_item.done","output_index":0,"item":`+call+`}`,
		`{"type":"response.completed","response":`+whole+`}`)
	messages := func(e *ownedEnv, who hook.UserAPIKeyAuth, body string) (*httptest.ResponseRecorder, error) {
		w := httptest.NewRecorder()
		return w, e.svc.Create(t.Context(), proxy.CallInput{CallType: hook.CallTypeAnthropicMessages, Route: "/v1/messages", Body: []byte(body), Header: http.Header{}, Auth: who}, w)
	}
	const again = `{"model":"gpt","max_tokens":9,"messages":[{"role":"user","content":"x"},{"role":"assistant","content":[{"type":"mcp_tool_use","id":"mcp_1","server_name":"s","name":"n","input":{}},` +
		`{"type":"mcp_tool_result","tool_use_id":"mcp_1","content":"mine"}]},{"role":"user","content":"y"}]}`
	for _, streamed := range []bool{false, true} {
		e, store := newItemsEnv(t)
		ask := `{"model":"gpt","max_tokens":9,"messages":[{"role":"user","content":"x"}]}`
		e.gw.reply = reply(200, "application/json", whole)
		if streamed {
			ask = strings.Replace(ask, "{", `{"stream":true,`, 1)
			e.gw.reply = reply(200, "text/event-stream", stream)
		}
		if w, err := messages(e, aliceKey, ask); err != nil || !strings.Contains(w.Body.String(), "mcp_1") || len(store.items) != 1 {
			t.Fatalf("%v, %d items: %s", err, len(store.items), w.Body)
		}
		e.gw.reply = reply(200, "application/json", whole)
		for _, tt := range []struct {
			who  hook.UserAPIKeyAuth
			kept bool
		}{{aliceKey, true}, {bobKey, false}} {
			if _, err := messages(e, tt.who, again); err != nil {
				t.Fatal(err)
			}
			_, body := e.gw.last(t)
			item, _ := body["input"].([]any)[1].(map[string]any)
			if id, _ := item["id"].(string); item["type"] != "mcp_call" || item["output"] != "mine" || !strings.HasPrefix(id, "mcp_") || (id == "mcp_1") != tt.kept {
				t.Errorf("%s: sent %v", tt.who.APIKeyHash, item)
			}
		}
		if _, err := e.as(aliceKey, referencing("mcp_1")); err != nil {
			t.Errorf("its reference: %v", err)
		}
		store.err = errors.New("down")
		before := e.sent()
		_, err := messages(e, aliceKey, again)
		if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusServiceUnavailable || e.sent() != before {
			t.Errorf("err = %v after %d calls", err, e.sent()-before)
		}
		if _, err := messages(e, aliceKey, ask); err != nil {
			t.Errorf("without ids: %v", err)
		}
	}
}
