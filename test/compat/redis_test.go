//go:build compat

package compat_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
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
			// the deployment takes 1 call a minute (where LiteLLM and meteor-llm agree: see the known
			// difference of usage/rpm): one proxy's call leaves the other none (without retries:
			// LiteLLM would retry the refusal after the minute it asks for)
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

// TestRedisConnections compares what the connections of LiteLLM and meteor-llm say of themselves on
// one Redis (CLIENT LIST): the arguments of redis-py in cache_kwargs and in cache_params.
func TestRedisConnections(t *testing.T) {
	inLane(t, &redisLane)
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	t.Cleanup(func() { _ = rdb.Close() })
	seen := map[string]map[string][]string{}
	for _, p := range []*proxy{litellmRedis, meteorRedis} {
		seen[p.name] = map[string][]string{}
		body := `{"model":"gpt-native","input":"connections of ` + p.name + `","routing_strategy":"latency-based-routing","cache":{"use-cache":true}}`
		if status, _ := call(t, p, body, jsonReply(openAIText)); status != http.StatusOK {
			t.Fatalf("%s answered %d", p.name, status)
		}
		for _, store := range []string{"router", "cache"} {
			name := store + "-" + p.name
			deadline := time.Now().Add(5 * time.Second)
			for seen[p.name][store] == nil && time.Now().Before(deadline) {
				seen[p.name][store] = connections(rdb.ClientList(context.Background()).Val(), name)
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
	for _, store := range []string{"router", "cache"} {
		want, got := seen[litellmRedis.name][store], seen[meteorRedis.name][store]
		if want == nil || !slices.Equal(want, got) {
			t.Errorf("%s connections: litellm %q, meteor-llm %q", store, want, got)
		}
	}
}

// connections are the different settings of the connections named name in a CLIENT LIST.
func connections(list, name string) []string {
	var out []string
	for line := range strings.Lines(list) {
		fields := map[string]string{}
		for f := range strings.FieldsSeq(line) {
			k, v, _ := strings.Cut(f, "=")
			fields[k] = v
		}
		if fields["name"] != name {
			continue
		}
		s := "lib-name=" + fields["lib-name"] + " resp=" + fields["resp"] + " db=" + fields["db"] + " user=" + fields["user"]
		if strings.HasPrefix(name, "router-") {
			s += " lib-ver=" + fields["lib-ver"] // the cache's is the library's own
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return slices.Compact(out)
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
