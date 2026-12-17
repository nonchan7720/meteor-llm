//go:build compat

package compat_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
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
