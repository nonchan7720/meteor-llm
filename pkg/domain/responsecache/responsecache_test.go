package responsecache_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/responsecache"
)

func settings() responsecache.Settings {
	return responsecache.Settings{Mode: responsecache.ModeDefaultOn, CallTypes: responsecache.DefaultCallTypes,
		MaxMessages: responsecache.DefaultMaxMessages}
}

func TestReadControls(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		body   map[string]any
		header string
		want   responsecache.Controls
	}{
		{name: "none", body: map[string]any{}, want: responsecache.Controls{MaxAge: -1}},
		{name: "header", body: map[string]any{}, header: "No-Cache, no-store, max-age=0",
			want: responsecache.Controls{NoCache: true, NoStore: true, MaxAge: -1}},
		{name: "body over header", header: "no-cache",
			body: map[string]any{"cache": map[string]any{"no-cache": false}}, want: responsecache.Controls{MaxAge: -1}},
		{name: "every control", body: map[string]any{"caching": false, "cache": map[string]any{
			"no-cache": true, "no-store": true, "ttl": json.Number("5"), "s-maxage": "10", "namespace": "ns1", "use-cache": true,
		}}, want: responsecache.Controls{NoCache: true, NoStore: true, TTL: 5 * time.Second, MaxAge: 10 * time.Second,
			Namespace: "ns1", UseCache: true, NoCaching: true}},
		{name: "s-max-age wins", body: map[string]any{"cache": map[string]any{"s-maxage": 10.0, "s-max-age": 2.0}},
			want: responsecache.Controls{MaxAge: 2 * time.Second}},
		{name: "a ttl that is not positive", body: map[string]any{"cache": map[string]any{"ttl": -3.0, "use-cache": "yes"}},
			want: responsecache.Controls{MaxAge: -1}},
	}
	for _, c := range cases {
		h := http.Header{}
		if c.header != "" {
			h.Set("Cache-Control", c.header)
		}
		if got := responsecache.ReadControls(c.body, h); got != c.want {
			t.Errorf("%s: ReadControls = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestReadsAndStores(t *testing.T) {
	t.Parallel()
	msgs := func(n int) map[string]any {
		m := make([]any, n)
		for i := range m {
			m[i] = map[string]any{"role": "user", "content": "hi"}
		}
		return map[string]any{"messages": m}
	}
	off := settings()
	off.Mode = responsecache.ModeDefaultOff
	onlyMessages := settings()
	onlyMessages.CallTypes = []string{"anthropic_messages", "responses"}
	cases := []struct {
		name          string
		s             responsecache.Settings
		ct            hook.CallType
		body          map[string]any
		c             responsecache.Controls
		reads, stores bool
	}{
		{"chat", settings(), hook.CallTypeCompletion, msgs(1), responsecache.Controls{}, true, true},
		{"four messages", settings(), hook.CallTypeAnthropicMessages, msgs(4), responsecache.Controls{}, true, true},
		{"five messages", settings(), hook.CallTypeAnthropicMessages, msgs(5), responsecache.Controls{}, false, false},
		{"no-cache stores", settings(), hook.CallTypeCompletion, msgs(1), responsecache.Controls{NoCache: true}, false, true},
		{"caching false stores", settings(), hook.CallTypeCompletion, msgs(1), responsecache.Controls{NoCaching: true}, false, true},
		{"no-store reads", settings(), hook.CallTypeCompletion, msgs(1), responsecache.Controls{NoStore: true}, true, false},
		{"default off", off, hook.CallTypeCompletion, msgs(1), responsecache.Controls{}, false, false},
		{"default off opted in", off, hook.CallTypeCompletion, msgs(1), responsecache.Controls{UseCache: true}, true, true},
		{"responses by its other name", onlyMessages, hook.CallTypeResponses, map[string]any{"input": "x"}, responsecache.Controls{}, true, true},
		{"chat not listed", onlyMessages, hook.CallTypeCompletion, msgs(1), responsecache.Controls{}, false, false},
		{"not a create call", settings(), hook.CallTypeGetResponses, map[string]any{}, responsecache.Controls{}, false, false},
	}
	for _, c := range cases {
		if got := c.s.Reads(c.ct, c.body, c.c); got != c.reads {
			t.Errorf("%s: Reads = %v, want %v", c.name, got, c.reads)
		}
		if got := c.s.Stores(c.ct, c.body, c.c); got != c.stores {
			t.Errorf("%s: Stores = %v, want %v", c.name, got, c.stores)
		}
	}
}

func TestMessageCount(t *testing.T) {
	t.Parallel()
	input := []any{
		map[string]any{"role": "user", "content": "a"},
		map[string]any{"type": "function_call_output", "output": "x"},
		map[string]any{"type": "text", "text": "t"},
		map[string]any{"type": "file", "file_id": "f"},
		"loose",
	}
	if got := responsecache.MessageCount(map[string]any{"input": input}); got != 2 {
		t.Errorf("MessageCount(input) = %d, want 2", got)
	}
	if got := responsecache.MessageCount(map[string]any{"input": "hello"}); got != 0 {
		t.Errorf("MessageCount(string input) = %d, want 0", got)
	}
}

func TestEntryFresh(t *testing.T) {
	t.Parallel()
	stored := time.Unix(1_700_000_000, 500_000_000)
	e := responsecache.NewEntry(stored, json.RawMessage(`{}`))
	if !e.Fresh(stored.Add(time.Hour), -1) {
		t.Error("an entry is fresh to a request without s-maxage")
	}
	if !e.Fresh(stored.Add(time.Second), time.Second) || e.Fresh(stored.Add(1001*time.Millisecond), time.Second) {
		t.Error("s-maxage 1: fresh for one second")
	}
}

func TestKeyIsTheVirtualKeys(t *testing.T) {
	t.Parallel()
	const request = "ea902ff5be8a349bbc3919db2b31b53bdb273e9d12515ca4466e07c7265c24d8"
	a, b := responsecache.EntryKey("", "hash-a", request), responsecache.EntryKey("", "hash-b", request)
	if a == b {
		t.Fatal("two virtual keys share an entry")
	}
	if got := responsecache.EntryKey("ns", "hash-a", request); got != "ns:"+a {
		t.Errorf("Key with a namespace = %q, want %q", got, "ns:"+a)
	}
}
