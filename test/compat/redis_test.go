//go:build compat

package compat_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// cooldownValue is the text of the 30 s cooldowns of a rate limit in Redis: Python's json.dumps of
// LiteLLM's CooldownCacheValue, its keys in this order, and a whole cooldown_time written as an int.
var cooldownValue = regexp.MustCompile(`^\{"exception_received": "(?:[^"\\]|\\.)*", "status_code": "429", "timestamp": \d+\.\d+, "cooldown_time": 30\}$`)

// TestRouterSharesRedis runs LiteLLM and meteor-llm on one Redis: a deployment one of them cools
// down is not called by the other, and the failures both count add up to one allowed_fails.
func TestRouterSharesRedis(t *testing.T) {
	inLane(t, &redisLane)
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	t.Cleanup(func() { _ = rdb.Close() })
	ctx := context.Background()
	// what an earlier run (within the cooldowns) or another user of the Redis left
	if err := rdb.FlushDB(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	trip := []reply{
		errorReply(http.StatusTooManyRequests, openAIError429, map[string]string{"retry-after": "30"}),
		errorReply(http.StatusTooManyRequests, openAIError429, map[string]string{"retry-after": "30"}),
	}

	values := map[string]map[string]any{}
	for _, c := range []struct {
		name     string
		from, to *proxy
		group    string
		ids      []string
	}{
		{"cooldown/litellm-to-meteor", litellmRedis, meteorRedis, "router-cool", []string{"router-cool-a", "router-cool-b"}},
		{"cooldown/meteor-to-litellm", meteorRedis, litellmRedis, "router-latency", []string{"router-latency-a", "router-latency-b"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := `{"model":"` + c.group + `","input":"hi"}`
			if status, _ := call(t, c.from, body, trip...); status != http.StatusTooManyRequests {
				t.Fatalf("%s answered the rate limits with %d", c.from.name, status)
			}
			for _, id := range c.ids {
				key := "deployment:" + id + ":cooldown"
				v := waitKey(t, rdb, key)
				if !cooldownValue.MatchString(v) {
					t.Errorf("%s wrote %s = %s", c.from.name, key, v)
				}
				var m map[string]any
				if err := json.Unmarshal([]byte(v), &m); err != nil {
					t.Fatal(err)
				}
				delete(m, "timestamp")
				delete(m, "exception_received")
				values[c.from.name] = m
				if ttl := rdb.TTL(ctx, key).Val(); ttl <= 0 || ttl > 30*time.Second {
					t.Errorf("%s: %s expires in %s", c.from.name, key, ttl)
				}
			}
			// a proxy reads a cooldown it missed again only a second after it last read it (LiteLLM
			// reads every deployment's on each call)
			time.Sleep(1100 * time.Millisecond)
			status, got := call(t, c.to, body)
			if status != http.StatusTooManyRequests || len(got) != 0 {
				t.Errorf("%s answered %d after calling the upstream %d times; want 429 without calling it", c.to.name, status, len(got))
			}
		})
	}
	if diffs := diffJSON("$", values[litellmRedis.name], values[meteorRedis.name]); len(diffs) > 0 {
		t.Errorf("the cooldowns differ (litellm vs meteor-llm):\n%v", diffs)
	}

	for _, c := range []struct {
		name       string
		busy, pick *proxy
	}{
		{"least-busy/litellm-to-meteor", litellmRedis, meteorRedis},
		{"least-busy/meteor-to-litellm", meteorRedis, litellmRedis},
	} {
		t.Run(c.name, func(t *testing.T) {
			// one proxy's call keeps router-busy-a busy; least-busy on the other picks router-busy-b
			body := `{"model":"router-busy","input":"hi","routing_strategy":"least-busy"}`
			slow := jsonReply(openAIText)
			slow.Delay = 3 * time.Second
			done := make(chan []received, 1)
			go func() {
				_, got := call(t, c.busy, body, slow)
				done <- got
			}()
			key := "router-busy_request_count:router-busy-a"
			if v := waitValue(t, rdb, key, "1"); v != "1" {
				t.Fatalf("%s's call in flight: %s = %s", c.busy.name, key, v)
			}
			status, got := call(t, c.pick, body, jsonReply(openAIText))
			var sent struct{ Model string }
			if len(got) == 1 {
				_ = json.Unmarshal(got[0].Body, &sent)
			}
			if status != http.StatusOK || sent.Model != "gpt-busy-b" {
				t.Errorf("%s answered %d from %q; want gpt-busy-b, a being busy on %s", c.pick.name, status, sent.Model, c.busy.name)
			}
			if busy := <-done; len(busy) != 1 {
				t.Fatalf("%s's slow call reached the upstream %d times", c.busy.name, len(busy))
			}
			for _, id := range []string{"router-busy-a", "router-busy-b"} {
				k := "router-busy_request_count:" + id
				if v := waitValue(t, rdb, k, "0"); v != "0" {
					t.Errorf("after both calls %s = %s", k, v)
				}
			}
		})
	}

	for _, c := range []struct {
		name     string
		from, to *proxy
		id       string
	}{
		{"usage/litellm-to-meteor", litellmRedis, meteorRedis, "router-shared-usage-a"},
		{"usage/meteor-to-litellm", meteorRedis, litellmRedis, "router-shared-usage-b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// the deployment takes 1 call a minute: one proxy's call leaves the other none (without
			// retries: LiteLLM would retry the refusal after the minute it asks for)
			body := `{"model":"` + c.id + `","input":"hi","routing_strategy":"usage-based-routing-v2","num_retries":0}`
			minute := withinAMinute()
			model := "openai/gpt-" + strings.TrimPrefix(c.id, "router-")
			rpm, tpm := c.id+":"+model+":rpm:"+minute, c.id+":"+model+":tpm:"+minute
			if status, _ := call(t, c.from, body, jsonReply(openAIText)); status != http.StatusOK {
				t.Fatalf("%s answered %d", c.from.name, status)
			}
			if v := waitValue(t, rdb, rpm, "1"); v != "1" {
				t.Fatalf("after %s's call %s = %q", c.from.name, rpm, v)
			}
			if v := waitValue(t, rdb, tpm, "17"); v != "17" {
				t.Errorf("after %s's call %s = %q, want its 17 tokens", c.from.name, tpm, v)
			}
			for _, k := range []string{rpm, tpm} {
				if ttl := rdb.TTL(ctx, k).Val(); ttl <= 0 || ttl > time.Minute {
					t.Errorf("%s expires in %s", k, ttl)
				}
			}
			status, got := call(t, c.to, body, jsonReply(openAIText))
			if status != http.StatusTooManyRequests || len(got) != 0 {
				t.Errorf("%s answered %d after calling the upstream %d times; want 429 without calling it", c.to.name, status, len(got))
			}
		})
	}

	for _, c := range []struct {
		name     string
		from, to *proxy
		group    string
	}{
		{"latency/litellm-to-meteor", litellmRedis, meteorRedis, "router-shared-latency-a"},
		{"latency/meteor-to-litellm", meteorRedis, litellmRedis, "router-shared-latency-b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// the other proxy, which learned nothing of the group, starts from the map the first
			// wrote: the map it writes after its own call has the first's latency before its own
			body := `{"model":"` + c.group + `","input":"hi","routing_strategy":"latency-based-routing"}`
			key := c.group + "_map"
			if status, _ := call(t, c.from, body, jsonReply(openAIText)); status != http.StatusOK {
				t.Fatalf("%s answered %d", c.from.name, status)
			}
			first := latencies(t, waitKey(t, rdb, key), c.group)
			if len(first) != 1 {
				t.Fatalf("%s wrote latencies %v", c.from.name, first)
			}
			if ttl := rdb.TTL(ctx, key).Val(); ttl <= 59*time.Minute || ttl > time.Hour {
				t.Errorf("%s expires in %s", key, ttl)
			}
			if status, _ := call(t, c.to, body, jsonReply(openAIText)); status != http.StatusOK {
				t.Fatalf("%s answered %d", c.to.name, status)
			}
			deadline := time.Now().Add(5 * time.Second)
			var both []float64
			for len(both) != 2 && time.Now().Before(deadline) {
				both = latencies(t, rdb.Get(ctx, key).Val(), c.group)
				time.Sleep(20 * time.Millisecond)
			}
			if len(both) != 2 || both[0] != first[0] {
				t.Errorf("after %s's call the latencies are %v; want %v and its own", c.to.name, both, first)
			}
		})
	}

	t.Run("allowed-fails", func(t *testing.T) {
		// router-shared-fails allows 1 failure in 30 s: the one each proxy counts make 2, and the
		// deployment is cooled down for both
		body := `{"model":"router-shared-fails","input":"hi","num_retries":0}`
		failed := []reply{errorReply(http.StatusInternalServerError, openAIError500, nil), jsonReply(openAIText)}
		counter := "deployment:router-shared-fails:allowed_fails:generic"
		call(t, litellmRedis, body, failed...)
		if v := waitKey(t, rdb, counter); v != "1" {
			t.Fatalf("after litellm's failure %s = %s", counter, v)
		}
		litellmRead := time.Now() // LiteLLM may read the cooldown until it has counted the failure
		if err := rdb.Get(ctx, "deployment:router-shared-fails:cooldown").Err(); !errors.Is(err, redis.Nil) {
			t.Fatalf("one failure cooled the deployment down (%v)", err)
		}
		call(t, meteorRedis, body, failed...)
		if v := rdb.Get(ctx, counter).Val(); v != "2" {
			t.Errorf("after meteor-llm's failure %s = %s", counter, v)
		}
		waitKey(t, rdb, "deployment:router-shared-fails:cooldown")
		// LiteLLM reads a cooldown it missed again only a second after it last read it
		time.Sleep(time.Until(litellmRead.Add(1100 * time.Millisecond)))
		status, got := call(t, litellmRedis, body, jsonReply(openAIText))
		if status != http.StatusOK || len(got) != 1 {
			t.Fatalf("litellm answered %d after %d upstream calls; want the fallback alone", status, len(got))
		}
		var sent struct{ Model string }
		_ = json.Unmarshal(got[0].Body, &sent)
		if sent.Model != "gpt-backup" {
			t.Errorf("litellm called %s; want the fallback, gpt-backup", sent.Model)
		}
	})
}

// usageCase is calls whose writes to the router-wide usage are compared.
type usageCase struct {
	name    string
	reqs    []timedRequest
	replies []reply
	// phased is whether what is written before a long pause of the provider is compared apart from
	// what is written after
	phased bool
}

// TestRouterWideUsage compares what the proxies write in Redis of the usage LiteLLM's router shares
// (global_router:<id>:<model>:rpm|tpm:<minute>), whatever strategy picks: each key's increments and
// expiries in order, and when they come; and what the answers say is left of the groups' limits by it. How the calls are answered is compared only as far as it
// says that both proxies were in the same case: the other tests compare the answers.
func TestRouterWideUsage(t *testing.T) {
	inLane(t, &redisLane)
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	t.Cleanup(func() { _ = rdb.Close() })
	for _, c := range usageCases() {
		t.Run(c.name, func(t *testing.T) {
			type run struct {
				Statuses []int
				IDs      []string
				Upstream []string
				Limits   []map[string]string
				Writes   []map[string][]string
			}
			var got [2]any
			for i, p := range []*proxy{litellmRedis, meteorRedis} {
				if now := time.Now(); now.Second() >= 53 {
					// the keys of one minute
					time.Sleep(time.Until(now.Truncate(time.Minute).Add(time.Minute + 100*time.Millisecond)))
				}
				if err := rdb.FlushDB(t.Context()).Err(); err != nil {
					t.Fatal(err)
				}
				reqs := slices.Clone(c.reqs)
				for i := range reqs {
					if before, after, ok := strings.Cut(reqs[i].req.Path, "{ID}"); ok {
						reqs[i].req.Path = before + storedResponse(t, p) + after
					}
				}
				watched := watchUsage(t)
				outcomes, models := runLoad(t, p, loadCase{name: c.name, reqs: reqs, replies: c.replies})
				r := run{Upstream: models, Writes: watched(c.phased)}
				for _, o := range outcomes {
					r.Statuses, r.IDs = append(r.Statuses, o.Status), append(r.IDs, o.ModelID)
					r.Limits = append(r.Limits, o.Limits)
				}
				b, _ := json.Marshal(r)
				got[i], _ = decode(b)
				t.Logf("%s: %s", p.name, b)
			}
			if diffs := diffJSON("$", got[0], got[1]); len(diffs) > 0 {
				t.Errorf("%d differences (litellm vs meteor-llm):\n%s", len(diffs), strings.Join(diffs, "\n"))
			}
		})
	}
}

// usageMinute is the minute a key of the router-wide usage ends with.
var usageMinute = regexp.MustCompile(`:\d\d-\d\d"`)

// watchUsage follows the commands Redis gets on the keys of the router-wide usage until the function
// it returns is called, which waits for the last and returns them by key, in the order each key got
// them; phased splits them at the longest pause.
func watchUsage(t *testing.T) func(phased bool) []map[string][]string {
	t.Helper()
	conn, err := net.Dial("tcp", redisAddr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("MONITOR\r\n")); err != nil {
		t.Fatal(err)
	}
	type command struct {
		at        float64
		key, text string
	}
	var mu sync.Mutex
	var commands []command
	lines := bufio.NewScanner(conn)
	lines.Buffer(nil, 1<<24)
	if !lines.Scan() {
		t.Fatal("MONITOR was not answered")
	}
	go func() {
		for lines.Scan() {
			// 1766000000.123456 [0 172.17.0.1:5000] "INCRBYFLOAT" "global_router:...:tpm:05-46" "17"
			stamp, rest, _ := strings.Cut(strings.TrimPrefix(lines.Text(), "+"), " ")
			_, rest, _ = strings.Cut(rest, "] ")
			name, args, _ := strings.Cut(rest, " ")
			// LiteLLM also reads the counts of the deployments with an itpm or otpm, which nothing
			// here writes
			if !strings.Contains(args, `"global_router:`) || strings.EqualFold(name, `"MGET"`) {
				continue
			}
			at, _ := strconv.ParseFloat(stamp, 64)
			key, args, _ := strings.Cut(args, " ")
			mu.Lock()
			commands = append(commands, command{at, usageMinute.ReplaceAllString(key, `:<minute>"`), strings.TrimSpace(strings.ToUpper(name) + " " + args)})
			mu.Unlock()
		}
	}()
	return func(phased bool) []map[string][]string {
		quiet := 400 * time.Millisecond
		if phased {
			quiet = time.Second // what the provider sends after the pause may bring no write
		}
		time.Sleep(quiet)
		_ = conn.Close()
		mu.Lock()
		defer mu.Unlock()
		split := 0
		for i := 1; phased && i < len(commands); i++ {
			if commands[i].at-commands[i-1].at > 0.4 {
				split = i
				break
			}
		}
		out := []map[string][]string{{}, {}}
		for i, c := range commands {
			phase := out[0]
			if split > 0 && i >= split {
				phase = out[1]
			}
			phase[c.key] = append(phase[c.key], c.text)
		}
		return out
	}
}

// storedResponse is the id p gives a response of router-count.
func storedResponse(t *testing.T, p *proxy) string {
	t.Helper()
	p.upstream.script(jsonReply(openAIText))
	resp, err := p.do(t.Context(), clientRequest{Path: "/v1/responses", Body: `{"model":"router-count","input":"hi"}`})
	if err != nil {
		t.Fatal(err)
	}
	var made struct{ ID string }
	if err := json.Unmarshal(resp.Body, &made); err != nil || made.ID == "" {
		t.Fatalf("%s answered %d %s", p.name, resp.Status, resp.Body)
	}
	time.Sleep(200 * time.Millisecond) // the call is counted after its answer
	return made.ID
}

func usageCases() []usageCase {
	const (
		ms       = time.Millisecond
		stream   = `,"stream":true`
		retry    = `,"num_retries":1`
		fallback = `,"fallbacks":["router-count-other"]`
		cached   = `,"cache":{"use-cache":true}`
		byUsage  = `,"routing_strategy":"usage-based-routing-v2"`
	)
	responses := func(group, extra string) clientRequest {
		return clientRequest{Path: "/v1/responses", Body: `{"model":"` + group + `","input":"hi","num_retries":0` + extra + `}`}
	}
	messages := func(group, extra string) clientRequest {
		return clientRequest{Path: "/v1/messages", Body: `{"model":"` + group + `","max_tokens":20,"messages":[{"role":"user","content":"hi"}],"num_retries":0` + extra + `}`}
	}
	chat := func(group, extra string) clientRequest {
		return clientRequest{Path: "/v1/chat/completions", Body: `{"model":"` + group + `","messages":[{"role":"user","content":"hi"}],"num_retries":0` + extra + `}`}
	}
	op := func(method, suffix string) clientRequest {
		return clientRequest{Method: method, Path: "/v1/responses/{ID}" + suffix}
	}
	// paused is a stream that pauses after its first n events
	paused := func(events string, n int) reply { return streamReply(brokenStream(events, n, "compat:stall 800ms")) }
	novaPaused := func(n int) reply {
		return reply{Status: http.StatusOK, ContentType: converseStreamType, Body: brokenStream(converseStream, n, "event: stall\ndata: {}")}
	}
	cut := func(events string, n int, tail string) reply { return streamReply(cutStream(events, n, tail)) }
	// nova is the first n events of a Converse stream
	nova := func(events string, n int) reply {
		return reply{Status: http.StatusOK, ContentType: converseStreamType, Body: strings.Join(strings.Split(events, "\n\n")[:n], "\n\n") + "\n\n"}
	}
	slow := func(r reply) reply { r.Delay = 600 * ms; return r }
	e500 := errorReply(http.StatusInternalServerError, openAIError500, nil)
	anthropicNoUsage := regexp.MustCompile(`,"usage":\{[^}]*\}`).ReplaceAllString(anthropicStream, "")
	late, early := cut(openAIStream, 6, openAIStreamError), cut(openAIStream, 2, openAIStreamError)
	overloaded := cut(anthropicStream, 0, anthropicStreamOverloaded)

	one := func(name string, req clientRequest, replies ...reply) usageCase {
		return usageCase{name: name, reqs: []timedRequest{{req: req}}, replies: replies}
	}
	phased := func(name string, req clientRequest, r reply) usageCase {
		c := one(name, req, r)
		c.phased = true
		return c
	}
	left := func(name string, req clientRequest, r reply) usageCase {
		return usageCase{name: name, reqs: []timedRequest{{req: req, leaves: 400 * ms}}, replies: []reply{r}, phased: true}
	}
	twice := func(name string, req clientRequest, replies ...reply) usageCase {
		return usageCase{name: name, reqs: []timedRequest{{req: req}, {at: 500 * ms, req: req}}, replies: replies}
	}
	return []usageCase{
		// a plain answer counts its total_tokens, which a Messages answer has none of
		one("plain/responses", responses("router-count", ""), jsonReply(openAIText)),
		one("plain/chat", chat("router-count", ""), jsonReply(openAIChatText)),
		one("plain/messages", messages("router-count-claude", ""), jsonReply(anthropicText)),
		one("plain/responses-to-claude", responses("router-count-claude", ""), jsonReply(anthropicText)),
		one("plain/total-of-its-own", responses("router-count", ""), jsonReply(strings.Replace(openAIText, `"total_tokens":17`, `"total_tokens":99`, 1))),
		one("plain/azure-responses", responses("router-count-azure-responses", ""), jsonReply(openAIText)),
		one("plain/system-one", clientRequest{Path: "/v1/systemone", Body: systemOne("router-count-jev", "")}, jsonReply(jevAnswer)),
		// a deployment with no limit has only its failures counted; a tpm of 0 is a limit, as are the
		// model_info's, and an itpm
		one("limits/none", responses("router-count-none", ""), jsonReply(openAIText)),
		one("limits/none-failing", responses("router-count-none", ""), e500),
		one("limits/tpm-0", responses("router-count-tpm", ""), jsonReply(openAIText)),
		one("limits/model-info", responses("router-count-info", ""), jsonReply(openAIText)),
		one("limits/itpm", responses("router-count-itpm", ""), jsonReply(openAIText)),
		// a stream counts its request when it opens (a chat stream with its first chunk) and its
		// tokens when it ends
		phased("stream/responses", responses("router-count", stream), paused(openAIStream, 1)),
		phased("stream/responses-to-claude", responses("router-count-claude", stream), paused(anthropicStream, 1)),
		phased("stream/messages", messages("router-count-claude", stream), paused(anthropicStream, 1)),
		phased("stream/messages-to-openai", messages("router-count", stream), paused(openAIStream, 1)),
		phased("stream/messages-nova", messages("router-count-nova", stream), novaPaused(1)),
		phased("stream/messages-converse", messages("router-count-converse", stream), novaPaused(1)),
		phased("stream/chat", chat("router-count", stream), paused(openAIChatStream, 1)),
		phased("stream/chat-azure", chat("router-count-azure", stream), paused(azureChatStream, 1)),
		phased("stream/chat-nova-started", chat("router-count-nova", stream), novaPaused(1)),
		phased("stream/chat-nova-text", chat("router-count-nova", stream), novaPaused(2)),
		one("stream/chat-total-of-its-own", chat("router-count", stream), streamReply(strings.Replace(openAIChatStream, `"total_tokens":17`, `"total_tokens":99`, 1))),
		one("stream/chat-no-usage", chat("router-count", stream), cut(openAIChatStream, 4, "data: [DONE]")),
		// a failed attempt counts as a request, and so does a stream that fails, unless an attempt of
		// the call failed before
		one("failure/500", responses("router-count", ""), e500),
		one("failure/retries", chat("router-count", `,"num_retries":2`), e500, e500, jsonReply(openAIChatText)),
		one("failure/fallback", messages("router-count-claude", fallback), e500, jsonReply(openAIText)),
		one("failure/closed-port", responses("router-count-closed", "")),
		one("failure/not-sent", chat("router-count-nova", `,"logit_bias":{"1":1}`)),
		one("cut/responses", responses("router-count", stream), late),
		one("cut/responses-dropped", responses("router-count", stream), cut(openAIStream, 6, "compat:drop")),
		one("cut/responses-to-claude", responses("router-count-claude", stream), cut(anthropicStream, 4, "compat:drop")),
		one("cut/responses-to-claude-no-usage", responses("router-count-claude", stream), streamReply(anthropicNoUsage)),
		one("cut/responses-ended-early", responses("router-count", stream), cut(openAIStream, 6, ": end")),
		one("cut/responses-after-its-end", responses("router-count", stream), streamReply(openAIStream+"compat:drop\n\n")),
		one("cut/chat", chat("router-count", stream), cut(openAIChatStream, 2, "compat:drop")),
		one("cut/chat-ended-early", chat("router-count", stream), cut(openAIChatStream, 2, ": end")),
		one("cut/chat-after-its-finish", chat("router-count", stream), cut(openAIChatStream, 4, "compat:drop")),
		one("cut/chat-nova-ended-early", chat("router-count-nova", stream), nova(converseStream, 2)),
		one("cut/chat-nova-started-only", chat("router-count-nova", stream), nova(converseStream, 1)),
		one("cut/chat-nova-no-usage", chat("router-count-nova", stream), nova(converseStream, 5)),
		one("cut/chat-nothing-came", chat("router-count", stream), cut(openAIChatStream, 0, "compat:drop")),
		one("cut/messages-dropped", messages("router-count-claude", stream), cut(anthropicStream, 4, "compat:drop")),
		one("cut/messages-dropped-at-once", messages("router-count-claude", stream), cut(anthropicStream, 0, "compat:drop")),
		one("cut/messages-nova", messages("router-count-nova", stream), reply{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamDropped}),
		one("cut/messages-nova-ended-early", messages("router-count-nova", stream), nova(converseStream, 2)),
		one("cut/messages-nova-no-usage", messages("router-count-nova", stream), nova(converseStream, 5)),
		one("cut/responses-nova-no-usage", responses("router-count-nova", stream), nova(converseStream, 5)),
		one("cut/responses-to-claude-ended-early", responses("router-count-claude", stream), cut(anthropicStream, 4, ": end")),
		one("cut/responses-to-claude-not-continued", responses("router-count-claude", stream+fallback), cut(anthropicStream, 7, "compat:drop"), streamReply(openAIStreamBackup)),
		one("cut/responses-to-claude-after-its-finish", responses("router-count-claude", stream), cut(anthropicStream, 7, "compat:drop")),
		one("cut/messages-azure-after-its-finish", messages("router-count-azure", stream), cut(azureChatStream, 5, "compat:drop")),
		one("cut/messages-azure-ended-early", messages("router-count-azure", stream), cut(azureChatStream, 3, ": end")),
		one("cut/messages-azure", messages("router-count-azure", stream), cut(azureChatStream, 3, "compat:drop")),
		// the router does not see these fail
		one("cut/messages-error-event", messages("router-count-claude", stream), cut(anthropicStream, 4, anthropicStreamOverloaded)),
		one("cut/messages-to-openai", messages("router-count", stream), late),
		one("cut/messages-to-openai-dropped", messages("router-count", stream), cut(openAIStream, 6, "compat:drop")),
		one("cut/continued", responses("router-count", stream+fallback), late, streamReply(openAIStreamBackup)),
		one("cut/retried", responses("router-count", stream+retry), early, streamReply(openAIStream)),
		one("cut/messages-retried", messages("router-count-claude", stream+retry), overloaded, streamReply(anthropicStream)),
		one("cut/messages-to-openai-retried", messages("router-count", stream+retry), early, streamReply(openAIStream)),
		one("cut/responses-to-claude-retried", responses("router-count-claude", stream+retry), overloaded, streamReply(anthropicStream)),
		one("cut/retried-after-a-refusal", responses("router-count", stream+`,"num_retries":2`), early, e500, streamReply(openAIStream)),
		one("cut/messages-after-a-stream-cut", messages("router-count-claude", stream+fallback), overloaded, streamReply(openAIStream)),
		one("cut/retried-in-a-fallback", responses("router-count-claude", stream+fallback+retry), e500, e500, early, streamReply(openAIStream)),
		one("cut/after-a-failure", responses("router-count", stream+retry), e500, late),
		one("cut/after-one-not-sent", chat("router-count-nova", `,"logit_bias":{"1":1}`+stream+fallback), cut(openAIChatStream, 2, "compat:drop")),
		one("cut/after-a-stream-cut", responses("router-count", stream+fallback), early, late),
		{
			name:    "cut/after-a-full-deployment",
			reqs:    []timedRequest{{req: responses("router-count-parallel", "")}, {at: 200 * ms, req: responses("router-count-parallel", stream+fallback)}},
			replies: []reply{slow(jsonReply(openAIText)), late},
		},
		{
			name:    "cut/after-no-deployment",
			reqs:    []timedRequest{{req: responses("router-usage-rpm", byUsage)}, {at: 200 * ms, req: responses("router-usage-rpm", byUsage)}, {at: 400 * ms, req: responses("router-usage-rpm", byUsage+stream+fallback)}},
			replies: []reply{jsonReply(openAIText), jsonReply(openAIText), late},
		},
		// a deployment its rpm refuses once it was picked
		one("cut/after-an-rpm-refusal", responses("router-count-refused", byUsage+stream+fallback), late),
		// a stream whose client leaves counts no tokens; a plain call counts when its answer comes
		left("left/responses", responses("router-count", stream), paused(openAIStream, 6)),
		left("left/chat", chat("router-count", stream), paused(openAIChatStream, 2)),
		left("left/messages", messages("router-count-claude", stream), paused(anthropicStream, 4)),
		left("left/plain", responses("router-count", ""), slow(jsonReply(openAIText))),
		// a hit of the response cache is a call of its deployment, as an operation on a stored
		// response is
		twice("cache/responses", responses("router-count", cached), jsonReply(openAIText)),
		twice("cache/chat-stream", chat("router-count", cached+stream), streamReply(openAIChatStream)),
		one("operation/get", op(http.MethodGet, ""), jsonReply(openAIText)),
		one("operation/items", op(http.MethodGet, "/input_items"), jsonReply(`{"object":"list","data":[],"first_id":null,"last_id":null,"has_more":false}`)),
		one("operation/not-found", op(http.MethodGet, ""), errorReply(http.StatusNotFound, openAIError400, nil), errorReply(http.StatusNotFound, openAIError400, nil)),
	}
}

// call sends a Responses request to p with the upstream's replies and returns the status and what
// the upstream received.
func call(t *testing.T, p *proxy, body string, replies ...reply) (int, []received) {
	t.Helper()
	p.upstream.script(replies...)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	resp, err := p.do(ctx, clientRequest{Path: "/v1/responses", Body: body})
	if err != nil {
		t.Fatalf("%s: %v", p.name, err)
	}
	return resp.Status, p.upstream.requests()
}

// waitKey returns the value of key once a proxy has written it (writes may follow the answer).
func waitKey(t *testing.T, rdb *redis.Client, key string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v, err := rdb.Get(context.Background(), key).Result()
		if err == nil {
			return v
		}
		if !errors.Is(err, redis.Nil) || time.Now().After(deadline) {
			t.Fatalf("%s: %v", key, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitValue returns the key's value once it is want, or the last value after a few seconds.
func waitValue(t *testing.T, rdb *redis.Client, key, want string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v, _ := rdb.Get(context.Background(), key).Result()
		if v == want || time.Now().After(deadline) {
			return v
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// withinAMinute waits for the next minute when the current one may end within the next few calls,
// and returns the minute as usage-based routing's keys name it (UTC).
func withinAMinute() string {
	now := time.Now().UTC()
	if now.Second() >= 45 {
		next := now.Truncate(time.Minute).Add(time.Minute)
		time.Sleep(time.Until(next) + 100*time.Millisecond)
		now = time.Now().UTC()
	}
	return now.Format("15-04")
}

// latencies are the latencies of the deployment id in a latency-based routing map.
func latencies(t *testing.T, value, id string) []float64 {
	t.Helper()
	var m map[string]struct {
		Latency []float64 `json:"latency_normalized"`
	}
	if err := json.Unmarshal([]byte(value), &m); err != nil {
		t.Fatalf("%q: %v", value, err)
	}
	return m[id].Latency
}
