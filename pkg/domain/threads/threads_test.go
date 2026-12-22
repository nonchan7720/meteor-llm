package threads_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/threads"
)

func object(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func message(id string) map[string]any { return map[string]any{"type": "message", "id": id} }

// clock is a time a test moves.
type clock struct{ now time.Time }

func (c *clock) read() time.Time { return c.now }

// shared is a Redis in memory, that fails when down.
type shared struct {
	values map[string]string
	ttl    time.Duration
	down   bool
}

var errDown = errors.New("down")

func (s *shared) Get(_ context.Context, key string) (string, bool, error) {
	if s.down {
		return "", false, errDown
	}
	v, ok := s.values[key]
	return v, ok, nil
}

func (s *shared) SetNX(_ context.Context, key, value string, ttl time.Duration) error {
	if s.down {
		return errDown
	}
	if _, ok := s.values[key]; !ok {
		s.values[key], s.ttl = value, ttl
	}
	return nil
}

func status(err error) int {
	he, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		return 0
	}
	return he.StatusCode
}

func TestCaller(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		auth    hook.UserAPIKeyAuth
		endUser string
		want    string
	}{
		{hook.UserAPIKeyAuth{APIKeyHash: "h1", UserID: "u"}, "e", "key:h1"},
		{hook.UserAPIKeyAuth{APIKeyHash: "h1", UserRole: hook.RoleProxyAdmin}, "", "key:litellm_proxy_master_key"},
		{hook.UserAPIKeyAuth{}, "", `identity:[null, null, null, null, null]`},
		{hook.UserAPIKeyAuth{UserID: "u", TeamID: "t"}, "é", `identity:["u", "t", "\u00e9", null, null]`},
	} {
		if got := threads.Caller(tt.auth, tt.endUser); got != tt.want {
			t.Errorf("Caller(%+v, %q) = %s, want %s", tt.auth, tt.endUser, got, tt.want)
		}
	}
}

func TestRecorded(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{
		`{}`:                             false,
		`{"thread":null}`:                false,
		`{"thread":{"type":"create"}}`:   true,
		`{"thread":"x"}`:                 true,
		`{"diagnostics":{}}`:             true,
		`{"extra_body":{"thread":{}}}`:   true,
		`{"extra_body":"x"}`:             false,
		`{"extra_body":{"thread":null}}`: false,
	} {
		if got := threads.Recorded(object(t, body)); got != want {
			t.Errorf("Recorded(%s) = %v", body, got)
		}
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	o := threads.NewOwners()
	o.Record(ctx, "a", "beta-1", message("m1"))
	o.Record(ctx, "b", "", message("m2"))
	// the first claim wins, and only a message is claimed
	o.Record(ctx, "b", "beta-2", message("m1"))
	o.Record(ctx, "a", "", map[string]any{"type": "error", "id": "m3"})
	o.Record(ctx, "a", "", map[string]any{"type": "message", "id": ""})
	for _, tt := range []struct {
		name, body string
		status     int
		beta, left string
	}{
		{name: "none", body: `{}`},
		{name: "own", body: `{"thread":{"type":"continue","previous_message_id":"m1"}}`, beta: "beta-1"},
		{name: "own in extra_body", body: `{"extra_body":{"thread":{"type":"continue","previous_message_id":"m1"}}}`, beta: "beta-1"},
		{name: "another's", body: `{"thread":{"type":"continue","previous_message_id":"m2"}}`, status: 404},
		{name: "no one's", body: `{"thread":{"type":"continue","previous_message_id":"m3"}}`, status: 404},
		{name: "an empty id", body: `{"thread":{"type":"continue","previous_message_id":""}}`, status: 404},
		{name: "own and another's", body: `{"thread":{"type":"continue","previous_message_id":"m1"},"extra_body":{"thread":{"type":"continue","previous_message_id":"m2"}}}`, status: 404},
		{name: "no id", body: `{"thread":{"type":"continue"}}`},
		{name: "a malformed id", body: `{"thread":{"type":"continue","previous_message_id":5}}`},
		{name: "another type", body: `{"thread":{"type":"create","previous_message_id":"m2"}}`},
		{name: "compares own", body: `{"diagnostics":{"previous_message_id":"m1"}}`},
		{name: "compares another's", body: `{"diagnostics":{"previous_message_id":"m2"}}`, status: 403},
		{name: "compares before it continues", body: `{"diagnostics":{"previous_message_id":"m2"},"thread":{"type":"continue","previous_message_id":"m2"}}`, status: 403},
		{name: "compares another's in extra_body", body: `{"extra_body":{"diagnostics":{"previous_message_id":"m2"}}}`, status: 403},
		{name: "compares no one's", body: `{"diagnostics":{"previous_message_id":"m9","x":1},"extra_body":{"diagnostics":{"previous_message_id":"m8"},"y":2}}`,
			left: `{"diagnostics":{"previous_message_id":null,"x":1},"extra_body":{"diagnostics":{"previous_message_id":null},"y":2}}`},
	} {
		body := object(t, tt.body)
		beta, err := o.Check(ctx, "a", body)
		if status(err) != tt.status || err != nil && tt.status == 0 || beta != tt.beta {
			t.Errorf("%s: beta %q, err %v", tt.name, beta, err)
		}
		left, _ := json.Marshal(body)
		if tt.left != "" && string(left) != tt.left {
			t.Errorf("%s: left %s, want %s", tt.name, left, tt.left)
		}
	}
}

// The process forgets an owner after an hour, and the ones that expire first when it keeps too many.
func TestOwnersExpire(t *testing.T) {
	t.Parallel()
	ctx, c := context.Background(), &clock{time.Unix(1_765_000_000, 0)}
	o := threads.NewOwners(threads.WithClock(c.read))
	continues := func(id string) int {
		_, err := o.Check(ctx, "a", object(t, `{"thread":{"type":"continue","previous_message_id":"`+id+`"}}`))
		return status(err)
	}
	o.Record(ctx, "a", "", message("m0"))
	c.now = c.now.Add(time.Hour)
	if got := continues("m0"); got != 0 {
		t.Errorf("an hour on: %d", got)
	}
	c.now = c.now.Add(time.Second)
	if got := continues("m0"); got != 404 {
		t.Errorf("after an hour: %d", got)
	}
	for i := range 20_001 {
		c.now = c.now.Add(time.Millisecond)
		o.Record(ctx, "a", "", message(fmt.Sprintf("m%d", i+1)))
	}
	if first, second, last := continues("m1"), continues("m2"), continues("m20001"); first != 404 || second != 0 || last != 0 {
		t.Errorf("20,001 owners: the first %d, the second %d, the last %d", first, second, last)
	}
}

// The instances share the owners through Redis as LiteLLM writes them, and one that fails knows none.
func TestSharedOwners(t *testing.T) {
	t.Parallel()
	ctx, c := context.Background(), &clock{time.Unix(1_765_000_000, 0)}
	s := &shared{values: map[string]string{}}
	instance := func() *threads.Owners { return threads.NewOwners(threads.WithShared(s), threads.WithClock(c.read)) }
	one, two := instance(), instance()
	check := func(o *threads.Owners, owner, id string) (string, int) {
		beta, err := o.Check(ctx, owner, object(t, `{"thread":{"type":"continue","previous_message_id":"`+id+`"}}`))
		return beta, status(err)
	}

	one.Record(ctx, "key:a", "x,y", message("m1"))
	one.Record(ctx, "key:a", "", message("m2"))
	if got := s.values["anthropic_message_thread_owner:m1"]; got != `{"owner": "key:a", "anthropic_beta": "x,y"}` || s.ttl != time.Hour {
		t.Errorf("wrote %s for %v", got, s.ttl)
	}
	if got := s.values["anthropic_message_thread_owner:m2"]; got != `{"owner": "key:a", "anthropic_beta": null}` {
		t.Errorf("wrote %s", got)
	}
	if beta, st := check(two, "key:a", "m1"); beta != "x,y" || st != 0 {
		t.Errorf("the owner on another instance: %q %d", beta, st)
	}
	two.Record(ctx, "key:b", "", message("m1"))
	if _, st := check(two, "key:b", "m1"); st != 404 {
		t.Errorf("a second claim: %d", st)
	}

	// read owners are kept for ten minutes
	delete(s.values, "anthropic_message_thread_owner:m1")
	if _, st := check(two, "key:a", "m1"); st != 0 {
		t.Errorf("kept: %d", st)
	}
	c.now = c.now.Add(11 * time.Minute)
	if _, st := check(two, "key:a", "m1"); st != 404 {
		t.Errorf("after ten minutes: %d", st)
	}

	// another writes first, between the look-up and the claim
	racing := threads.NewOwners(threads.WithShared(&racer{shared: s, first: `{"owner": "key:c", "anthropic_beta": null}`}))
	racing.Record(ctx, "key:a", "", message("m3"))
	if _, st := check(racing, "key:a", "m3"); st != 404 {
		t.Errorf("a claim that came second: %d", st)
	}
	if _, st := check(racing, "key:c", "m3"); st != 0 {
		t.Errorf("the claim that came first: %d", st)
	}

	for _, broken := range []string{`nonsense`, `{"anthropic_beta": "x"}`, `{"owner": 5}`, `[]`} {
		s.values["anthropic_message_thread_owner:m4"] = broken
		if _, st := check(one, "key:a", "m4"); st != 404 {
			t.Errorf("%s owns: %d", broken, st)
		}
	}

	s.down = true
	three := instance()
	if _, st := check(three, "key:a", "m2"); st != 404 {
		t.Errorf("Redis down: %d, want the thread refused", st)
	}
	three.Record(ctx, "key:a", "z", message("m5"))
	if beta, st := check(three, "key:a", "m5"); beta != "z" || st != 0 {
		t.Errorf("claimed with Redis down: %q %d", beta, st)
	}
}

// racer has another instance claim every message just before it does.
type racer struct {
	*shared
	first string
}

func (r *racer) SetNX(ctx context.Context, key, value string, ttl time.Duration) error {
	r.values[key] = r.first
	return r.shared.SetNX(ctx, key, value, ttl)
}

func TestStreamedMessage(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		frame, id string
		settled   bool
	}{
		{"event: ping\ndata: {\"type\": \"ping\"}\n\n", "", false},
		{": keepalive\n\n", "", false},
		{"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\"}}\n\n", "m1", true},
		{"event: message_start\r\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\"}}\r\n\r\n", "m1", true},
		{"event: error\ndata: {\"type\":\"error\"}\n\n", "", true},
		{"data: {\"type\":\"message_start\"}\n\n", "", true},
	} {
		m, settled := threads.StreamedMessage([]byte(tt.frame))
		id, _ := m["id"].(string)
		if id != tt.id || settled != tt.settled {
			t.Errorf("%q: %q %v", tt.frame, id, settled)
		}
	}
}

func TestWithBeta(t *testing.T) {
	t.Parallel()
	join := func(v ...string) string { return strings.Join(v, "+") }
	got, _ := json.Marshal(threads.WithBeta(map[string]any{"x-a": "1", "Anthropic-Beta": "own"}, "b", join))
	if string(got) != `{"anthropic-beta":"own+b","x-a":"1"}` {
		t.Errorf("got %s", got)
	}
	if got, _ := json.Marshal(threads.WithBeta("not headers", "b", join)); string(got) != `{"anthropic-beta":"+b"}` {
		t.Errorf("got %s", got)
	}
}

// A provider that keeps no threads: a thread to continue cannot be served at all (404), a new one is
// served without it only with drop_params.
func TestRefuse(t *testing.T) {
	t.Parallel()
	thread := func(s string) any { return object(t, `{"thread":`+s+`}`)["thread"] }
	const continued, created = `{"type":"continue","previous_message_id":"m1"}`, `{"type":"create"}`
	for _, tt := range []struct {
		name    string
		thread  any
		drop    bool
		status  int
		class   string
		refused hook.Refusal
		code    string
	}{
		{name: "none"},
		{name: "continue", thread: thread(continued), status: 404, class: "NotFoundError", refused: hook.RefusedBeforeProvider, code: "thread_not_found"},
		{name: "continue with drop", thread: thread(continued), drop: true, status: 404, class: "NotFoundError", refused: hook.RefusedBeforeProvider, code: "thread_not_found"},
		{name: "new", thread: thread(created), status: 400, class: "BadRequestError", refused: hook.RefusedBeforeProvider, code: "thread_unsupported_request"},
		{name: "malformed", thread: thread(`{"type":"continue","previous_message_id":5}`), status: 400, class: "BadRequestError", refused: hook.RefusedBeforeProvider, code: "thread_unsupported_request"},
		{name: "new with drop", thread: thread(created), drop: true},
	} {
		err := threads.Refuse("azure", tt.thread, tt.drop)
		if tt.status == 0 {
			if err != nil {
				t.Errorf("%s: %v", tt.name, err)
			}
			continue
		}
		he, ok := errors.AsType[*hook.HTTPError](err)
		if !ok || he.StatusCode != tt.status || he.Class != tt.class || he.Refused != tt.refused {
			t.Errorf("%s: %#v", tt.name, err)
			continue
		}
		body := object(t, he.Detail.(string))
		e := body["error"].(map[string]any)
		if body["type"] != "error" || e["details"].(map[string]any)["error_code"] != tt.code || !strings.Contains(e["message"].(string), "provider azure") {
			t.Errorf("%s: %v", tt.name, body)
		}
	}
}
