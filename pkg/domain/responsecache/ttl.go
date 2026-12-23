package responsecache

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// TTL is the ttl a write carries (the ttl of LiteLLM's cache kwargs). The process's store and Redis
// each read it their own way, as InMemoryCache (Python's float()) and RedisCache (its int()) do.
type TTL struct {
	// Given is set when the settings or the request name a ttl.
	Given bool
	// Value is the ttl as it was written; nil (a null) leaves it to each store's own default.
	Value any
	// Replace gives an entry that is still live the ttl too (replace_ttl): without it the process
	// keeps the entry's expiry, whatever the ttl.
	Replace bool
}

// ErrTTL is a ttl a store cannot read, or refuses.
var ErrTTL = errors.New("responsecache: not a time to live")

// Seconds is a ttl of d, as the settings give one.
func Seconds(d time.Duration) TTL { return TTL{Given: true, Value: d.Seconds()} }

// floatText and intText are the texts Python's float() and int() read, white space around them
// aside.
var (
	floatText = regexp.MustCompile(`(?i)^[+-]?(?:(?:\d(?:_?\d)*(?:\.(?:\d(?:_?\d)*)?)?|\.\d(?:_?\d)*)(?:e[+-]?\d(?:_?\d)*)?|inf|infinity|nan)$`)
	intText   = regexp.MustCompile(`^[+-]?\d(?:_?\d)*$`)
)

// InProcess is how many seconds the process keeps the entry (def without a ttl): it may be
// negative, infinite or NaN, which never expires. ErrTTL when float() refuses the ttl.
func (t TTL) InProcess(def time.Duration) (float64, error) {
	switch v := t.Value.(type) {
	case nil:
		return def.Seconds(), nil
	case float64:
		return v, nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case json.Number:
		f, err := v.Float64()
		if err != nil && (isInt(v) || !errors.Is(err, strconv.ErrRange)) {
			return 0, ErrTTL // an int too large for a float
		}
		return f, nil
	case string:
		s := pytext.Strip(v)
		if !floatText.MatchString(s) {
			return 0, ErrTTL
		}
		if strings.EqualFold(strings.TrimLeft(s, "+-"), "nan") {
			return math.NaN(), nil
		}
		f, err := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return 0, ErrTTL
		}
		return f, nil
	}
	return 0, ErrTTL
}

// InRedis is how long Redis keeps the entry, in whole seconds: def without a ttl, and with one
// int() raises a ValueError for ("5.9", NaN), which RedisCache.get_ttl catches. ErrTTL for one it
// raises another error for (an infinity, a list), and for one Redis refuses (0 or less).
func (t TTL) InRedis(def time.Duration) (time.Duration, error) {
	n := new(big.Int)
	switch v := t.Value.(type) {
	case nil:
		return def, nil
	case float64:
		switch {
		case math.IsNaN(v):
			return def, nil // a ValueError
		case math.IsInf(v, 0):
			return 0, ErrTTL // an OverflowError
		}
		big.NewFloat(v).Int(n)
	case bool:
		if v {
			n.SetInt64(1)
		}
	case json.Number:
		if isInt(v) {
			n.SetString(string(v), 10)
			break
		}
		f, err := v.Float64()
		if err != nil {
			return 0, ErrTTL // an infinity
		}
		big.NewFloat(f).Int(n)
	case string:
		s := pytext.Strip(v)
		if !intText.MatchString(s) {
			return def, nil
		}
		n.SetString(strings.ReplaceAll(s, "_", ""), 10)
	default:
		return 0, ErrTTL
	}
	if n.Sign() <= 0 || n.Cmp(maxRedisSeconds) > 0 {
		return 0, ErrTTL
	}
	if n.Cmp(maxDurationSeconds) > 0 {
		n = maxDurationSeconds // some 292 years
	}
	return time.Duration(n.Int64()) * time.Second, nil
}

var (
	// maxRedisSeconds is about the longest expiry Redis takes (its milliseconds fit 64 bits).
	maxRedisSeconds    = big.NewInt(math.MaxInt64/1000 - 1<<32)
	maxDurationSeconds = big.NewInt(int64(math.MaxInt64 / time.Second))
)

// isInt reports whether a JSON number is a Python int: written without a fraction or an exponent.
func isInt(n json.Number) bool { return !strings.ContainsAny(string(n), ".eE") }

// replaces reports whether a request's ttl replaces the expiry of a live entry: a positive, finite
// number or a text of one (_request_ttl_replaces_live_expiry).
func replaces(v any) bool {
	switch v.(type) {
	case float64, json.Number, string:
	default:
		return false
	}
	f, err := TTL{Value: v}.InProcess(0)
	return err == nil && f > 0 && !math.IsInf(f, 0) && !math.IsNaN(f)
}

// TTLFor is the ttl the call's response is stored with: the ttl of the request's cache controls,
// else the settings', else the one of the request's body (_add_cache_logic).
func (s Settings) TTLFor(body map[string]any) TTL {
	t := BodyTTL(body)
	if s.TTL > 0 {
		t = Seconds(s.TTL)
	}
	cache, _ := body["cache"].(map[string]any)
	if v, ok := cache["ttl"]; ok {
		t = TTL{Given: true, Value: v, Replace: replaces(v)}
	}
	return t
}

// BodyTTL is the ttl of a request's own body, beside its cache controls: every parameter of a call
// is an argument of the cache's too, so a lookup keeps what it copies from Redis for it.
func BodyTTL(body map[string]any) TTL {
	v, ok := body["ttl"]
	return TTL{Given: ok, Value: v}
}
