package spendqueue

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// RedisOptions are a Redis stream's.
type RedisOptions struct {
	// URL is a redis:// or rediss:// URL; else Addr (host:port), Username, Password, DB and TLS.
	URL      string
	Addr     string
	Username string
	Password string
	DB       int
	TLS      bool
	// Stream is the stream's key (DefaultName); Group the consumer group (DefaultGroup); Consumer
	// this consumer's name in it (the host name and process id).
	Stream, Group, Consumer string
	// MaxLen trims the stream to about this many entries (0: 1,000,000), so that consumed batches do
	// not pile up.
	MaxLen int64
	// ClaimIdle is how long a batch delivered to a consumer stays unacknowledged before another
	// takes it over (1 minute): the consumer died, or failed to write it.
	ClaimIdle time.Duration
	Logger    *slog.Logger
}

// Redis is a queue on a Redis stream: batches are added with XADD and read by a consumer group
// (XREADGROUP), acknowledged once written; a batch left unacknowledged is claimed again (XAUTOCLAIM).
type Redis struct {
	client *redis.Client
	o      RedisOptions
}

var _ spend.Queue = (*Redis)(nil)

// NewRedis returns the queue of o. It does not connect until it is used.
func NewRedis(o RedisOptions) (*Redis, error) {
	var ro *redis.Options
	if o.URL != "" {
		var err error
		if ro, err = redis.ParseURL(o.URL); err != nil {
			if _, ok := errors.AsType[*url.Error](err); ok {
				// its text quotes the URL, password and all
				err = errors.New("not a valid URL")
			}
			return nil, fmt.Errorf("redis url: %w", err)
		}
	} else {
		ro = &redis.Options{Addr: o.Addr, Username: o.Username, Password: o.Password, DB: o.DB}
	}
	if o.TLS && ro.TLSConfig == nil {
		ro.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	// a blocking read waits longer than the default read timeout
	ro.ReadTimeout = redisBlock + 5*time.Second
	ro.ContextTimeoutEnabled = true
	if o.Stream == "" {
		o.Stream = DefaultName
	}
	if o.Group == "" {
		o.Group = DefaultGroup
	}
	if o.Consumer == "" {
		o.Consumer = consumerName()
	}
	if o.MaxLen <= 0 {
		o.MaxLen = 1_000_000
	}
	if o.ClaimIdle <= 0 {
		o.ClaimIdle = time.Minute
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Redis{client: redis.NewClient(ro), o: o}, nil
}

// consumerName names this process among a group's consumers.
func consumerName() string {
	host, _ := os.Hostname()
	return strings.Trim(host+"-"+strconv.Itoa(os.Getpid()), "-")
}

// redisBlock is how long a read waits for a batch. A blocked read does not see its context end, so
// a consumer stops at most this long after it.
const redisBlock = time.Second

// redisCount is the most batches a read returns.
const redisCount = 100

func (r *Redis) Publish(ctx context.Context, b spend.Batch) error {
	data, err := b.Encode()
	if err != nil {
		return err
	}
	return r.client.XAdd(ctx, &redis.XAddArgs{
		Stream: r.o.Stream, MaxLen: r.o.MaxLen, Approx: true, Values: []any{"batch", data},
	}).Err()
}

func (r *Redis) Consume(ctx context.Context, handle func(context.Context, spend.Batch) error) error {
	log := r.o.Logger
	ready := false
	var claimed time.Time
	for ctx.Err() == nil {
		if !ready {
			// from the stream's start: batches published before the group existed are counted too
			err := r.client.XGroupCreateMkStream(ctx, r.o.Stream, r.o.Group, "0").Err()
			if err != nil && !strings.HasPrefix(err.Error(), "BUSYGROUP") {
				log.ErrorContext(ctx, "spend queue: creating the Redis consumer group failed", "error", err)
				sleep(ctx, retryWait)
				continue
			}
			ready = true
		}
		if time.Since(claimed) >= r.o.ClaimIdle/2 {
			// batches another consumer (or this one) left unacknowledged
			if err := r.claim(ctx, handle); err != nil {
				log.ErrorContext(ctx, "spend queue: claiming the Redis stream's pending batches failed", "error", err)
			}
			claimed = time.Now()
		}
		streams, err := r.client.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group: r.o.Group, Consumer: r.o.Consumer, Streams: []string{r.o.Stream, ">"},
			Count: redisCount, Block: redisBlock,
		}).Result()
		switch {
		case errors.Is(err, redis.Nil):
			continue
		case err != nil && strings.HasPrefix(err.Error(), "NOGROUP"):
			// the stream or the group was deleted
			ready = false
			continue
		case err != nil:
			if ctx.Err() == nil {
				log.ErrorContext(ctx, "spend queue: reading the Redis stream failed", "error", err)
				sleep(ctx, retryWait)
			}
			continue
		}
		for _, s := range streams {
			r.handle(ctx, s.Messages, handle)
		}
	}
	return nil
}

// claim takes over the batches left unacknowledged longer than ClaimIdle, and handles them.
func (r *Redis) claim(ctx context.Context, handle func(context.Context, spend.Batch) error) error {
	start := "0-0"
	for {
		msgs, next, err := r.client.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream: r.o.Stream, Group: r.o.Group, Consumer: r.o.Consumer, MinIdle: r.o.ClaimIdle,
			Start: start, Count: redisCount,
		}).Result()
		if err != nil {
			return err
		}
		r.handle(ctx, msgs, handle)
		if next == "0-0" || next == "" {
			return nil
		}
		start = next
	}
}

func (r *Redis) handle(ctx context.Context, msgs []redis.XMessage, handle func(context.Context, spend.Batch) error) {
	var done []string
	for _, m := range msgs {
		data, _ := m.Values["batch"].(string)
		if deliver(ctx, r.o.Logger, []byte(data), handle) {
			done = append(done, m.ID)
		}
	}
	if len(done) == 0 {
		return
	}
	// acknowledged, and deleted: the stream keeps what is still to write (also when stopping: these
	// are written)
	ctx = context.WithoutCancel(ctx)
	if err := r.client.XAck(ctx, r.o.Stream, r.o.Group, done...).Err(); err != nil {
		r.o.Logger.ErrorContext(ctx, "spend queue: acknowledging batches failed; they will be delivered again", "error", err)
		return
	}
	_ = r.client.XDel(ctx, r.o.Stream, done...).Err()
}

func (r *Redis) Close() error { return r.client.Close() }
