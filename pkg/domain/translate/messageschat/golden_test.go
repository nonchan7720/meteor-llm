package messageschat

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// The golden cases come from LiteLLM itself: testdata/gen/gen.py runs every case through LiteLLM's code in its
// official image (the command is in its docstring) and records what LiteLLM does. Each test requires the same
// result here, generated ids and uuids aside.

type mcGoldenError struct {
	Class  string `json:"class"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

type mcRequestCase struct {
	Name  string         `json:"name"`
	Model string         `json:"model"`
	Body  map[string]any `json:"body"`
	Want  struct {
		Messages []any          `json:"messages"`
		Params   map[string]any `json:"params"`
		Model    string         `json:"model"`
		Error    *mcGoldenError `json:"error"`
	} `json:"want"`
}

type mcResponseCase struct {
	Name  string         `json:"name"`
	Model string         `json:"model"`
	Body  map[string]any `json:"body"`
	Chat  map[string]any `json:"chat"`
	Want  map[string]any `json:"want"`
}

type mcStreamEvent struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

type mcStreamCase struct {
	Name   string           `json:"name"`
	Model  string           `json:"model"`
	Body   map[string]any   `json:"body"`
	Chunks []map[string]any `json:"chunks"`
	Want   []mcStreamEvent  `json:"want"`
}

func mcLoad(t *testing.T, name string, into any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(into); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

var mcGeneratedID = regexp.MustCompile(`^(msg_)?[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// mcNormalized replaces the ids LiteLLM generates (msg_<uuid4>, a tool call's uuid4) with placeholders.
func mcNormalized(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = mcNormalized(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = mcNormalized(val)
		}
		return out
	case string:
		if m := mcGeneratedID.FindStringSubmatch(x); m != nil {
			return m[1] + "<uuid4>"
		}
	}
	return v
}

// mcCanon is v as canonical JSON (numbers as decoded, object keys sorted, ids normalized).
func mcCanon(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var plain any
	if err := dec.Decode(&plain); err != nil {
		t.Fatal(err)
	}
	out, err := json.MarshalIndent(mcNormalized(plain), "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func mcCheckError(t *testing.T, err error, want *mcGoldenError) {
	t.Helper()
	httpErr, ok := errors.AsType[*hook.HTTPError](err)
	if !ok {
		t.Fatalf("want *hook.HTTPError %d (%s), got %v", want.Status, want.Class, err)
	}
	if httpErr.StatusCode != want.Status || httpErr.Detail != want.Detail {
		t.Fatalf("want %d %q, got %d %q", want.Status, want.Detail, httpErr.StatusCode, httpErr.Detail)
	}
}

func TestGoldenRequests(t *testing.T) {
	var cases []mcRequestCase
	mcLoad(t, "requests.json", &cases)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			before := mcCanon(t, c.Body)
			messages, params, err := RequestToChat(c.Body, c.Model, translate.RequestOptions{})
			if mcCanon(t, c.Body) != before {
				t.Fatal("RequestToChat changed the body")
			}
			if c.Want.Error != nil {
				mcCheckError(t, err, c.Want.Error)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got, want := mcCanon(t, messages), mcCanon(t, c.Want.Messages); got != want {
				t.Errorf("messages\n got: %s\nwant: %s", got, want)
			}
			if got, want := mcCanon(t, params), mcCanon(t, c.Want.Params); got != want {
				t.Errorf("params\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func TestGoldenResponses(t *testing.T) {
	var cases []mcResponseCase
	mcLoad(t, "responses.json", &cases)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := ResponseFromChat(c.Chat, c.Body, c.Body["model"].(string))
			if raw, ok := c.Want["error"]; ok {
				var want mcGoldenError
				if err := json.Unmarshal([]byte(mcCanon(t, raw)), &want); err != nil {
					t.Fatal(err)
				}
				mcCheckError(t, err, &want)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if g, w := mcCanon(t, got), mcCanon(t, c.Want); g != w {
				t.Errorf("response\n got: %s\nwant: %s", g, w)
			}
		})
	}
}

func TestGoldenStreams(t *testing.T) {
	var cases []mcStreamCase
	mcLoad(t, "streams.json", &cases)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var got []mcStreamEvent
			emit := func(event string, data []byte) {
				dec := json.NewDecoder(bytes.NewReader(data))
				dec.UseNumber()
				var v any
				if err := dec.Decode(&v); err != nil {
					t.Fatalf("event %s: undecodable data %q: %v", event, data, err)
				}
				got = append(got, mcStreamEvent{Event: event, Data: v})
			}
			stream := NewStreamWrapper(c.Body, c.Body["model"].(string))
			for _, chunk := range c.Chunks {
				if err := stream.Chunk(chunk, emit); err != nil {
					t.Fatalf("Chunk: %v", err)
				}
			}
			if err := stream.Close(emit); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if g, w := mcCanon(t, got), mcCanon(t, c.Want); g != w {
				t.Errorf("events\n got: %s\nwant: %s", g, w)
			}
		})
	}
}
