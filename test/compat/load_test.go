//go:build compat

package compat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// loadCase is requests sent while others are in flight: each starts at its offset from the first.
type loadCase struct {
	name    string
	reqs    []timedRequest
	replies []reply
	// sequential sends each request once the one before it was answered (and its offset passed).
	sequential bool
	// unordered is how many of the first calls may go to the deployments in any order: they are
	// compared sorted.
	unordered int
	// sameMinute runs the case within one minute of the clock, for limits counted by the minute.
	sameMinute bool
}

type timedRequest struct {
	at  time.Duration
	req clientRequest
	// leaves, when set, is how long after it was sent the client goes away.
	leaves time.Duration
}

// outcome is what is compared of each response of a load case: how the router served it.
type outcome struct {
	Status     int    `json:"status"`
	ModelID    string `json:"model_id,omitempty"`
	Retries    string `json:"retries,omitempty"`
	RetryAfter string `json:"retry_after,omitempty"`
	// ProviderRetryAfter is the wait LiteLLM's own rate limit errors ask for as a provider's.
	ProviderRetryAfter string `json:"provider_retry_after,omitempty"`
	Type               string `json:"type,omitempty"`
	Code               string `json:"code,omitempty"`
	// Limits are the x-ratelimit-* headers of the limits of requests and tokens: meteor-llm supports no
	// itpm and otpm, whose headers LiteLLM names input-tokens and output-tokens. They depend on the minute's calls so far, so only
	// TestRouterWideUsage, which starts each case from none, compares them (see TestLimitHeaders).
	Limits map[string]string `json:"-"`
}

// runLoad sends the case's requests to p and returns how each was served, in the order they were
// sent, and the models the upstream was called for.
func runLoad(t *testing.T, p *proxy, c loadCase) ([]outcome, []string) {
	t.Helper()
	p.upstream.script(c.replies...)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out := make([]outcome, len(c.reqs))
	if c.sameMinute {
		if now := time.Now(); now.Second() > 45 {
			time.Sleep(now.Truncate(time.Minute).Add(time.Minute + time.Second).Sub(now))
		}
	}
	var wg sync.WaitGroup
	start := time.Now()
	for i, r := range c.reqs {
		time.Sleep(time.Until(start.Add(r.at)))
		if c.sequential {
			wg.Wait()
			// the proxy may count the call done just after it answered
			time.Sleep(300 * time.Millisecond)
		}
		wg.Go(func() {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			if r.leaves > 0 {
				defer time.AfterFunc(r.leaves, cancel).Stop()
			}
			resp, err := p.do(ctx, r.req)
			if r.leaves > 0 {
				return
			}
			if err != nil {
				t.Errorf("%s request %d: %v", p.name, i, err)
				return
			}
			o := outcome{
				Status:     resp.Status,
				Retries:    resp.Header.Get("x-litellm-attempted-retries"),
				RetryAfter: resp.Header.Get("retry-after"),

				ProviderRetryAfter: resp.Header.Get("llm_provider-retry-after"),
				Limits:             map[string]string{},
			}
			for _, name := range []string{"limit-requests", "remaining-requests", "limit-tokens", "remaining-tokens"} {
				if v := resp.Header.Get("x-ratelimit-" + name); v != "" {
					o.Limits[name] = v
				}
			}
			if resp.Status == http.StatusOK {
				o.ModelID = resp.Header.Get("x-litellm-model-id")
			}
			var e struct {
				Error struct {
					Type string `json:"type"`
					Code any    `json:"code"`
				} `json:"error"`
			}
			if resp.Status != http.StatusOK && json.Unmarshal(resp.Body, &e) == nil {
				o.Type = e.Error.Type
				if e.Error.Code != nil {
					b, _ := json.Marshal(e.Error.Code)
					o.Code = strings.Trim(string(b), `"`)
				}
			}
			out[i] = o
		})
	}
	wg.Wait()
	var models []string
	for _, r := range p.upstream.requests() {
		var b struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(r.Body, &b)
		models = append(models, b.Model)
	}
	if n := min(c.unordered, len(out), len(models)); n > 0 {
		slices.SortFunc(out[:n], func(a, b outcome) int { return strings.Compare(a.ModelID, b.ModelID) })
		slices.Sort(models[:n])
	}
	return out, models
}

// TestLateLogs checks that a case gets the payloads of its own calls and none of those the calls before
// it (such as TestRouterLoad's, whose logs are not compared) log once it began.
func TestLateLogs(t *testing.T) {
	t.Parallel()
	p := newProxy("late", "")
	defer p.close()
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n++
		w.Header().Set("x-litellm-call-id", fmt.Sprintf("call-%d", n))
	}))
	defer srv.Close()
	p.url = srv.URL
	call := func() float64 {
		started := float64(time.Now().UnixNano()) / 1e9
		if _, err := p.do(t.Context(), clientRequest{Path: "/v1/responses", Body: `{}`}); err != nil {
			t.Fatal(err)
		}
		return started
	}
	logged := func(id any, started float64) {
		b, _ := json.Marshal([]map[string]any{{"litellm_call_id": id, "startTime": started}})
		resp, err := http.Post(p.logs.srv.URL, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	p.logs.reset()
	before := call()
	p.logs.reset()
	logged("call-1", before)
	logged("unnamed-1", before) // a call whose client left before its answer
	now := call()
	// the id counts, whatever the start of the call says
	logged("call-1", now)
	logged("call-2", before)
	logged("call-2", now)
	logged("unnamed-2", now) // the call's own to an auto router's classifier
	logged(nil, now)
	var got []any
	for _, l := range p.logs.wait(4, time.Second) {
		got = append(got, l["litellm_call_id"])
	}
	if want := []any{"call-2", "call-2", "unnamed-2", nil}; !slices.Equal(got, want) {
		t.Errorf("the case got the payloads of %v, want %v", got, want)
	}
}

// TestRouterLoad compares how the router spreads calls: least-busy and the deployments'
// max_parallel_requests for calls that overlap, latency- and usage-based routing for calls in turn.
func TestRouterLoad(t *testing.T) {
	pr := mainPair(t)
	const delay = 1500 * time.Millisecond
	slow := reply{Status: http.StatusOK, ContentType: "application/json", Body: openAIText, Delay: delay}
	responses := func(group string, extra string) clientRequest {
		return clientRequest{Path: "/v1/responses", Body: `{"model":"` + group + `","input":"hi"` + extra + `}`}
	}
	busy := responses("router-busy", `,"routing_strategy":"least-busy"`)
	at := func(offsets ...time.Duration) func(clientRequest) []timedRequest {
		return func(r clientRequest) []timedRequest {
			var out []timedRequest
			for _, o := range offsets {
				out = append(out, timedRequest{at: o, req: r})
			}
			return out
		}
	}
	ms := time.Millisecond
	cases := []loadCase{
		{
			// with none in flight, least-busy picks the first deployment of the group every time
			name:       "least-busy/one-at-a-time",
			reqs:       at(0, 0, 0, 0)(busy),
			replies:    slices.Repeat([]reply{jsonReply(openAIText)}, 4),
			sequential: true,
		},
		{
			// a deployment with a call in flight is passed over for one with fewer
			name:    "least-busy/overlapping",
			reqs:    at(0, 200*ms, 400*ms, 600*ms)(busy),
			replies: slices.Repeat([]reply{slow}, 4),
		},
		{
			// a stream counts as in flight until it ends
			name: "least-busy/stream",
			reqs: at(0, 400*ms)(responses("router-busy", `,"routing_strategy":"least-busy","stream":true`)),
			replies: slices.Repeat([]reply{streamReply(strings.Replace(openAIStream, "\n\n", "\n\ncompat:stall 1500ms\n\n", 1))},
				2),
		},
		{
			// a deployment with all its slots in use refuses the call at once; it is not cooled down
			name: "max-parallel/full",
			reqs: append(at(0, 300*ms)(responses("router-parallel", `,"num_retries":0`)),
				timedRequest{at: 2500 * ms, req: responses("router-parallel", `,"num_retries":0`)}),
			replies: slices.Repeat([]reply{slow}, 3),
		},
		{
			// a deployment's rpm is its limit when it sets no max_parallel_requests
			name:    "max-parallel/from-rpm",
			reqs:    at(0, 200*ms, 400*ms)(responses("router-parallel-rpm", `,"num_retries":0`)),
			replies: slices.Repeat([]reply{slow}, 3),
		},
		{
			// else its tpm, as tpm/1000*6 and at least 1
			name:    "max-parallel/from-tpm",
			reqs:    at(0, 300*ms)(responses("router-parallel-tpm", `,"num_retries":0`)),
			replies: slices.Repeat([]reply{slow}, 2),
		},
		{
			// latency-based routing tries each deployment it has not measured (in any order), then
			// keeps to the fastest
			name:       "latency/keeps-to-the-fastest",
			reqs:       at(0, 0, 0, 0, 0)(responses("router-latency", `,"routing_strategy":"latency-based-routing"`)),
			replies:    append(fromModel("gpt-latency-a", slow, 5), fromModel("gpt-latency-b", jsonReply(openAIText), 5)...),
			sequential: true,
			unordered:  2,
		},
		{
			// latency-based routing counts the calls a deployment answered this minute against its rpm:
			// with no deployment left, the router's 429 asks to wait its cooldown time
			name:       "latency/rpm",
			reqs:       at(0, 0)(responses("router-latency-rpm", `,"routing_strategy":"latency-based-routing","num_retries":0`)),
			replies:    slices.Repeat([]reply{jsonReply(openAIText)}, 2),
			sequential: true,
			sameMinute: true,
		},
		{
			// usage-based routing refuses a request over every tpm limit of its group (0 here) for good
			name: "usage/over-every-tpm",
			reqs: at(0)(responses("router-usage-tpm", `,"routing_strategy":"usage-based-routing-v2","num_retries":2`)),
		},
		{
			name: "usage/over-every-tpm-messages",
			reqs: at(0)(clientRequest{Path: "/v1/messages", Body: `{"model":"router-usage-claude-tpm","max_tokens":20,` +
				`"messages":[{"role":"user","content":"hi"}],"routing_strategy":"usage-based-routing-v2","num_retries":2}`}),
		},
		{
			// a tool added by its definition counts as a function's declaration: 48 tokens with "hi",
			// which the tpm of 48 allows, and one more with a word more, which it does not
			name:       "usage/tool-definition",
			reqs:       []timedRequest{{req: toolDefinition("hi there")}, {req: toolDefinition("hi")}},
			replies:    []reply{jsonReply(anthropicText)},
			sequential: true,
			sameMinute: true,
		},
		{
			// a deployment is picked until one call short of its rpm this minute: with none left, a 429
			// asks for a minute
			name:       "usage/rpm",
			reqs:       at(0, 0, 0, 0)(responses("router-usage-rpm", `,"routing_strategy":"usage-based-routing-v2","num_retries":0`)),
			replies:    slices.Repeat([]reply{jsonReply(openAIText)}, 4),
			sequential: true,
			sameMinute: true,
		},
		{
			// one of rpm 1 is picked once: it has no count to filter by before its first call
			name:       "usage/rpm-one",
			reqs:       at(0, 0)(responses("router-shared-usage-a", `,"routing_strategy":"usage-based-routing-v2","num_retries":0`)),
			replies:    slices.Repeat([]reply{jsonReply(openAIText)}, 2),
			sequential: true,
			sameMinute: true,
		},
	}
	cases = append(cases, slotCases()...)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			type run struct {
				outcomes []outcome
				models   []string
			}
			w0, g0 := onBoth(pr.litellm, pr.meteor, func(p *proxy) run {
				o, m := runLoad(t, p, c)
				return run{o, m}
			})
			want, wantModels, got, gotModels := w0.outcomes, w0.models, g0.outcomes, g0.models
			asJSON := func(responses []outcome, models []string) any {
				b, _ := json.Marshal(map[string]any{"responses": responses, "upstream": models})
				v, _ := decode(b)
				return v
			}
			w, g := asJSON(want, wantModels), asJSON(got, gotModels)
			t.Logf("litellm: %v %v", want, wantModels)
			if diffs := allowedKnown(t.Name(), diffJSON("$", w, g)); len(diffs) > 0 {
				t.Errorf("%d differences (litellm vs meteor-llm):\n%s", len(diffs), strings.Join(diffs, "\n"))
			}
		})
	}
}

// fromModel is n copies of r, each for a request of the upstream model.
func fromModel(model string, r reply, n int) []reply {
	r.Model = model
	return slices.Repeat([]reply{r}, n)
}

// toolDefinition is a Messages request whose message adds a tool by its definition and says text.
func toolDefinition(text string) clientRequest {
	return clientRequest{Path: "/v1/messages", Body: `{"model":"router-usage-claude-tools","max_tokens":20,` +
		`"messages":[{"role":"user","content":[{"type":"tool_addition","tool":{"type":"tool_definition","definition":` +
		`{"name":"get_weather","description":"Get the weather","input_schema":{"type":"object","properties":{` +
		`"city":{"type":"string","description":"The city"},"unit":{"type":"string","enum":["c","f"]}},"required":["city"]}}}},` +
		`{"type":"text","text":"` + text + `"}]}],"routing_strategy":"usage-based-routing-v2","num_retries":0}`}
}

// slotCases are calls to a deployment with one max_parallel_requests slot, and what a second call
// gets while the first is under way: a Responses or Messages stream gives its slot back once the
// provider answered (whatever its stream does then), a chat stream when it ends or its client goes
// away; a call not answered yet holds it, even with its client gone.
func slotCases() []loadCase {
	const ms = time.Millisecond
	stalled := func(stream string) reply { return streamReply(brokenStream(stream, 1, "compat:stall 2500ms")) }
	responses := func(group, extra string) clientRequest {
		return clientRequest{Path: "/v1/responses", Body: `{"model":"` + group + `","input":"hi","num_retries":0` + extra + `}`}
	}
	messages := func(group, extra string) clientRequest {
		return clientRequest{Path: "/v1/messages", Body: `{"model":"` + group + `","max_tokens":20,"messages":[{"role":"user","content":"hi"}],"num_retries":0` + extra + `}`}
	}
	chat := func(group, extra string) clientRequest {
		return clientRequest{Path: "/v1/chat/completions", Body: `{"model":"` + group + `","messages":[{"role":"user","content":"hi"}],"num_retries":0` + extra + `}`}
	}
	converseStalled := reply{Status: http.StatusOK, ContentType: converseStreamType, Body: brokenStream(converseStream, 1, "event: stall\ndata: {}")}
	const stream = `,"stream":true`
	var out []loadCase
	for _, c := range []struct {
		name          string
		first, second clientRequest
		stream, plain reply
		// every also runs the other cases than a stream that stalls
		every bool
	}{
		{"responses", responses("router-parallel", stream), responses("router-parallel", ""), stalled(openAIStream), jsonReply(openAIText), true},
		{"responses-to-claude", responses("router-parallel-claude", stream), messages("router-parallel-claude", ""), stalled(anthropicStream), jsonReply(anthropicText), false},
		{"responses-nova", responses("router-parallel-nova", stream), messages("router-parallel-nova", ""), converseStalled, jsonReply(converseText), false},
		{"messages", messages("router-parallel-claude", stream), messages("router-parallel-claude", ""), stalled(anthropicStream), jsonReply(anthropicText), false},
		{"messages-to-openai", messages("router-parallel", stream), responses("router-parallel", ""), stalled(openAIStream), jsonReply(openAIText), false},
		{"messages-nova", messages("router-parallel-nova", stream), messages("router-parallel-nova", ""), converseStalled, jsonReply(converseText), false},
		{"messages-azure", messages("router-parallel-azure", stream), messages("router-parallel-azure", ""), stalled(azureChatStream), jsonReply(azureChatText), false},
		{"chat", chat("router-parallel-chat", stream), chat("router-parallel-chat", ""), stalled(openAIChatStream), jsonReply(openAIChatText), true},
		{"chat-azure", chat("router-parallel-azure", stream), chat("router-parallel-azure", ""), stalled(azureChatStream), jsonReply(azureChatText), false},
	} {
		// the second call comes well after the first's stream opened (LiteLLM's first call to
		// Bedrock takes a while to start)
		out = append(out, loadCase{
			name:    "max-parallel/stream/" + c.name,
			reqs:    []timedRequest{{req: c.first}, {at: 1300 * ms, req: c.second}},
			replies: []reply{c.stream, c.plain},
		})
		if !c.every {
			continue
		}
		unanswered, slow := c.stream, c.plain
		unanswered.Delay, slow.Delay = 1500*ms, 2000*ms
		out = append(out, loadCase{
			name:    "max-parallel/stream-unanswered/" + c.name,
			reqs:    []timedRequest{{req: c.first}, {at: 700 * ms, req: c.second}},
			replies: []reply{unanswered, c.plain},
		}, loadCase{
			name:    "max-parallel/client-left/" + c.name,
			reqs:    []timedRequest{{req: c.first, leaves: 700 * ms}, {at: 1300 * ms, req: c.second}},
			replies: []reply{c.stream, c.plain},
		}, loadCase{
			// the third call comes once the first was answered
			name:    "max-parallel/client-left-unanswered/" + c.name,
			reqs:    []timedRequest{{req: c.second, leaves: 700 * ms}, {at: 1300 * ms, req: c.second}, {at: 3000 * ms, req: c.second}},
			replies: []reply{slow, c.plain, c.plain},
		})
	}
	return out
}
