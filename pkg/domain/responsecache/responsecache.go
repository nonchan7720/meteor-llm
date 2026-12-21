// Package responsecache is LiteLLM's response cache (litellm/caching: Cache, LLMCachingHandler)
// for the proxy's create calls: when a call is looked up and stored, the controls a request sends
// (its cache parameter and Cache-Control header), and the entry stored for a response.
//
// meteor-llm keys every entry by the virtual key that made the call, so one key's responses are
// never served to another; LiteLLM shares them across keys (see the proxy's cache key). The
// per-key and per-team cache settings of LiteLLM's key metadata (cache, allowed_cache_controls,
// cache_params), caching_groups and the semantic caches are not ported.
package responsecache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Mode is when the cache is used (CacheMode).
type Mode string

const (
	// ModeDefaultOn caches every call.
	ModeDefaultOn Mode = "default_on"
	// ModeDefaultOff caches only the calls that ask for it (cache: {"use-cache": true}).
	ModeDefaultOff Mode = "default_off"
)

// DefaultMaxMessages is how many messages a call may carry and still be cached (max_messages).
const DefaultMaxMessages = 4

// DefaultCallTypes are the call types LiteLLM caches by default
// (DEFAULT_CACHING_SUPPORTED_CALL_TYPES).
var DefaultCallTypes = []string{
	"completion", "acompletion", "embedding", "aembedding", "atranscription", "transcription",
	"atext_completion", "text_completion", "arerank", "rerank", "responses", "aresponses",
	"anthropic_messages", "aanthropic_messages",
}

// Settings are the cache's settings (cache_params).
type Settings struct {
	Mode Mode
	// TTL is how long an entry is kept when the request names no ttl; 0 leaves it to the store.
	TTL time.Duration
	// Namespace starts every key ("namespace:key").
	Namespace string
	// CallTypes are the call types cached (supported_call_types less excluded_call_types), as
	// LiteLLM names the functions it caches.
	CallTypes []string
	// MaxMessages is how many messages a cached call carries at most; negative for no limit.
	MaxMessages int
}

// Caches reports whether calls of the type are cached at all (_is_call_type_supported_by_cache:
// the Responses API is cached when either of its names is listed).
func (s Settings) Caches(ct hook.CallType) bool {
	if ct == hook.CallTypeResponses && slices.Contains(s.CallTypes, "responses") {
		return true
	}
	switch ct {
	case hook.CallTypeCompletion, hook.CallTypeResponses, hook.CallTypeAnthropicMessages:
		return slices.Contains(s.CallTypes, string(ct))
	}
	return false
}

// Controls are what a request asks of the cache: its cache parameter, with the no-cache and
// no-store of its Cache-Control header under it.
type Controls struct {
	// NoCache skips the lookup; the response is stored all the same.
	NoCache bool
	// NoStore leaves the response out of the cache.
	NoStore bool
	// TTL is how long to keep the response (0 for the settings').
	TTL time.Duration
	// MaxAge is the age an entry may have at most to be served; negative for any.
	MaxAge time.Duration
	// Namespace replaces the settings' namespace in the key.
	Namespace string
	// UseCache opts the call in when the mode is default_off.
	UseCache bool
	// NoCaching is the request's caching: false, which skips the lookup only.
	NoCaching bool
}

// ReadControls are the controls of a request's body and headers (add_litellm_data_to_request's
// Cache-Control, DynamicCacheControl).
func ReadControls(body map[string]any, header http.Header) Controls {
	c := Controls{MaxAge: -1}
	cache, _ := body["cache"].(map[string]any)
	for d := range strings.SplitSeq(header.Get("Cache-Control"), ",") {
		switch name, _, _ := strings.Cut(d, "="); strings.ToLower(strings.TrimSpace(name)) {
		case "no-cache":
			c.NoCache = true
		case "no-store":
			c.NoStore = true
		}
	}
	if v, ok := cache["no-cache"]; ok {
		c.NoCache = v == true
	}
	if v, ok := cache["no-store"]; ok {
		c.NoStore = v == true
	}
	if ttl, ok := seconds(cache["ttl"]); ok && ttl > 0 {
		c.TTL = ttl
	}
	// the async lookup prefers s-max-age to s-maxage (response_cache_max_age)
	for _, k := range []string{"s-maxage", "s-max-age"} {
		if age, ok := seconds(cache[k]); ok {
			c.MaxAge = max(age, 0)
		}
	}
	c.Namespace, _ = cache["namespace"].(string)
	c.UseCache = cache["use-cache"] == true
	c.NoCaching = body["caching"] == false
	return c
}

// seconds is a number of seconds, written as a number or a string holding one.
func seconds(v any) (time.Duration, bool) {
	var f float64
	switch v := v.(type) {
	case json.Number:
		n, err := v.Float64()
		if err != nil {
			return 0, false
		}
		f = n
	case float64:
		f = v
	case int:
		f = float64(v)
	case string:
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, false
		}
		f = n
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return time.Duration(f * float64(time.Second)), true
}

// Uses reports whether the call is cached: its type is, it carries no more messages than allowed,
// and the mode or the request opts it in (should_use_cache).
func (s Settings) Uses(ct hook.CallType, body map[string]any, c Controls) bool {
	if !s.Caches(ct) {
		return false
	}
	if s.MaxMessages >= 0 && MessageCount(body) > s.MaxMessages {
		return false
	}
	return s.Mode != ModeDefaultOff || c.UseCache
}

// Reads reports whether the call is looked up in the cache.
func (s Settings) Reads(ct hook.CallType, body map[string]any, c Controls) bool {
	return !c.NoCache && !c.NoCaching && s.Uses(ct, body, c)
}

// Stores reports whether the call's response is stored.
func (s Settings) Stores(ct hook.CallType, body map[string]any, c Controls) bool {
	return !c.NoStore && s.Uses(ct, body, c)
}

// TTLFor is how long the call's response is kept: the request's ttl, else the settings'.
func (s Settings) TTLFor(c Controls) time.Duration {
	if c.TTL > 0 {
		return c.TTL
	}
	return s.TTL
}

// MessageCount is how many messages a request carries (_request_message_count): its messages, or
// the conversation items of a Responses API input (every item but a file or a text).
func MessageCount(body map[string]any) int {
	if messages, ok := body["messages"].([]any); ok {
		return len(messages)
	}
	items, _ := body["input"].([]any)
	n := 0
	for _, item := range items {
		if m, ok := item.(map[string]any); ok && m["type"] != "file" && m["type"] != "text" {
			n++
		}
	}
	return n
}

// Entry is a stored response: the time it was stored, and the response as the client got it
// before the proxy's post-call hooks ran. For a stream it is the response the stream assembled
// (Chat Completions, the Responses API), or the events it sent as LiteLLM stores them
// ({"litellm_cached_anthropic_sse_events": [...]}, the Messages API).
type Entry struct {
	Timestamp float64         `json:"timestamp"`
	Response  json.RawMessage `json:"response"`
	// AnsweredModel is the model the provider answered with, when the response stored does not name
	// it (a translated response names the model asked for, as LiteLLM's translation does): a hit is
	// priced by it, as the call that stored it was. meteor-llm's own; LiteLLM reads no other key.
	AnsweredModel string `json:"answered_model,omitempty"`
}

// NewEntry is the entry of a response stored at t.
func NewEntry(t time.Time, response json.RawMessage) Entry {
	return Entry{Timestamp: float64(t.UnixMicro()) / 1e6, Response: response}
}

// Fresh reports whether the entry may be served at now to a request that accepts maxAge at most
// (negative for any).
func (e Entry) Fresh(now time.Time, maxAge time.Duration) bool {
	if maxAge < 0 {
		return true
	}
	stored := time.UnixMicro(int64(e.Timestamp * 1e6))
	return now.Sub(stored) <= maxAge
}

// Store keeps the entries.
type Store interface {
	// Get returns the value under key, and whether there is one.
	Get(ctx context.Context, key string) ([]byte, bool, error)
	// Set keeps value under key for ttl (0 for the store's default).
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// ErrTooLarge is a value a store does not keep.
var ErrTooLarge = errors.New("responsecache: value too large")

// EntryKey is the key of an entry: the request's key as LiteLLM computes it (the hex SHA-256 of its
// keyed parameters), scoped to the virtual key that made the call (its hash, "" without one), and
// prefixed with the namespace. A key's entries are never another key's.
func EntryKey(namespace, apiKeyHash, requestKey string) string {
	sum := sha256.Sum256([]byte("user_api_key_hash: " + apiKeyHash + "\n" + requestKey))
	key := hex.EncodeToString(sum[:])
	if namespace != "" {
		return namespace + ":" + key
	}
	return key
}
