package decisions_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/decisions"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

// The golden cases are LiteLLM's own answers (testdata/gen/gen.py runs them in its pinned image).

type goldenCase struct {
	Name          string            `json:"name"`
	Request       string            `json:"request"`
	ClientHeaders map[string]string `json:"client_headers"`
	BeforeRouting struct {
		OK bool `json:"ok"`
	} `json:"before_routing"`
	Status     int    `json:"status"`
	Response   string `json:"response"`
	Deployment *struct {
		Name         string          `json:"name"`
		Model        string          `json:"model"`
		ModelInfo    map[string]any  `json:"model_info"`
		DropParams   bool            `json:"drop_params"`
		ExtraHeaders json.RawMessage `json:"extra_headers"`
		Catalog      struct {
			Mode         *string `json:"mode"`
			BoxQuestions bool    `json:"box_questions"`
			Audio        bool    `json:"audio"`
			Video        bool    `json:"video"`
		} `json:"catalog"`
	} `json:"deployment"`
	Error *struct {
		Class   *string `json:"class"`
		Message string  `json:"message"`
	} `json:"error"`
	Upstream *struct {
		Headers map[string]string `json:"headers"`
		// HeaderOrder are the headers' names in the order LiteLLM sent them
		HeaderOrder []string `json:"header_order"`
		Body        string   `json:"body"`
		Reply       string   `json:"reply"`
	} `json:"upstream"`
	LogContent *string `json:"log_content"`
	Log        *struct {
		Kind     string `json:"kind"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
		TotalTokens      int64 `json:"total_tokens"`
	} `json:"log"`
}

func loadGolden[T any](t *testing.T, name string) []T {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []T `json:"cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return file.Cases
}

func goldenMessages(t *testing.T) *translatetest.Messages {
	t.Helper()
	return translatetest.LoadMessages(t, filepath.Join("testdata", "messages.golden.json"))
}

// goldenPending are the cases meteor-llm answers otherwise than LiteLLM, and why.
var goldenPending = map[string]string{
	// httpx refuses to write an infinity (APIConnectionError, 500); UpstreamBody writes Infinity, as
	// json.dumps does, and the caller sends it.
	"state_number_overflow": "a float too large for JSON",
}

func (c goldenCase) deployment() decisions.Deployment {
	g := c.Deployment
	provider, upstream, _ := strings.Cut(g.Model, "/")
	d := decisions.Deployment{Provider: provider, Model: g.Model, UpstreamModel: upstream}
	flag := func(name string) *bool {
		if b, ok := g.ModelInfo[name].(bool); ok {
			return &b
		}
		return nil
	}
	d.SupportsBoxQuestions = flag("supports_box_questions")
	d.SupportsAudioInput = flag("supports_audio_input")
	d.SupportsVideoInput = flag("supports_video_input")
	if m, ok := g.ModelInfo["mode"].(string); ok {
		d.Mode = &m
	}
	catalog := decisions.Catalog{BoxQuestions: g.Catalog.BoxQuestions, AudioInput: g.Catalog.Audio, VideoInput: g.Catalog.Video}
	if g.Catalog.Mode != nil {
		catalog.Mode = *g.Catalog.Mode
	}
	d.Catalog = &catalog
	return d
}

// options are the call's options as LiteLLM's proxy makes them: the body's extra_headers when it
// has the member, else the deployment's; drop_params the deployment's or the body's.
func (c goldenCase) options(t *testing.T) decisions.Options {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(c.Request), &body); err != nil {
		t.Fatal(err)
	}
	opts := decisions.Options{Deployment: c.deployment(), DropParams: c.Deployment.DropParams,
		ClientHeaders: http.Header{}}
	if raw, ok := body["extra_headers"]; ok {
		opts.ExtraHeaders = raw
	} else if len(c.Deployment.ExtraHeaders) > 0 {
		opts.ExtraHeaders = c.Deployment.ExtraHeaders
	}
	if string(body["drop_params"]) == "true" {
		opts.DropParams = true
	}
	for k, v := range c.ClientHeaders {
		opts.ClientHeaders.Add(k, v)
	}
	return opts
}

func (c goldenCase) liteLLMError(t *testing.T) translatetest.LiteLLMError {
	t.Helper()
	if c.Error == nil {
		t.Fatalf("status %d without an error", c.Status)
	}
	e := translatetest.LiteLLMError{Status: c.Status, Message: c.Error.Message}
	if c.Error.Class != nil {
		e.Class = *c.Error.Class
	}
	return e
}

// TestGoldenSystemOne runs each golden request through the package as meteor-llm's proxy does
// (ParseBody, CheckBeforeRouting, Validate, Prepare, the upstream call, ParseResponse) and requires
// LiteLLM's answer: its failures (status, class, how its logs group them), the upstream body byte
// for byte and its headers, the client's body byte for byte, and the logged message and tokens.
func TestGoldenSystemOne(t *testing.T) {
	messages := goldenMessages(t)
	for _, c := range loadGolden[goldenCase](t, "systemone.json") {
		t.Run(c.Name, func(t *testing.T) {
			reason, pending := goldenPending[c.Name]
			if pending {
				t.Skip(reason)
			}
			fail := func(err error) {
				t.Helper()
				if c.Status == http.StatusOK {
					t.Fatalf("unexpected error: %v", err)
				}
				messages.Check(t, c.Name, translatetest.CheckError(t, err, c.liteLLMError(t)))
			}
			body, err := decisions.ParseBody([]byte(c.Request))
			if err != nil {
				fail(err)
				return
			}
			if c.LogContent != nil && body.LogContent() != *c.LogContent {
				t.Errorf("log content\n got %s\nwant %s", body.LogContent(), *c.LogContent)
			}
			err = body.CheckBeforeRouting()
			if (err == nil) != c.BeforeRouting.OK {
				t.Fatalf("CheckBeforeRouting: %v, LiteLLM's verdict ok=%v", err, c.BeforeRouting.OK)
			}
			if err != nil {
				fail(err)
				return
			}
			req, err := body.Validate(c.options(t))
			if err != nil {
				fail(err)
				return
			}
			call, err := req.Prepare()
			if err != nil {
				fail(err)
				return
			}
			if c.Upstream == nil {
				t.Fatalf("LiteLLM sent nothing upstream (status %d)", c.Status)
			}
			if got := string(call.UpstreamBody()); got != c.Upstream.Body {
				t.Errorf("upstream body\n got %s\nwant %s", got, c.Upstream.Body)
			}
			checkUpstreamHeaders(t, decisions.RequestHeaders(call.Headers(), "ts-fake"), c.Upstream.HeaderOrder, c.Upstream.Headers)
			resp, err := call.ParseResponse([]byte(c.Upstream.Reply))
			if err != nil {
				fail(err)
				return
			}
			if c.Status != http.StatusOK {
				t.Fatalf("want status %d (%s), got the response %s", c.Status, c.Error.Message, resp.Body)
			}
			if string(resp.Body) != c.Response {
				t.Errorf("response\n got %s\nwant %s", resp.Body, c.Response)
			}
			if c.Log != nil {
				prompt, completion, total := resp.Usage.Tokens()
				if prompt != c.Log.PromptTokens || completion != c.Log.CompletionTokens || total != c.Log.TotalTokens {
					t.Errorf("tokens %d/%d/%d, want %d/%d/%d", prompt, completion, total,
						c.Log.PromptTokens, c.Log.CompletionTokens, c.Log.TotalTokens)
				}
			}
		})
	}
}

// checkUpstreamHeaders requires the headers LiteLLM sent: the same names (in any case, as HTTP
// has them) in the same order, with the same values.
func checkUpstreamHeaders(t *testing.T, got []decisions.Header, order []string, want map[string]string) {
	t.Helper()
	var names []string
	for _, h := range got {
		name := strings.ToLower(h.Name)
		names = append(names, name)
		// a value's spaces at either end are no part of it on the wire (the fake TypeSafe keeps
		// those at its end)
		if strings.TrimSpace(want[name]) != strings.TrimSpace(h.Value) {
			t.Errorf("header %s: %q, want %q", h.Name, h.Value, want[name])
		}
	}
	if strings.Join(names, ",") != strings.Join(order, ",") {
		t.Errorf("headers %v, want %v", names, order)
	}
}

// TestGoldenLogs requires every routed call's log to carry its one message, LogContent.
func TestGoldenLogs(t *testing.T) {
	for _, c := range loadGolden[goldenCase](t, "systemone.json") {
		if c.Log == nil {
			continue
		}
		if len(c.Log.Messages) != 1 || c.Log.Messages[0].Role != "user" || c.LogContent == nil ||
			c.Log.Messages[0].Content != *c.LogContent {
			t.Errorf("%s: logged messages %+v, want one user message of the log content", c.Name, c.Log.Messages)
		}
	}
}

type headersCase struct {
	ExtraHeaders json.RawMessage `json:"extra_headers"`
	DropParams   bool            `json:"drop_params"`
	Outbound     [][2]string     `json:"outbound"`
	Request      [][2]string     `json:"request"`
	Error        []struct {
		Loc []any `json:"loc"`
	} `json:"error"`
}

func TestGoldenExtraHeaders(t *testing.T) {
	for _, c := range loadGolden[headersCase](t, "headers.json") {
		name := string(c.ExtraHeaders) + map[bool]string{true: " drop"}[c.DropParams]
		got, err := decisions.ExtraHeaders(c.ExtraHeaders, c.DropParams)
		if c.Error != nil {
			if err == nil {
				t.Errorf("%s: want an error, got %v", name, got)
			} else {
				translatetest.CheckError(t, err, translatetest.LiteLLMError{Status: 400, Class: "BadRequestError",
					Message: "Invalid Decisions request: extra_headers"})
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if g, w := pairs(got), c.Outbound; !equalPairs(g, w) {
			t.Errorf("%s: headers %v, want %v", name, g, w)
		}
		if g, w := pairs(decisions.RequestHeaders(got, "ts-key")), c.Request; !equalPairs(g, w) {
			t.Errorf("%s: request headers %v, want %v", name, g, w)
		}
	}
}

func pairs(headers []decisions.Header) [][2]string {
	out := make([][2]string, len(headers))
	for i, h := range headers {
		out[i] = [2]string{h.Name, h.Value}
	}
	return out
}

func equalPairs(a, b [][2]string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestGoldenModels(t *testing.T) {
	for _, c := range loadGolden[struct {
		Model        string  `json:"model"`
		Mode         *string `json:"mode"`
		BoxQuestions bool    `json:"box_questions"`
		Audio        bool    `json:"audio"`
		Video        bool    `json:"video"`
	}](t, "models.json") {
		want := decisions.Catalog{BoxQuestions: c.BoxQuestions, AudioInput: c.Audio, VideoInput: c.Video}
		if c.Mode != nil {
			want.Mode = *c.Mode
		}
		if got := decisions.TypeSafeCatalog(c.Model); got != want {
			t.Errorf("%s: %+v, want %+v", c.Model, got, want)
		}
	}
}
