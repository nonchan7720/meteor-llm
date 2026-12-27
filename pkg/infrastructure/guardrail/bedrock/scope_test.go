package bedrock_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/responsecache"
)

// maskingBedrock masks MASKME and blocks BLOCKME. The func gives the texts of each call since it was last asked.
func maskingBedrock(t *testing.T) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Content []struct{ Text struct{ Text string } }
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var texts []string
		outputs := []map[string]string{}
		for _, c := range body.Content {
			texts = append(texts, c.Text.Text)
			outputs = append(outputs, map[string]string{"text": strings.ReplaceAll(c.Text.Text, "MASKME", "{NAME}")})
		}
		all := strings.Join(texts, "|")
		mu.Lock()
		calls = append(calls, all)
		mu.Unlock()
		out := map[string]any{"action": "NONE", "outputs": []any{}, "assessments": []any{}}
		switch {
		case strings.Contains(all, "BLOCKME"):
			out = map[string]any{"action": "GUARDRAIL_INTERVENED", "outputs": []any{map[string]string{"text": "no"}},
				"assessments": []any{map[string]any{"wordPolicy": map[string]any{"customWords": []any{map[string]string{"match": "BLOCKME", "action": "BLOCKED"}}}}}}
		case strings.Contains(all, "FLAGME"):
			out["action"] = "GUARDRAIL_INTERVENED"
		case strings.Contains(all, "MASKME"):
			out = map[string]any{"action": "GUARDRAIL_INTERVENED", "outputs": outputs, "assessments": []any{map[string]any{
				"sensitiveInformationPolicy": map[string]any{"piiEntities": []any{map[string]string{"match": "MASKME", "type": "NAME", "action": "ANONYMIZED"}}}}}}
		}
		b, _ := json.Marshal(out)
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		seen := calls
		calls = nil
		return seen
	}
}

// Only the texts of the user's last message are checked, and written back at their places.
func TestLatestMessage(t *testing.T) {
	t.Parallel()
	url, calls := maskingBedrock(t)
	g := newGuardrail(t, url, nil)
	texts := []string{"old MASKME", "new MASKME", "as", "b"}
	out, err := g.ApplyGuardrail(t.Context(), guardrail.Inputs{Texts: texts, Latest: []int{1, 3}}, &hook.Request{}, guardrail.InputRequest)
	if seen := calls(); err != nil || !slices.Equal(out.Texts, []string{"old MASKME", "new {NAME}", "as", "b"}) || !slices.Equal(seen, []string{"new MASKME|b"}) {
		t.Errorf("%v, %v, calls %v", out.Texts, err, seen)
	}
	if texts[1] != "new MASKME" {
		t.Error("the texts of the caller changed")
	}
	req := &hook.Request{}
	out, err = guardrail.Apply(t.Context(), g, guardrail.Inputs{Texts: texts, Latest: []int{}}, req, guardrail.InputRequest, guardrail.PreCall)
	if seen := calls(); err != nil || len(out.Texts) != 4 || len(seen) != 0 {
		t.Errorf("%v, %v, calls %v", out.Texts, err, seen)
	}
	if info := req.GuardrailInformation; len(info) != 1 || info[0].GuardrailProvider != nil || info[0].GuardrailResponse != "allow" || info[0].GuardrailMode != "pre_call" {
		t.Errorf("logged %+v", info)
	}
}

// A session's texts are checked once: later requests have only the new ones checked, until something is masked,
// which has all of them checked.
func TestOnlyNewMessages(t *testing.T) {
	t.Parallel()
	for _, event := range []guardrail.EventHook{guardrail.PreCall, guardrail.DuringCall, guardrail.LoggingOnly} {
		url, calls := maskingBedrock(t)
		g := newGuardrail(t, url, nil)
		g.Base().Scanned = guardrail.NewScannedTexts(responsecache.NewMemory(time.Hour), time.Hour, "g")
		steps := []struct {
			texts        []string
			want, during string
		}{
			{[]string{"one"}, "one", "one"},
			{[]string{"one", "as", "two"}, "as|two", "as|two"},
			{[]string{"one", "as", "two"}, "", ""},
			{[]string{"one", "x FLAGME"}, "x FLAGME", "x FLAGME"},
			{[]string{"one", "x FLAGME"}, "x FLAGME", "x FLAGME"},
			{[]string{"one", "x MASKME"}, "x MASKME;one|x MASKME", "x MASKME;one|x MASKME"},
			{[]string{"MASKME"}, "MASKME;MASKME", "MASKME"},
			{[]string{"one", "x BLOCKME"}, "x BLOCKME", "x BLOCKME"},
			{[]string{"one", "x BLOCKME"}, "x BLOCKME", "x BLOCKME"},
		}
		for _, step := range steps {
			req := &hook.Request{Headers: http.Header{"X-Litellm-Session-Id": {"s"}}}
			out, err := guardrail.Apply(t.Context(), g, guardrail.Inputs{Texts: step.texts}, req, guardrail.InputRequest, event)
			want := step.want
			if event == guardrail.DuringCall {
				want = step.during
			}
			if got := strings.Join(calls(), ";"); got != want {
				t.Errorf("%s %v: calls %q, want %q", event, step.texts, got, want)
			}
			all := strings.Join(step.texts, "|")
			if blocked := strings.Contains(all, "BLOCKME"); blocked != guardrail.IsBlock(err) {
				t.Errorf("%s %v: %v", event, step.texts, err)
			} else if got := strings.Join(out.Texts, "|"); !blocked && got != strings.ReplaceAll(all, "MASKME", "{NAME}") {
				t.Errorf("%s %v: got %s", event, step.texts, got)
			}
			if len(req.GuardrailInformation) == 0 {
				t.Errorf("%s %v: nothing logged", event, step.texts)
			}
		}
	}
	// no session: everything, each time
	url, calls := maskingBedrock(t)
	g := newGuardrail(t, url, nil)
	g.Base().Scanned = guardrail.NewScannedTexts(responsecache.NewMemory(time.Hour), time.Hour, "g")
	for range 2 {
		if _, _, err := apply(t, g, []string{"one"}, guardrail.InputRequest); err != nil {
			t.Fatal(err)
		}
	}
	if seen := calls(); !slices.Equal(seen, []string{"one", "one"}) {
		t.Errorf("calls %v", seen)
	}
}
