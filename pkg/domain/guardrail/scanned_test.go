package guardrail_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// texts is a store of a test: its values, for how long the last was to be kept, and its failure.
type texts struct {
	values map[string][]byte
	ttl    time.Duration
	err    error
}

func (s *texts) Get(_ context.Context, key string) ([]byte, bool, error) {
	v, ok := s.values[key]
	return v, ok, s.err
}

func (s *texts) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	s.values[key], s.ttl = value, ttl
	return s.err
}

func inSession(id string) *hook.Request {
	return &hook.Request{Auth: hook.UserAPIKeyAuth{APIKeyHash: "k"}, Headers: http.Header{"X-Litellm-Session-Id": {id}}}
}

func TestScannedTexts(t *testing.T) {
	t.Parallel()
	store := &texts{values: map[string][]byte{}}
	scanned := guardrail.NewScannedTexts(store, time.Hour, "g")
	check := func(name string, s *guardrail.ScannedTexts, req *hook.Request, want ...string) {
		t.Helper()
		if got, known := s.New(t.Context(), req, guardrail.PreCall, []string{"one", "two"}); !known || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v", name, got, known)
		}
	}
	check("first", scanned, inSession("s"), "one", "two")
	scanned.Passed(t.Context(), inSession("s"), guardrail.PreCall, []string{"one", "one"})
	check("one passed", scanned, inSession("s"), "two")
	scanned.Passed(t.Context(), inSession("s"), guardrail.PreCall, []string{"two"})
	check("both passed", scanned, inSession("s"))
	check("another session", scanned, inSession("s2"), "one", "two")
	other := inSession("s")
	other.Auth.APIKeyHash = "k2"
	check("another key", scanned, other, "one", "two")
	check("another guardrail", guardrail.NewScannedTexts(store, time.Hour, "g2"), inSession("s"), "one", "two")
	if store.ttl != time.Hour {
		t.Errorf("kept for %s", store.ttl)
	}
	for key, value := range store.values {
		if key != "guardrail_scanned_texts:g:k:s" || slices.Contains([]string{"one", "two"}, string(value)) {
			t.Errorf("stored %s: %s", key, value)
		}
	}

	check("tool calls", scanned.OfToolCalls(), inSession("s"), "one", "two")

	unknown := func(name string, s *guardrail.ScannedTexts, req *hook.Request) {
		t.Helper()
		if _, known := s.New(t.Context(), req, guardrail.PreCall, []string{"one"}); known {
			t.Errorf("%s: known", name)
		}
	}
	unknown("no session", scanned, &hook.Request{})
	unknown("not set", nil, inSession("s"))
	unknown("not set, for tool calls", (*guardrail.ScannedTexts)(nil).OfToolCalls(), inSession("s"))
	store.err = errors.New("down")
	unknown("the store is down", scanned, inSession("s"))
	store.err = nil

	// nothing is kept for no time, which the stores take for their own default
	guardrail.NewScannedTexts(store, 0, "g3").Passed(t.Context(), inSession("s"), guardrail.PreCall, []string{"one"})
	check("no time", guardrail.NewScannedTexts(store, 0, "g3"), inSession("s"), "one", "two")
	store.values["guardrail_scanned_texts:g:k:broken"] = []byte("x")
	check("a value of another's", scanned, inSession("broken"), "one", "two")
}

// A session remembers so many texts, not more: the rest is checked each time.
func TestScannedTextsAreLimited(t *testing.T) {
	t.Parallel()
	store := &texts{values: map[string][]byte{}}
	scanned := guardrail.NewScannedTexts(store, time.Hour, "g")
	var many []string
	for i := range 5001 {
		many = append(many, strconv.Itoa(i))
	}
	for range 2 {
		scanned.Passed(t.Context(), inSession("s"), guardrail.PreCall, many)
		if got, known := scanned.New(t.Context(), inSession("s"), guardrail.PreCall, many); !known || !slices.Equal(got, []string{"5000"}) {
			t.Fatalf("%d texts are new, %v", len(got), known)
		}
	}
}

func TestSessionOf(t *testing.T) {
	t.Parallel()
	metadata := func(m map[string]any) map[string]any { return map[string]any{"metadata": m} }
	baggage := http.Header{"Baggage": {"a=b, session.id = bag "}}
	for name, c := range map[string]struct {
		req  hook.Request
		want string
	}{
		"header first":           {hook.Request{Headers: http.Header{"X-Litellm-Trace-Id": {"h"}}, Body: map[string]any{"litellm_session_id": "b"}}, "h"},
		"user_id":                {hook.Request{Body: metadata(map[string]any{"user_id": "user_x_session_abc-1", "session_id": "m"})}, "abc-1"},
		"user_id, an object":     {hook.Request{Body: metadata(map[string]any{"user_id": map[string]any{"session_id": "abc"}})}, "abc"},
		"user_id, not a session": {hook.Request{Body: metadata(map[string]any{"user_id": "user_x_session_a b"})}, ""},
		"litellm_session_id":     {hook.Request{Headers: baggage, Body: map[string]any{"litellm_session_id": "b"}}, "b"},
		"baggage":                {hook.Request{Headers: baggage}, "bag"},
		"metadata over baggage":  {hook.Request{Headers: baggage, Body: metadata(map[string]any{"session_id": "m"})}, "m"},
		"litellm_metadata":       {hook.Request{Metadata: map[string]any{"session_id": "l"}}, "l"},
		"a guardrail alone":      {hook.Request{CallType: hook.CallTypePassThrough, Headers: http.Header{"X-Litellm-Trace-Id": {"h"}}, Body: metadata(map[string]any{"session_id": "m"})}, "m"},
		"none":                   {hook.Request{Headers: http.Header{"Baggage": {"session.id="}}}, ""},
	} {
		if got := guardrail.SessionOf(&c.req, guardrail.PreCall); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	req := &hook.Request{Body: map[string]any{"litellm_session_id": "b"}}
	if got := guardrail.SessionOf(req, guardrail.LoggingOnly); got != "" {
		t.Errorf("logging_only: %q", got)
	}
}
