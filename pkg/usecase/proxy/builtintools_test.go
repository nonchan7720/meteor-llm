package proxy_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

const (
	searchTool = `{"type":"web_search","user_location":{"city":"Tokyo","type":"approximate"}}`
	filesTool  = `{"type":"file_search","vector_store_ids":["vs_1"]}`
	bothTools  = `{"web_search_options":` + searchTool + `,"file_search":` + filesTool + `}`
	noTools    = `{"web_search_options":null,"file_search":null}`
)

// asks are the fields that ask "hi" of each API.
var asks = map[hook.CallType]string{
	hook.CallTypeResponses:         `"input":"hi"`,
	hook.CallTypeAnthropicMessages: `"max_tokens":9,"messages":[{"role":"user","content":"hi"}]`,
	hook.CallTypeCompletion:        `"messages":[{"role":"user","content":"hi"}]`,
}

func builtInTools(t *testing.T, ev *callback.LogEvent) string {
	t.Helper()
	b, err := json.Marshal(ev.Payload.BuiltInToolsParams)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sameObject(t *testing.T, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("logged %s, want %s", got, want)
	}
}

// Every call is logged with the built-in tools its client asked for, whatever its provider was sent of them, whether
// it is a stream, fails, or is refused by a guardrail; a call refused for its key with none.
func TestLogsBuiltInTools(t *testing.T) {
	t.Parallel()
	blocks := &guard{base: guardrail.Base{Name: "g", Mode: guardrail.Mode{guardrail.PreCall}}, apply: func(in guardrail.Inputs, _ guardrail.InputType) (guardrail.Inputs, error) {
		return in, &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "no"}
	}}
	for ct, ask := range asks {
		for _, model := range []string{"gpt", "claude", "bedrock-nova"} {
			if ct == hook.CallTypeCompletion && model == "claude" {
				continue // not served yet
			}
			for name, fields := range map[string]string{
				"plain": "", "stream": `,"stream":true`, "failed": "",
				"blocked": `,"guardrails":["g"]`, "dropped": `,"drop_params":true`,
			} {
				t.Run(string(ct)+"/"+model+"/"+name, func(t *testing.T) {
					t.Parallel()
					e := newEnv(t, blocks)
					e.gw.reply = translatedReply
					said := ask
					if name == "failed" {
						said = strings.Replace(ask, `"hi"`, `"please fail"`, 1)
					}
					_, _ = e.create(t, ct, `{"model":"`+model+`",`+said+fields+`,"tools":[`+searchTool+`,`+filesTool+`]}`)
					e.flush(t)
					events := append(e.rec.successes, e.rec.failures...)
					if len(events) != 1 {
						t.Fatalf("%d logs", len(events))
					}
					sameObject(t, builtInTools(t, events[0]), bothTools)
				})
			}
		}
		t.Run(string(ct)+"/refused", func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			_ = e.svc.Refuse(t.Context(), proxy.CallInput{CallType: ct, Body: []byte(`{"model":"gpt",` + ask + `,"tools":[` + searchTool + `]}`)},
				httptest.NewRecorder(), &hook.ProxyError{StatusCode: http.StatusUnauthorized, Message: "no"})
			e.flush(t)
			sameObject(t, builtInTools(t, e.rec.failures[0]), noTools)
		})
	}
}

// What an auto router's tier or a fallback sets over the request is not what the client asked for.
func TestLogsNoBuiltInToolsOfATier(t *testing.T) {
	t.Parallel()
	tools := map[string]any{"web_search_options": map[string]any{"from": "tier"}, "tools": []any{map[string]any{"type": "web_search", "from": "tier"}}}
	fallback := maps.Clone(tools)
	fallback["model"] = "med"
	for _, own := range []bool{false, true} {
		e := pinnedEnv(t, downThen("application/json", chatAnswer), []any{map[string]any{"big": []any{fallback}}})
		body, want := `{"model":"smart",`+asks[hook.CallTypeCompletion], noTools
		if own {
			body, want = body+`,"tools":[`+searchTool+`,`+filesTool+`]`, bothTools
		}
		if _, err := e.create(t, hook.CallTypeCompletion, body+"}"); err != nil {
			t.Fatal(err)
		}
		e.flush(t)
		if len(e.rec.successes) != 1 || len(e.rec.failures) != 1 {
			t.Fatalf("%d successes, %d failures", len(e.rec.successes), len(e.rec.failures))
		}
		for _, ev := range append(e.rec.successes, e.rec.failures...) {
			sameObject(t, builtInTools(t, ev), want)
		}
	}
}

// A call served from the cache is logged with the tools it asked for too.
func TestLogsBuiltInToolsOfACacheHit(t *testing.T) {
	t.Parallel()
	e := newCacheEnv(t, 0)
	body := `{"model":"gpt","input":"hello","tools":[` + searchTool + `,` + filesTool + `]}`
	e.call(t, "key-a", body, nil)
	e.store.wait(t, 1)
	e.call(t, "key-a", body, nil)
	e.flush(t)
	if len(e.rec.successes) != 2 || e.rec.successes[1].Payload.CacheHit == nil || !*e.rec.successes[1].Payload.CacheHit {
		t.Fatalf("%d successes, the second no hit", len(e.rec.successes))
	}
	for _, ev := range e.rec.successes {
		sameObject(t, builtInTools(t, ev), bothTools)
	}
}
