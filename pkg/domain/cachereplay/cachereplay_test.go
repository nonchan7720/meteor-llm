package cachereplay_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cachereplay"
	"github.com/nonchan7720/meteor-llm/pkg/shared/sse"
)

// goldenCase is a case of testdata/{chat,responses,messages}.json (testdata/gen/gen.py): the
// response LiteLLM's cache held and the body LiteLLM's proxy sent for the stream=true request that
// hit it.
type goldenCase struct {
	Name         string          `json:"name"`
	Model        string          `json:"model"`
	IncludeUsage bool            `json:"include_usage"`
	Created      int64           `json:"created"`
	Stored       json.RawMessage `json:"stored"`
	Body         string          `json:"body"`
}

func loadCases(t *testing.T, name string) []goldenCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []goldenCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatalf("%s has no cases", name)
	}
	return file.Cases
}

// body is the events as the client reads them.
func body(events []sse.Event) string {
	var b bytes.Buffer
	for _, ev := range events {
		b.Write(ev.Raw)
	}
	return b.String()
}

// compare reports the first event of got that is not the golden one.
func compare(t *testing.T, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	g, w := strings.Split(got, "\n\n"), strings.Split(want, "\n\n")
	for i := range max(len(g), len(w)) {
		var ge, we string
		if i < len(g) {
			ge = g[i]
		}
		if i < len(w) {
			we = w[i]
		}
		if ge != we {
			t.Fatalf("event %d differs:\n got: %s\nwant: %s", i, ge, we)
		}
	}
	t.Fatalf("the body differs:\n got: %q\nwant: %q", got, want)
}

// eventsOf is the events of a golden body, read back.
func eventsOf(t *testing.T, raw string) []sse.Event {
	t.Helper()
	r := sse.NewReader(strings.NewReader(raw))
	var out []sse.Event
	for {
		ev, err := r.Next()
		if err != nil {
			return out
		}
		out = append(out, ev)
	}
}

// billed is the cost the proxy wrote into the golden body's usage: the proxy prices the replayed
// usage, which is no part of the replay, so the test hands the replay the bill LiteLLM wrote.
func billed(t *testing.T, raw string, usage func(map[string]any) map[string]any) *float64 {
	t.Helper()
	for _, ev := range eventsOf(t, raw) {
		var data map[string]any
		if json.Unmarshal([]byte(ev.Data), &data) != nil {
			continue
		}
		if u := usage(data); u != nil {
			if c, ok := u["cost"].(float64); ok {
				return &c
			}
		}
	}
	return nil
}

func TestChat(t *testing.T) {
	for _, c := range loadCases(t, "chat.json") {
		name := c.Name
		if c.IncludeUsage {
			name += "/include_usage"
		}
		t.Run(name, func(t *testing.T) {
			cost := billed(t, c.Body, func(chunk map[string]any) map[string]any {
				if choices, _ := chunk["choices"].([]any); len(choices) > 0 {
					return nil
				}
				u, _ := chunk["usage"].(map[string]any)
				return u
			})
			events, err := cachereplay.Chat(c.Stored, cachereplay.ChatOptions{
				Model: c.Model, IncludeUsage: c.IncludeUsage, Created: c.Created, Cost: cost,
			})
			if err != nil {
				t.Fatal(err)
			}
			compare(t, body(events), c.Body)
			for _, ev := range events {
				if ev.Name != "" || !strings.HasPrefix(string(ev.Raw), "data: "+ev.Data+"\n\n") {
					t.Fatalf("event %+v is not a data line of its data", ev)
				}
			}
		})
	}
}

func TestResponses(t *testing.T) {
	for _, c := range loadCases(t, "responses.json") {
		t.Run(c.Name, func(t *testing.T) {
			cost := billed(t, c.Body, func(ev map[string]any) map[string]any {
				if ev["type"] != "response.completed" && ev["type"] != "response.incomplete" {
					return nil
				}
				resp, _ := ev["response"].(map[string]any)
				u, _ := resp["usage"].(map[string]any)
				return u
			})
			events, err := cachereplay.Responses(c.Stored, cachereplay.ResponsesOptions{Model: c.Model, Cost: cost})
			if err != nil {
				t.Fatal(err)
			}
			compare(t, body(events), c.Body)
			for i, ev := range events {
				var data struct {
					Type     string `json:"type"`
					Sequence int    `json:"sequence_number"`
				}
				if err := json.Unmarshal([]byte(ev.Data), &data); err != nil {
					t.Fatal(err)
				}
				if ev.Name != data.Type || data.Sequence != i {
					t.Fatalf("event %d is named %q, numbered %d: %s", i, ev.Name, data.Sequence, ev.Data)
				}
			}
		})
	}
}

func TestMessages(t *testing.T) {
	for _, c := range loadCases(t, "messages.json") {
		t.Run(c.Name, func(t *testing.T) {
			events, err := cachereplay.Messages(c.Stored, c.Model)
			if err != nil {
				t.Fatal(err)
			}
			compare(t, body(events), c.Body)
			want := eventsOf(t, c.Body)
			if len(events) != len(want) {
				t.Fatalf("%d events, want %d", len(events), len(want))
			}
			for i, ev := range events {
				if ev.Name != want[i].Name || ev.Data != want[i].Data {
					t.Fatalf("event %d is %q %q, want %q %q", i, ev.Name, ev.Data, want[i].Name, want[i].Data)
				}
			}
		})
	}
}

// TestChatWithoutCost checks that a replay given no bill leaves the cost out of the usage chunk,
// and only it.
func TestChatWithoutCost(t *testing.T) {
	cost := regexp.MustCompile(`,"cost":[-+.eE0-9]+`)
	for _, c := range loadCases(t, "chat.json") {
		if !c.IncludeUsage {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			events, err := cachereplay.Chat(c.Stored, cachereplay.ChatOptions{
				Model: c.Model, IncludeUsage: true, Created: c.Created,
			})
			if err != nil {
				t.Fatal(err)
			}
			compare(t, body(events), cost.ReplaceAllString(c.Body, ""))
		})
	}
}

// TestResponsesKeepStoredCost checks that a replay given no bill keeps the cost of the stored usage:
// LiteLLM's goldens bill the hit as it billed the miss that stored it.
func TestResponsesKeepStoredCost(t *testing.T) {
	for _, c := range loadCases(t, "responses.json") {
		t.Run(c.Name, func(t *testing.T) {
			events, err := cachereplay.Responses(c.Stored, cachereplay.ResponsesOptions{Model: c.Model})
			if err != nil {
				t.Fatal(err)
			}
			compare(t, body(events), c.Body)
		})
	}
}

func TestStoredNotObject(t *testing.T) {
	for _, stored := range []string{`[]`, `"x"`, `{"choices": 1}`, `{"choices": []}`, `{`, `{} {}`} {
		if _, err := cachereplay.Chat([]byte(stored), cachereplay.ChatOptions{}); err == nil {
			t.Errorf("Chat(%s) did not fail", stored)
		}
	}
	if _, err := cachereplay.Messages([]byte(`{"events": []}`), "m"); err == nil {
		t.Error("Messages of an entry without its events did not fail")
	}
	if _, err := cachereplay.Responses([]byte(`{"output": {}}`), cachereplay.ResponsesOptions{}); err == nil {
		t.Error("Responses of an output that is not a list did not fail")
	}
}
