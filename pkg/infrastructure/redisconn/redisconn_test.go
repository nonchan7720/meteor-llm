package redisconn_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisconn"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/spendqueue"
)

// connect makes each of the proxy's Redis clients of a URL, and calls it when url can be read.
var connect = map[string]func(t *testing.T, url string) error{
	"the shared state and the response cache": func(t *testing.T, url string) error {
		s, err := redisstore.New(redisstore.Options{URL: url})
		if err != nil {
			return err
		}
		defer func() { _ = s.Close() }()
		return s.Ping(t.Context())
	},
	"the spend queue": func(t *testing.T, url string) error {
		q, err := spendqueue.NewRedis(spendqueue.RedisOptions{URL: url})
		if err != nil {
			return err
		}
		defer func() { _ = q.Close() }()
		return q.Publish(t.Context(), spend.Batch{ID: "1"})
	},
}

// The error of a URL that cannot be read, which the start prints, quotes no part of it.
func TestParseURL(t *testing.T) {
	t.Parallel()
	for _, url := range []string{
		"redis://u:hunter2@h:port/0", "redis://:12/hunter2@h:6379/0", "redis:/u:hunter2@h:6379/0", "redis:///:hunter2@h",
		"redis://:hunter2%zz@h:1/0", "http://u:hunter2@h:1", "u:hunter2@h:1", "redis://h/0?db=hunter2", "redis://h/0?max_retries=hunter2",
	} {
		for name, connect := range connect {
			if err := connect(t, url); !errors.Is(err, redisconn.ErrURL) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s, %s: %v", name, url, err)
			}
		}
	}
	if o, err := redisconn.ParseURL("rediss://u:hunter2@h:1/2"); err != nil || o.Password != "hunter2" || o.DB != 2 {
		t.Errorf("%+v: %v", o, err)
	}
}

// knows is a Redis that answers each of the commands with OK, and refuses any other as Redis does one it does not know.
func knows(t *testing.T, commands ...string) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	serve := func(c net.Conn) {
		defer func() { _ = c.Close() }()
		in := bufio.NewScanner(c)
		for in.Scan() {
			n, _ := strconv.Atoi(strings.TrimPrefix(in.Text(), "*"))
			var args []string
			for range n {
				in.Scan() // the length
				in.Scan()
				args = append(args, "`"+in.Text()+"`")
			}
			if n > 0 && slices.Contains(commands, strings.ToUpper(strings.Join(args, " "))) {
				_, _ = io.WriteString(c, "+OK\r\n")
			} else if n > 0 {
				_, _ = fmt.Fprintf(c, "-ERR unknown command %s, with args beginning with: %s, \r\n", args[0], strings.Join(args[1:], ", "))
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return l.Addr().String()
}

// Nor does the answer of a Redis that does not know AUTH.
func TestHidePassword(t *testing.T) {
	t.Parallel()
	addr := knows(t)
	for name, connect := range connect {
		if err := connect(t, "redis://:hunter2@"+addr); err == nil || !strings.Contains(err.Error(), "`REDACTED`") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := redis.NewClient(&redis.Options{Addr: addr, Password: "hunter2", MaxRetries: -1})
	defer func() { _ = c.Close() }()
	redisconn.HidePassword(c)
	get := c.Get(t.Context(), "k")
	var piped *redis.StringCmd
	_, err := c.Pipelined(t.Context(), func(p redis.Pipeliner) error {
		piped = p.Get(t.Context(), "k")
		return nil
	})
	for _, err := range []error{get.Err(), piped.Err(), err} {
		if err == nil || !strings.Contains(err.Error(), "`REDACTED`") || strings.Contains(err.Error(), "hunter2") {
			t.Error(err)
		}
	}
}

// A Redis before 6 knows no HELLO, whose arguments it quotes: the client then sends the password with AUTH.
func TestHidePasswordOfARedisWithoutHello(t *testing.T) {
	t.Parallel()
	addr := knows(t, "`AUTH` `HUNTER2`", "`SET` `K` `V`")
	c := redis.NewClient(&redis.Options{Addr: addr, Password: "hunter2", MaxRetries: -1})
	defer func() { _ = c.Close() }()
	redisconn.HidePassword(c)
	if err := c.Set(t.Context(), "k", "v", 0).Err(); err != nil {
		t.Error(err)
	}
	// an error of Redis is still one, and shows no more of the one it was
	err := c.Get(t.Context(), "hunter2").Err()
	if _, ok := errors.AsType[redis.Error](err); !ok || errors.Unwrap(err) != nil || strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), "hunter2") {
		t.Errorf("%#v", err)
	}
}

// The errors callers look for stay what they are.
func TestHidePasswordKeepsErrors(t *testing.T) {
	t.Parallel()
	srv := miniredis.RunT(t)
	srv.RequireAuth("hunter2")
	c := redis.NewClient(&redis.Options{Addr: srv.Addr(), Password: "hunter2"})
	defer func() { _ = c.Close() }()
	redisconn.HidePassword(c)
	if err := c.Get(t.Context(), "k").Err(); !errors.Is(err, redis.Nil) {
		t.Error(err)
	}
}

// Also when the password is a word of theirs.
func TestHidePasswordInErrorsOfTheClient(t *testing.T) {
	t.Parallel()
	for _, password := range []string{"redis", "context", "transaction", "WRONGTYPE"} {
		srv := miniredis.RunT(t)
		srv.RequireAuth(password)
		c := redis.NewClient(&redis.Options{Addr: srv.Addr(), Password: password})
		defer func() { _ = c.Close() }()
		redisconn.HidePassword(c)
		if err := c.Get(t.Context(), "k").Err(); err != redis.Nil { //nolint:errorlint // go-redis compares it so
			t.Errorf("%s: %v", password, err)
		}
		failed := c.Watch(t.Context(), func(tx *redis.Tx) error {
			if err := c.Set(t.Context(), "k", "v", 0).Err(); err != nil {
				return err
			}
			_, err := tx.TxPipelined(t.Context(), func(p redis.Pipeliner) error { return p.Set(t.Context(), "k", "w", 0).Err() })
			return err
		}, "k")
		if !errors.Is(failed, redis.TxFailedErr) {
			t.Errorf("%s: %v", password, failed)
		}
		over, cancel := context.WithCancel(t.Context())
		cancel()
		if err := c.Get(over, "k").Err(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", password, err)
		}
		// of an error that quotes the password, only what it is stays
		cause := fmt.Errorf("%s: %w", password, io.ErrUnexpectedEOF)
		c.AddHook(failing{cause})
		redisconn.HidePassword(c)
		err := c.Get(t.Context(), "k").Err()
		if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, cause) || errors.Unwrap(err) != nil {
			t.Errorf("%s: %v", password, err)
		}
		if _, ok := errors.AsType[redis.Error](err); ok {
			t.Errorf("%s: %v is no error of Redis", password, err)
		}
		if text := fmt.Sprintf("%v %+v %#v", err, err, err); strings.Contains(text, password+": ") {
			t.Error(text)
		}
	}
}

// failing has every command fail.
type failing struct{ err error }

func (failing) DialHook(next redis.DialHook) redis.DialHook { return next }
func (f failing) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error { cmd.SetErr(f.err); return f.err }
}
func (failing) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
