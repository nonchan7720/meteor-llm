package proxy

import (
	"cmp"
	"net/http"
	"strconv"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// servedHeaders are the headers that say how the router served a call: nil for one not sent.
type servedHeaders struct {
	// from is the stream whose deployment, group and provider's headers go with them
	from                           *hop
	retries, fallbacks, maxRetries *int
}

func (r *servedHeaders) set(h http.Header) {
	for name, v := range map[string]*int{
		"x-litellm-attempted-retries":   r.retries,
		"x-litellm-attempted-fallbacks": r.fallbacks,
		"x-litellm-max-retries":         r.maxRetries,
	} {
		if v == nil {
			h.Del(name)
			continue
		}
		h.Set(name, strconv.Itoa(*v))
	}
}

// retried writes a retry's count and budget, as LiteLLM's add_retry_headers_to_response does once a
// stream wrapper hands over to a retry: the count is the most of attempted and the count there.
func (r *servedHeaders) retried(attempted, budget int) {
	if r.retries != nil {
		attempted = max(attempted, *r.retries)
	}
	r.retries, r.maxRetries = &attempted, &budget
}

// merged is r with the headers of o over it.
func (r *servedHeaders) merged(o *servedHeaders) *servedHeaders {
	out := *r
	out.from = cmp.Or(o.from, r.from)
	for _, f := range []struct{ to, from **int }{
		{&out.retries, &o.retries}, {&out.fallbacks, &o.fallbacks}, {&out.maxRetries, &o.maxRetries},
	} {
		if *f.from != nil {
			*f.to = *f.from
		}
	}
	return &out
}

// openedHeaders are the headers LiteLLM's router gives the stream from it opened: a same-group
// retry's carry its retry count and budget alone; another's, the retries and fallbacks of the walk
// that opened it (and the budget once it retried).
func openedHeaders(from *hop, retry bool) *servedHeaders {
	res := from.result
	retries, budget, fallbacks := res.Retries, res.MaxRetries, res.Fallbacks
	if retry {
		return &servedHeaders{from: from, retries: &retries, maxRetries: &budget}
	}
	h := &servedHeaders{from: from, retries: &retries, fallbacks: &fallbacks}
	if retries > 0 {
		h.maxRetries = &budget
	}
	return h
}

// takeoverHeaders are the router's headers of a Responses or Messages stream that the streams of
// chain answered, each taking over (as a same-group retry or a fallback) from the one before it
// before output. LiteLLM's proxy reads them off the wrapper of the first stream, when the first event
// reaches it (flowed: a stream's event; else the proxy's own failure event, raised through the
// wrappers). Each wrapper, once another stream took over, takes the headers of that stream's
// wrapper; one that retried writes the retry's count and budget into them. While an event goes up
// through the wrappers, each takes the headers of the one below it again if that one took over in
// turn (for the Responses API, only along a retry; a fallback keeps the headers the fallback's
// stream opened with).
//
// The Responses API's wrapper takes the very headers of the one below it (a dict it shares), the
// Messages API's merges them into its own (FallbackResponsesStreamWrapper.adopt_fallback_headers,
// FallbackAwareAnthropicMessagesStream.merge_fallback_hidden_params).
func takeoverHeaders(ct hook.CallType, chain []*hop, flowed bool) *servedHeaders {
	n := len(chain) - 1
	opened := make([]*servedHeaders, n+1)
	// retry[i]: the stream after chain[i] retried it, with that count and budget
	retry := make([]bool, n)
	for i, h := range chain {
		isRetry := i > 0 && h.result.SameLevel(chain[i-1].result)
		opened[i] = openedHeaders(h, isRetry)
		if i > 0 {
			retry[i-1] = isRetry
		}
	}
	attempt := func(i int) (int, int) { return chain[i+1].result.Retries, chain[i+1].result.MaxRetries }
	held := make([]*servedHeaders, n+1)
	copy(held, opened)
	shared := ct == hook.CallTypeResponses
	for i := range n {
		if shared {
			held[i] = held[i+1]
		} else {
			held[i] = held[i].merged(held[i+1])
		}
		if retry[i] {
			held[i].retried(attempt(i))
		}
	}
	if !flowed {
		return held[0]
	}
	for i := n - 2; i >= 0; i-- {
		switch {
		case !shared:
			held[i] = held[i].merged(held[i+1])
		case retry[i]:
			held[i] = held[i+1]
			held[i].retried(attempt(i))
		}
	}
	return held[0]
}
