package cost

import (
	"context"
	"errors"
	"math"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

// fakeServers answers each request with reply and records it.
type fakeServers struct {
	reply func(ServerRequest) (ServerResponse, error)
	got   []ServerRequest
}

func (f *fakeServers) Send(_ context.Context, req ServerRequest) (ServerResponse, error) {
	f.got = append(f.got, req)
	if f.reply == nil {
		return ServerResponse{}, errors.New("refused")
	}
	return f.reply(req)
}

func answer(body string) func(ServerRequest) (ServerResponse, error) {
	return func(ServerRequest) (ServerResponse, error) {
		return ServerResponse{StatusCode: http.StatusOK, Body: []byte(body)}, nil
	}
}

// The servers get_model_info asks without OLLAMA_API_BASE and LEMONADE_API_BASE, and what it asks
// them (OllamaModelInfo._look_up_runtime_model_info, LemonadeChatConfig.look_up_model_info).
func TestDefaultServers(t *testing.T) {
	f := &fakeServers{}
	c := DefaultCatalog().WithServers(f, ServerSettings{CacheSize: DefaultCacheSize})
	for _, model := range []string{"ollama/foo", "ollama_chat/bar", "lemonade/a b", "ollama/llama3"} {
		info, ok := c.Lookup(model)
		if !ok {
			t.Errorf("%s: not found", model)
		}
		if model == "ollama/llama3" {
			// the cost map has it: no server is asked
			if info.MaxInputTokens == nil {
				t.Errorf("%s: %+v", model, info)
			}
			continue
		}
		if info.Mode != "chat" || info.MaxInputTokens != nil || info.MaxOutputTokens != nil {
			t.Errorf("%s: %+v, want chat with no window (the server is down)", model, info)
		}
	}
	want := []ServerRequest{
		{Method: http.MethodPost, URL: "http://localhost:11434/api/show", Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"name":"foo"}`)},
		{Method: http.MethodPost, URL: "http://localhost:11434/api/show", Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"name":"bar"}`)},
		{Method: http.MethodGet, URL: "http://localhost:8000/api/v1/models/a%20b", Header: http.Header{}},
	}
	if len(f.got) != len(want) {
		t.Fatalf("got %d requests, want %d: %+v", len(f.got), len(want), f.got)
	}
	for i, w := range want {
		g := f.got[i]
		if g.Method != w.Method || g.URL != w.URL || string(g.Body) != string(w.Body) || len(g.Header) != len(w.Header) || g.Header.Get("Content-Type") != w.Header.Get("Content-Type") {
			t.Errorf("request %d: %+v, want %+v", i, g, w)
		}
	}
}

// get_model_info's cache (VersionCached): an answer is kept (an lru_cache of
// DEFAULT_MAX_LRU_CACHE_SIZE), a failed server's default for FAILED_MODEL_INFO_LOOKUP_RETRY_SECONDS
// (the CacheSize latest), an answer it could not read not at all.
func TestLookupCache(t *testing.T) {
	now := time.Unix(1000, 0)
	failing := map[string]bool{}
	f := &fakeServers{reply: func(r ServerRequest) (ServerResponse, error) {
		switch {
		case strings.Contains(string(r.Body), "unread"):
			return ServerResponse{StatusCode: http.StatusOK, Body: []byte("[]")}, nil
		case failing[string(r.Body)]:
			return ServerResponse{StatusCode: http.StatusInternalServerError}, nil
		}
		return ServerResponse{StatusCode: http.StatusOK, Body: []byte(`{"model_info":{"x.context_length":8}}`)}, nil
	}}
	c := DefaultCatalog().WithServers(f, ServerSettings{CacheSize: 2})
	c.cache.now = func() time.Time { return now }
	asks := func(models ...string) int {
		before := len(f.got)
		for _, m := range models {
			c.Lookup(m)
		}
		return len(f.got) - before
	}
	if n := asks("ollama/a", "ollama/a", "ollama/b", "ollama/a"); n != 2 {
		t.Errorf("answers: %d asked, want 2", n)
	}
	// a third answer drops the least recently used (b)
	if n := asks("ollama/c", "ollama/a", "ollama/b"); n != 2 {
		t.Errorf("after an eviction: %d asked, want 2 (c, then b again)", n)
	}
	if n := asks("ollama/unread", "ollama/unread"); n != 2 {
		t.Errorf("an answer not read: %d asked, want 2", n)
	}
	failing[`{"name":"down"}`] = true
	if n := asks("ollama/down", "ollama/down"); n != 1 {
		t.Errorf("a failure: %d asked, want 1", n)
	}
	now = now.Add(59 * time.Second)
	if n := asks("ollama/down"); n != 0 {
		t.Errorf("a failure 59s on: %d asked, want 0", n)
	}
	now = now.Add(time.Second)
	if n := asks("ollama/down"); n != 1 {
		t.Errorf("a failure 60s on: %d asked, want 1", n)
	}
	// the failures kept are the CacheSize latest
	failing[`{"name":"down2"}`], failing[`{"name":"down3"}`] = true, true
	if n := asks("ollama/down2", "ollama/down3", "ollama/down2", "ollama/down"); n != 3 {
		t.Errorf("failures past the size: %d asked, want 3", n)
	}
	// a server that answers once its failure is past answers from then on
	delete(failing, `{"name":"down3"}`)
	now = now.Add(time.Minute)
	if n := asks("ollama/down3", "ollama/down3"); n != 1 {
		t.Errorf("a failure that answers: %d asked, want 1", n)
	}
	// no cache at all for a size of 0 or less
	z := DefaultCatalog().WithServers(f, ServerSettings{CacheSize: 0})
	before := len(f.got)
	z.Lookup("ollama/a")
	z.Lookup("ollama/a")
	failing[`{"name":"zdown"}`] = true
	z.Lookup("ollama/zdown")
	z.Lookup("ollama/zdown")
	if n := len(f.got) - before; n != 4 {
		t.Errorf("size 0: %d asked, want 4", n)
	}
}

// How deep a server's answer may nest: as LiteLLM's /v1/models parses it, two levels less for a
// deployment's model than for the listed name.
func TestLookupDepth(t *testing.T) {
	nested := func(depth int) string {
		return `{"model_info":{"x.context_length":1},"x":` + strings.Repeat("[", depth-1) + strings.Repeat("]", depth-1) + "}"
	}
	for _, tc := range []struct {
		depth, limit int
		ok           bool
	}{{9979, listedJSONDepth, true}, {9980, listedJSONDepth, false}, {9977, deploymentJSONDepth, true}, {9978, deploymentJSONDepth, false}} {
		c := DefaultCatalog().WithServers(&fakeServers{reply: answer(nested(tc.depth))}, ServerSettings{CacheSize: 1})
		_, ok := c.cachedLookup("ollama/deep", tc.limit)
		if ok != tc.ok {
			t.Errorf("depth %d at %d: found %v, want %v", tc.depth, tc.limit, ok, tc.ok)
		}
	}
}

// get_llm_provider refuses an OLLAMA_API_BASE that reads as True: an ollama model has no provider,
// and no server is asked.
func TestOllamaAPIBaseTrue(t *testing.T) {
	f := &fakeServers{reply: answer(`{"model_info":{"x.context_length":8}}`)}
	c := DefaultCatalog().WithServers(f, ServerSettings{OllamaAPIBaseTrue: true, CacheSize: 1})
	if info, ok := c.Lookup("ollama/x"); ok || len(f.got) != 0 {
		t.Errorf("ollama/x: %+v %v, %d asked", info, ok, len(f.got))
	}
	if _, ok := c.Lookup("ollama_chat/x"); !ok || len(f.got) != 1 {
		t.Errorf("ollama_chat/x: %v, %d asked", ok, len(f.got))
	}
}

// Python's int(str), as LiteLLM's interpreter answers.
func TestPythonInt(t *testing.T) {
	for in, want := range map[string]string{
		" 12 ": "12", "+5": "5", "-0": "0", "1_000": "1000", "_1": "", "1__0": "", "١٢": "12", "𝟗": "9",
		"\u00a07\u3000": "7", "7\x00": "", "0x10": "", "": "", "12.0": "", "\x1c5": "", "5\u0085": "5",
		strings.Repeat("1", 4300): strings.Repeat("1", 4300), strings.Repeat("1", 4301): "",
	} {
		n, ok := PythonInt(in)
		got := ""
		if ok {
			got = n.String()
		}
		if got != want {
			t.Errorf("int(%q) = %q, want %q", in, got, want)
		}
	}
}

// Python's float(str), as LiteLLM's interpreter answers.
func TestPythonFloat(t *testing.T) {
	for in, want := range map[string]float64{
		"1_0.5": 10.5, "1e1_0": 1e10, ".5": 0.5, "5.": 5, "+inf": math.Inf(1), "-Infinity": math.Inf(-1),
		"1e400": math.Inf(1), "٣.٥": 3.5, " 7 ": 7,
	} {
		if got, ok := PythonFloat(in); !ok || got != want {
			t.Errorf("float(%q) = %v %v, want %v", in, got, ok, want)
		}
	}
	if f, ok := PythonFloat("nAn"); !ok || !math.IsNaN(f) {
		t.Errorf("float(nAn) = %v %v", f, ok)
	}
	for _, in := range []string{"1._5", ".", "e5", "+-1", "0x10", "1_", "infinit", ""} {
		if f, ok := PythonFloat(in); ok {
			t.Errorf("float(%q) = %v, want an error", in, f)
		}
	}
}

// json.loads as Python reads a body.
func TestPyLoads(t *testing.T) {
	v, err := pyLoads([]byte(`{"b":1,"a":NaN,"b":100000000000000000000000000,"c":[-Infinity,1e400,"\ud800x"]}`), 10)
	if err != nil {
		t.Fatal(err)
	}
	d := v.(*pyDict)
	if strings.Join(d.keys, ",") != "b,a,c" {
		t.Errorf("keys %v", d.keys)
	}
	if b := d.vals["b"].(*big.Int); b.String() != "100000000000000000000000000" {
		t.Errorf("b = %v", b)
	}
	if a := d.vals["a"].(float64); !math.IsNaN(a) {
		t.Errorf("a = %v", a)
	}
	c := d.vals["c"].([]any)
	if c[0].(float64) != math.Inf(-1) || c[1].(float64) != math.Inf(1) || c[2].(string) != "\xed\xa0\x80x" {
		t.Errorf("c = %v", c)
	}
	for _, body := range []string{"[[1]]", `{"a":1} x`, `{'a':1}`, "", "01", `"\x01"`, "[1,]", "-"} {
		if _, err := pyLoads([]byte(body), 1); err == nil {
			t.Errorf("%q read", body)
		}
	}
	// the encoding is detected
	utf16 := []byte{0xff, 0xfe, '[', 0, '7', 0, ']', 0}
	if v, err := pyLoads(utf16, 5); err != nil || v.([]any)[0].(*big.Int).Int64() != 7 {
		t.Errorf("UTF-16: %v %v", v, err)
	}
}
