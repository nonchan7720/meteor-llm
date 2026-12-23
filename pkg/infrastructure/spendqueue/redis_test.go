package spendqueue_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/spendqueue"
)

// redisURLs are miniredis, and the Redis METEOR_TEST_REDIS_URL names (see docker-compose.yml).
func redisURLs(t *testing.T) map[string]string {
	urls := map[string]string{"miniredis": "redis://" + miniredis.RunT(t).Addr()}
	if u := os.Getenv("METEOR_TEST_REDIS_URL"); u != "" {
		urls["redis"] = u
	}
	return urls
}

func TestRedis(t *testing.T) {
	for name, url := range redisURLs(t) {
		for _, failing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/failing=%v", name, failing), func(t *testing.T) {
				stream := unique(t)
				newQueue := func() spend.Queue {
					q, err := spendqueue.NewRedis(spendqueue.RedisOptions{
						URL: url, Stream: stream, Logger: quiet,
						// a batch that failed is claimed again soon
						ClaimIdle: 200 * time.Millisecond,
					})
					if err != nil {
						t.Fatal(err)
					}
					return q
				}
				pub := newQueue()
				defer func() { _ = pub.Close() }()
				opts, _ := redis.ParseURL(url)
				raw := redis.NewClient(opts)
				defer func() { _ = raw.Close() }()
				conformance(t, pub, newQueue, func(data []byte) {
					if err := raw.XAdd(t.Context(), &redis.XAddArgs{Stream: stream, Values: []any{"batch", data}}).Err(); err != nil {
						t.Fatal(err)
					}
				}, failing)
				// the stream keeps nothing written
				if n, err := raw.XLen(t.Context(), stream).Result(); err != nil || n != 0 {
					t.Errorf("%d entries left: %v", n, err)
				}
				_ = raw.Del(t.Context(), stream).Err()
			})
		}
	}
}

// The error of a URL that cannot be read, which the start prints, does not quote its password.
func TestRedisURLErrorHidesPassword(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"redis://u:hunter2@h:port/0", "redis://:hunter2%zz@h:1/0", "http://u:hunter2@h:1"} {
		_, err := spendqueue.NewRedis(spendqueue.RedisOptions{URL: u})
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%v", err)
		}
	}
}
