package redisconn_test

import (
	"bufio"
	"errors"
	"fmt"
	"net"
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

// knowsNothing is a Redis that refuses every command as Redis does one it does not know.
func knowsNothing(t *testing.T) string {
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
			if n > 0 {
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
	addr := knowsNothing(t)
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
