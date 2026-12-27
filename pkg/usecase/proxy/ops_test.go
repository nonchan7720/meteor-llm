package proxy_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// storedOps are the calls on a stored response.
var storedOps = []proxy.OpInput{
	{CallType: hook.CallTypeGetResponses, Method: http.MethodGet},
	{CallType: hook.CallTypeDeleteResponses, Method: http.MethodDelete},
	{CallType: hook.CallTypeCancelResponses, Method: http.MethodPost, Suffix: "/cancel"},
	{CallType: hook.CallTypeListInputItems, Method: http.MethodGet, Suffix: "/input_items"},
}

const failed = `{"error":{"message":"up","type":"up_type","param":null,"code":"up_code"}}`

// run makes the call in on resp_1 of the deployment dep.
func (e *env) run(t *testing.T, in proxy.OpInput, dep string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	in.ResponseID, in.Header = llm.EncodeResponseID("openai", dep, "resp_1"), http.Header{}
	w := httptest.NewRecorder()
	return w, e.svc.ResponsesOp(t.Context(), in, w)
}

func (e *env) sentTo() []string {
	e.gw.mu.Lock()
	defer e.gw.mu.Unlock()
	var out []string
	for _, r := range e.gw.reqs {
		out = append(out, r.Deployment.ID)
	}
	return out
}

// A failure of a call on a stored response cools its deployment down as any call's does, but for a 404.
func TestStoredOpFailuresCount(t *testing.T) {
	t.Parallel()
	for _, op := range storedOps {
		for _, tt := range []struct {
			status, calls int
			next          string
		}{
			{http.StatusTooManyRequests, 1, "gpt-dep-2"},
			{http.StatusUnauthorized, 1, "gpt-dep-2"},
			{http.StatusInternalServerError, 1, "gpt-dep"},
			{http.StatusInternalServerError, 5, "gpt-dep-2"},
			{http.StatusNotFound, 6, "gpt-dep"},
		} {
			e := newEnv(t)
			e.gw.reply = reply(tt.status, "application/json", failed)
			for range tt.calls {
				w, err := e.run(t, op, "gpt-dep")
				if svc, ok := errors.AsType[*hook.ServiceError](err); !ok || svc.StatusCode != tt.status || w.Header().Get("x-litellm-model-id") != "gpt-dep" {
					t.Fatalf("%s %d: %v, %v", op.CallType, tt.status, err, w.Header())
				}
			}
			if n := len(e.sentTo()); n != tt.calls {
				t.Errorf("%s %d: sent %d times, want %d", op.CallType, tt.status, n, tt.calls)
			}
			e.gw.reply = reply(200, "application/json", storedReply)
			if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`); err != nil {
				t.Fatal(err)
			}
			if req, _ := e.gw.last(t); req.Deployment.ID != tt.next {
				t.Errorf("%s: after %d times %d the group's next call went to %s, want %s", op.CallType, tt.calls, tt.status, req.Deployment.ID, tt.next)
			}
			// a deployment that cools down still answers for what it stores
			if _, err := e.run(t, op, "gpt-dep"); err != nil {
				t.Errorf("%s after %d: %v", op.CallType, tt.status, err)
			}
			if req, _ := e.gw.last(t); req.Deployment.ID != "gpt-dep" {
				t.Errorf("%s: sent to %s", op.CallType, req.Deployment.ID)
			}
			e.flush(t)
			if len(e.rec.failures) != tt.calls {
				t.Fatalf("%s %d: %d failures logged, want %d", op.CallType, tt.status, len(e.rec.failures), tt.calls)
			}
			if p := e.rec.failures[0].Payload; p.ModelGroup != "gpt-dep" || p.ModelID != "gpt-dep" || p.CallType != string(op.CallType) {
				t.Errorf("logged %s %s %s", p.CallType, p.ModelGroup, p.ModelID)
			}
		}
	}
}

func TestStoredOpFallsBack(t *testing.T) {
	t.Parallel()
	for _, op := range storedOps {
		for _, fromBody := range []bool{false, true} {
			s := router.DefaultSettings()
			var err error
			if s.Fallbacks, err = router.ParseFallbacks([]any{map[string]any{"gpt-dep": []any{"claude", "gpt-b"}}}); err != nil {
				t.Fatal(err)
			}
			if fromBody {
				s.Fallbacks = router.FallbackList{}
				op.Body = []byte(`{"fallbacks":["claude","gpt-b"],"model":"gpt","input":"not used"}`)
			}
			e := routedEnv(t, s)
			answer := storedReply
			if op.CallType == hook.CallTypeListInputItems {
				answer = `{"object":"list","data":[]}`
			}
			e.gw.reply = replies(reply(404, "application/json", failed), reply(200, "application/json", answer))
			w, err := e.run(t, op, "gpt-dep")
			if err != nil {
				t.Fatalf("%s: %v", op.CallType, err)
			}
			// the Anthropic deployment has no response to ask for
			if got := e.sentTo(); !slices.Equal(got, []string{"gpt-dep", "gpt-b-dep"}) {
				t.Errorf("%s: sent to %v", op.CallType, got)
			}
			if req, _ := e.gw.last(t); req.Path != "/responses/resp_1"+op.Suffix {
				t.Errorf("%s: %s", op.CallType, req.Path)
			}
			h := w.Header()
			if h.Get("x-litellm-model-id") != "gpt-b-dep" || h.Get("x-litellm-attempted-fallbacks") != "1" || h.Get("x-litellm-attempted-retries") != "0" {
				t.Errorf("%s: headers %v", op.CallType, h)
			}
			if op.CallType == hook.CallTypeGetResponses {
				if id := decode(t, w.Body.Bytes())["id"]; id != llm.EncodeResponseID("openai", "gpt-b-dep", "resp_up") {
					t.Errorf("id %v", id)
				}
			}
			e.flush(t)
			if len(e.rec.failures) != 1 || len(e.rec.successes) != 1 {
				t.Fatalf("%s: %d failures and %d successes logged", op.CallType, len(e.rec.failures), len(e.rec.successes))
			}
			if f, s := e.rec.failures[0].Payload, e.rec.successes[0].Payload; f.ModelGroup != "gpt-dep" || f.ModelID != "gpt-dep" || s.ModelGroup != "gpt-b" || s.ModelID != "gpt-b-dep" {
				t.Errorf("%s: logged %s %s, then %s %s", op.CallType, f.ModelGroup, f.ModelID, s.ModelGroup, s.ModelID)
			}
		}
	}
}

func TestStoredOpRetryPolicy(t *testing.T) {
	t.Parallel()
	for _, op := range storedOps {
		s := router.DefaultSettings()
		s.RetryPolicy = router.RetryPolicy{"InternalServerErrorRetries": 1}
		e := routedEnv(t, s)
		e.gw.reply = replies(reply(500, "application/json", failed), reply(200, "application/json", storedReply))
		w, err := e.run(t, op, "gpt-dep")
		if err != nil || !slices.Equal(e.sentTo(), []string{"gpt-dep", "gpt-dep"}) {
			t.Fatalf("%s: sent to %v, %v", op.CallType, e.sentTo(), err)
		}
		if h := w.Header(); h.Get("x-litellm-attempted-retries") != "1" || h.Get("x-litellm-max-retries") != "1" {
			t.Errorf("%s: headers %v", op.CallType, h)
		}
		e.gw.reply = reply(500, "application/json", failed)
		op.Body = []byte(`{"num_retries":0}`)
		if _, err := e.run(t, op, "gpt-dep"); err == nil || len(e.sentTo()) != 3 {
			t.Errorf("%s with num_retries 0: sent to %v, %v", op.CallType, e.sentTo(), err)
		}
		e.flush(t)
		if len(e.rec.failures) != 2 || len(e.rec.successes) != 1 {
			t.Errorf("%s: %d failures and %d successes logged", op.CallType, len(e.rec.failures), len(e.rec.successes))
		}
	}
}

// A call that is refused reaches no deployment, and does not count.
func TestStoredOpRefusedDoesNotCount(t *testing.T) {
	t.Parallel()
	e := newOwnedEnv(t, nil)
	id := e.made(t, aliceKey)
	e.gw.reply = reply(http.StatusTooManyRequests, "application/json", failed)
	before := e.sent()
	for _, op := range storedOps {
		for range 6 {
			w, err := e.op(bobKey, op.CallType, id)
			if err == nil || strings.Contains(err.Error(), "gpt-dep") {
				t.Fatalf("%s: %v", op.CallType, err)
			}
			for k := range w.Header() {
				if strings.HasPrefix(strings.ToLower(k), "x-litellm-model") || strings.HasPrefix(strings.ToLower(k), "x-litellm-attempted") {
					t.Errorf("%s: the refusal tells %s", op.CallType, k)
				}
			}
		}
	}
	if e.sent() != before {
		t.Errorf("%d refused calls were sent", e.sent()-before)
	}
	e.gw.reply = reply(200, "application/json", storedReply)
	if _, err := e.as(aliceKey, `{"model":"gpt","input":"x"}`); err != nil {
		t.Fatal(err)
	}
	if req, _ := e.gw.last(t); req.Deployment.ID != "gpt-dep" {
		t.Errorf("the next call went to %s", req.Deployment.ID)
	}
}

func TestStoredOpRequests(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		op          int
		query, want string
		refused     string
	}{
		{0, "", "", ""},
		{0, "include=a&foo=1&include[]=c&include=b&include_obfuscation=true&stream=false&starting_after=x", "include=a&include=b&include%5B%5D=c&include_obfuscation=true", ""},
		{0, "starting_after=07&stream=True", "stream=true&starting_after=7", ""},
		{0, "stream=1", "", "Invalid 'stream': expected true or false, got '1'"},
		{0, "stream=true&starting_after=-1", "", "Invalid 'starting_after': expected an integer >= 0, got '-1'"},
		{1, "include=a", "", ""},
		{2, "include=a", "", ""},
		{3, "", "limit=20&order=desc", ""},
		{3, "limit=007&include=a,b&include[]=c&before=z&order=asc&foo=1", "before=z&include%5B%5D=a&include%5B%5D=b&include%5B%5D=c&limit=7&order=asc", ""},
		{3, "limit=&order=&after=", "limit=20&order=desc", ""},
		{3, "limit=x", "", "Invalid 'limit': expected an integer >= 0, got 'x'"},
		{3, "order=up", "", "Invalid 'order': expected asc or desc, got 'up'"},
		{3, "after=a&after=b", "", "Invalid 'after': expected a single item id, got ['a', 'b']"},
	} {
		e := newEnv(t)
		e.gw.reply = reply(200, "application/json", storedReply)
		op := storedOps[tt.op]
		op.Query = tt.query
		_, err := e.run(t, op, "gpt-dep")
		if tt.refused != "" {
			he, ok := errors.AsType[*hook.HTTPError](err)
			if !ok || he.StatusCode != http.StatusBadRequest || he.Detail != tt.refused || len(e.sentTo()) != 0 {
				t.Errorf("%s ?%s: %v, sent to %v", op.CallType, tt.query, err, e.sentTo())
			}
			continue
		}
		if err != nil {
			t.Errorf("%s ?%s: %v", op.CallType, tt.query, err)
			continue
		}
		req, _ := e.gw.last(t)
		body := ""
		if op.CallType == hook.CallTypeCancelResponses {
			body = "{}"
		}
		if req.Query != tt.want || string(req.Body) != body || req.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s ?%s: sent ?%s %q %v", op.CallType, tt.query, req.Query, req.Body, req.Header)
		}
	}
}

// With drop_params, a parameter that is not valid is left out.
func TestStoredOpDropsParams(t *testing.T) {
	t.Parallel()
	e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt", ID: "gpt-dep", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o", DropParams: llm.DropParams{Default: true}},
	}))
	e.gw.reply = reply(200, "application/json", storedReply)
	for query, want := range map[string]string{"stream=1": "", "stream=true&starting_after=x": "stream=true"} {
		op := storedOps[0]
		op.Query = query
		if _, err := e.run(t, op, "gpt-dep"); err != nil {
			t.Fatal(err)
		}
		if req, _ := e.gw.last(t); req.Query != want {
			t.Errorf("?%s: sent ?%s", query, req.Query)
		}
	}
	op := storedOps[3]
	op.Query = "limit=x&order=up&after=a&after=b"
	if _, err := e.run(t, op, "gpt-dep"); err != nil {
		t.Fatal(err)
	}
	if req, _ := e.gw.last(t); req.Query != "limit=20&order=desc" {
		t.Errorf("sent ?%s", req.Query)
	}
}

func TestStoredOpUnreadableBody(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"nojson", "[1]"} {
		e := newEnv(t)
		op := storedOps[2]
		op.Body = []byte(body)
		_, err := e.run(t, op, "gpt-dep")
		if he, ok := errors.AsType[*hook.HTTPError](err); !ok || he.StatusCode != http.StatusBadRequest || he.Param != "request_body" || len(e.sentTo()) != 0 {
			t.Errorf("%s: %v, sent to %v", body, err, e.sentTo())
		}
	}
}

// A provider that does not answer fails the call as LiteLLM's does, and a response read whole is waited for
// whatever the timeout of its deployment.
func TestStoredOpUnanswered(t *testing.T) {
	t.Parallel()
	const refused, late = "refused", "late"
	for _, tt := range []struct {
		op     int
		query  string
		how    string
		status int
		class  string
	}{
		{0, "", refused, 500, "InternalServerError"}, {1, "", refused, 500, "InternalServerError"},
		{2, "", refused, 500, "InternalServerError"}, {3, "", refused, 500, "InternalServerError"},
		{0, "stream=true", late, 408, ""}, {1, "", late, 500, "InternalServerError"},
		{2, "", late, 408, ""}, {3, "", late, 500, "InternalServerError"},
	} {
		e := newEnv(t)
		e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
			if tt.how == late {
				return nil, context.DeadlineExceeded
			}
			return nil, errors.New("connection refused")
		}
		op := storedOps[tt.op]
		op.Query = tt.query
		_, err := e.run(t, op, "gpt-dep")
		svc, ok := errors.AsType[*hook.ServiceError](err)
		if !ok || svc.StatusCode != tt.status || svc.Class != tt.class {
			t.Errorf("%s ?%s %s: %#v", op.CallType, tt.query, tt.how, err)
		}
		req, _ := e.gw.last(t)
		if whole := tt.op == 0 && tt.query == ""; (req.Deployment.Timeout == 600*time.Second) != whole || req.Stream != (tt.query != "") {
			t.Errorf("%s ?%s: timeout %v, stream %v", op.CallType, tt.query, req.Deployment.Timeout, req.Stream)
		}
	}
}

const (
	storedCreated   = "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":1,\"model\":\"gpt-up\",\"status\":\"in_progress\",\"output\":[]}}\n\n"
	storedCompleted = "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":1,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-up\",\"status\":\"completed\",\"output\":[]}}\n\n"
	storedFailed    = "event: response.failed\ndata: {\"type\":\"response.failed\",\"sequence_number\":1,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"model\":\"gpt-up\",\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"boom\"},\"output\":[]}}\n\n"
	storedError     = "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"boom\",\"sequence_number\":0}\n\n"
)

// How the stream of a stored response ends is logged, and a stream that breaks off is ended for the client; none of it
// counts as the deployment's failure.
func TestStoredStreamEnds(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, stream string
		broken       bool
		class, code  string
		closed       bool
	}{
		{name: "completed", stream: storedCreated + storedCompleted},
		{name: "from its end on"},
		{name: "failed", stream: storedCreated + storedFailed, class: "InternalServerError", code: "server_error"},
		{name: "error", stream: storedError, class: "MidStreamFallbackError", code: "500"},
		{name: "cut", stream: storedCreated, class: "APIConnectionError", code: "500", closed: true},
		{name: "broken", stream: storedCreated, broken: true, class: "APIConnectionError", code: "500", closed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.gw.reply = func(context.Context, llm.UpstreamRequest) (*llm.UpstreamResponse, error) {
				var body io.Reader = strings.NewReader(tt.stream)
				if tt.broken {
					body = io.MultiReader(body, failingReader{})
				}
				return &llm.UpstreamResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}, nil
			}
			op := storedOps[0]
			op.Query = "stream=true"
			for range 6 {
				w, err := e.run(t, op, "gpt-dep")
				if err != nil {
					t.Fatal(err)
				}
				out := w.Body.String()
				if got := strings.Contains(out, "event: response.failed") && !strings.Contains(out, "boom"); got != tt.closed {
					t.Fatalf("answered %s", out)
				}
				if tt.closed && (!strings.Contains(out, `"sequence_number":1`) || !strings.Contains(out, `"model":"gpt-up"`) || strings.Contains(out, `"resp_1"`)) {
					t.Errorf("ended with %s", out)
				}
			}
			e.gw.reply = reply(200, "application/json", storedReply)
			if _, err := e.create(t, hook.CallTypeResponses, `{"model":"gpt","input":"x"}`); err != nil {
				t.Fatal(err)
			}
			if req, _ := e.gw.last(t); req.Deployment.ID != "gpt-dep" {
				t.Error("the deployment cools down")
			}
			e.flush(t)
			if tt.class == "" {
				if len(e.rec.failures) != 0 {
					t.Errorf("logged %v", e.rec.failures[0].Err)
				}
				return
			}
			if len(e.rec.failures) != 6 {
				t.Fatalf("%d failures logged", len(e.rec.failures))
			}
			if ei := e.rec.failures[0].Payload.ErrorInformation; ei.ErrorClass != tt.class || ei.ErrorCode != tt.code {
				t.Errorf("logged %s %s, want %s %s", ei.ErrorClass, ei.ErrorCode, tt.class, tt.code)
			}
		})
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
