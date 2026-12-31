// Package redisconn keeps the credentials of the Redis connections out of the errors, which are logged.
package redisconn

import (
	"context"
	"errors"
	"slices"

	"github.com/redis/go-redis/v9"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redact"
)

// ErrURL is a URL no Redis can be reached at. Nothing of the URL is told: what cannot be read may hold
// the password anywhere.
var ErrURL = errors.New("redis url: not a valid redis://, rediss:// or unix:// URL (a password is percent-encoded in it)")

// ParseURL is redis.ParseURL with ErrURL for any error, which quotes the URL, or parts of it.
func ParseURL(url string) (*redis.Options, error) {
	o, err := redis.ParseURL(url)
	if err != nil {
		return nil, ErrURL
	}
	return o, nil
}

// HidePassword keeps the client's password out of the errors of its commands: a Redis without AUTH
// (renamed, or a proxy) quotes the arguments of a command it does not know.
func HidePassword(c *redis.Client) {
	c.AddHook(hook{redact.New("", c.Options().Password)})
}

type hook struct{ shown redact.Endpoint }

func (hook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h hook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := h.masked(next(ctx, cmd))
		h.mask(cmd)
		return err
	}
}

func (h hook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		err := h.masked(next(ctx, cmds))
		for _, cmd := range cmds {
			h.mask(cmd)
		}
		return err
	}
}

func (h hook) mask(cmd redis.Cmder) {
	if err := cmd.Err(); err != nil {
		cmd.SetErr(h.masked(err))
	}
}

// plain are errors with a text of their own, of which a password may be a word; go-redis compares some with ==.
var plain = []error{nil, redis.Nil, redis.TxFailedErr, context.Canceled, context.DeadlineExceeded}

// masked is err itself when it quotes no password.
func (h hook) masked(err error) error {
	if slices.Contains(plain, err) {
		return err
	}
	text := err.Error()
	if masked := h.shown.Mask(text, false); masked != text {
		hidden := maskedError{masked, func(target error) bool { return errors.Is(err, target) }}
		if _, ok := errors.AsType[redis.Error](err); ok {
			return &maskedAnswer{hidden}
		}
		return &hidden
	}
	return err
}

// maskedError is an error that quoted the password. It is still the error it was (errors.Is), but does not give it
// away: whoever unwraps an error may log it.
type maskedError struct {
	text string
	is   func(error) bool
}

func (e *maskedError) Error() string        { return e.text }
func (e *maskedError) Is(target error) bool { return e.is(target) }

// maskedAnswer is a maskedError that a Redis answered with, which go-redis has to know (redis.Error): it sends AUTH only
// after such an answer to HELLO.
type maskedAnswer struct{ maskedError }

func (*maskedAnswer) RedisError() {}
