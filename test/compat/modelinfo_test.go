//go:build compat

package compat_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestModelInfoLookups lists models whose info LiteLLM's get_model_info asks their servers for:
// ollama's (POST /api/show) of a model the cost map has not got, lemonade's (GET /models/{model}) of
// any, as litellmModels' and meteorModels' environment points them at their upstream. The answers
// are cached: a second listing asks only of the models whose answer could not be read (which are
// not cached), and once a minute has passed, of those whose server failed too.
func TestModelInfoLookups(t *testing.T) {
	t.Parallel()
	pr := pair{litellmModels, meteorModels}
	listing := clientRequest{Method: http.MethodGet, Path: "/v1/models"}
	show := func(model, body string) reply {
		return reply{Path: "/ollama/api/show", Model: model, Status: http.StatusOK, ContentType: "application/json", Body: body}
	}
	lemonade := func(model, body string) reply {
		return reply{Path: "/lemonade/api/v1/models/" + model, Status: http.StatusOK, ContentType: "application/json", Body: body}
	}
	unread := []reply{
		show("mi-null", `{"model_info":null}`),
		lemonade("lm-list", `[1,2]`),
	}
	failed := []reply{
		{Path: "/ollama/api/show", Model: "mi-down", Status: http.StatusInternalServerError, ContentType: "application/json", Body: `{"error":"down"}`},
		lemonade("lm-notjson", `not json`),
	}
	first := append(append([]reply{
		show("mi-ctx", `{"modelfile":"FROM llama","model_info":{"general.architecture":"llama","llama.context_length":8192,"llama.embedding_length":4096},"template":"{{ .Prompt }}"}`),
		show("mi-big", `{"model_info":{"x.context_length":100000000000000000000000000}}`),
		show("mi-str", `{"model_info":{"x.context_length":" ١٢_3 "}}`),
		show("mi-float", `{"model_info":{"x.context_length":8192.9}}`),
		{Path: "/ollama/api/show", Model: "mi-gzip", Status: http.StatusOK, ContentType: "application/json",
			Header: map[string]string{"Content-Encoding": "gzip"}, Body: gzipped(`{"model_info":{"g.context_length":2048}}`)},
		{Path: "/ollama/api/show", Model: "mi-307", Status: http.StatusTemporaryRedirect, Header: map[string]string{"Location": "/ollama/moved/api/show"}},
		{Path: "/ollama/moved/api/show", Model: "mi-307", Status: http.StatusOK, ContentType: "application/json", Body: `{"model_info":{"r.context_length":1111}}`},
		{Path: "/ollama/api/show", Model: "mi-303", Status: http.StatusSeeOther, Header: map[string]string{"Location": "/ollama/seen"}},
		{Path: "/ollama/seen", Status: http.StatusOK, ContentType: "application/json", Body: `{"model_info":{"s.context_length":3333}}`},
		show("mi-base", `{"model_info":{"b.context_length":4444}}`),
		lemonade("Gemma-3-4b-it-GGUF", `{"recipe_options":{"ctx_size":"4096"},"max_output_tokens":1024}`),
		lemonade("lm a/b", `{"max_input_tokens":"7_000"}`),
		lemonade("lm-entry", `{"provider_specific_entry":{"max_context_window":5000,"x":1},"max_output_tokens":"300"}`),
		lemonade("lm-base", `{"context_window":6000}`),
	}, unread...), failed...)
	steps := []struct {
		name    string
		wait    time.Duration
		replies []reply
	}{
		{name: "first", replies: first},
		{name: "cached", replies: append(append([]reply(nil), unread...), failed...)},
		// FAILED_MODEL_INFO_LOOKUP_RETRY_SECONDS after the failures, their servers are asked again
		{name: "retried", wait: 61 * time.Second, replies: append(append([]reply(nil), unread...), failed...)},
	}
	for _, s := range steps {
		time.Sleep(s.wait)
		t.Run(s.name, func(t *testing.T) {
			c := compatCase{name: s.name, req: listing, replies: s.replies}
			want, got := onBoth(pr.litellm, pr.meteor, func(p *proxy) map[string]any {
				snap := snapshot(t, p, c)
				if snap != nil {
					snap["wire"] = wire(p)
				}
				return snap
			})
			if want == nil || got == nil {
				return
			}
			if len(want["upstream"].([]any)) == 0 && s.name != "cached" {
				t.Errorf("litellm asked no server")
			}
			if diffs := allowedKnown(t.Name(), diffJSON("$", want, got)); len(diffs) > 0 {
				w, _ := json.Marshal(want)
				g, _ := json.Marshal(got)
				t.Errorf("%d differences (litellm vs meteor-llm):\n%s\nlitellm %s\nmeteor  %s", len(diffs), strings.Join(diffs, "\n"), w, g)
			}
		})
	}
}

// wire is what the snapshot does not compare of each request p's upstream got: its target as sent,
// and the headers httpx sends of itself (the encodings it accepts, the Host it names).
func wire(p *proxy) []any {
	host := strings.TrimPrefix(p.upstream.srv.URL, "http://")
	var out []any
	for _, r := range p.upstream.requests() {
		out = append(out, map[string]any{
			"target":          r.Target,
			"accept":          r.Header.Get("Accept"),
			"accept-encoding": r.Header.Get("Accept-Encoding"),
			"host":            strings.ReplaceAll(r.Host, host, "<upstream>"),
			"content-length":  r.Header.Get("Content-Length"),
		})
	}
	return out
}

func gzipped(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}
