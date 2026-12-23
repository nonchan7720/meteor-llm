package bedrock_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// maskingBedrock masks MASKME and blocks BLOCKME, and records the texts of each call.
func maskingBedrock(t *testing.T) (string, *[]string) {
	t.Helper()
	calls := &[]string{}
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
		*calls = append(*calls, all)
		out := map[string]any{"action": "NONE", "outputs": []any{}, "assessments": []any{}}
		switch {
		case strings.Contains(all, "BLOCKME"):
			out = map[string]any{"action": "GUARDRAIL_INTERVENED", "outputs": []any{map[string]string{"text": "no"}},
				"assessments": []any{map[string]any{"wordPolicy": map[string]any{"customWords": []any{map[string]string{"match": "BLOCKME", "action": "BLOCKED"}}}}}}
		case strings.Contains(all, "MASKME"):
			out = map[string]any{"action": "GUARDRAIL_INTERVENED", "outputs": outputs, "assessments": []any{map[string]any{
				"sensitiveInformationPolicy": map[string]any{"piiEntities": []any{map[string]string{"match": "MASKME", "type": "NAME", "action": "ANONYMIZED"}}}}}}
		}
		b, _ := json.Marshal(out)
		_, _ = io.WriteString(w, string(b))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, calls
}

// Only the texts of the user's last message are checked, and written back at their places.
func TestLatestMessage(t *testing.T) {
	t.Parallel()
	url, calls := maskingBedrock(t)
	g := newGuardrail(t, url, nil)
	texts := []string{"old MASKME", "new MASKME", "as", "b"}
	out, err := g.ApplyGuardrail(t.Context(), guardrail.Inputs{Texts: texts, Latest: []int{1, 3}}, &hook.Request{}, guardrail.InputRequest)
	if err != nil || !slices.Equal(out.Texts, []string{"old MASKME", "new {NAME}", "as", "b"}) || !slices.Equal(*calls, []string{"new MASKME|b"}) {
		t.Errorf("%v, %v, calls %v", out.Texts, err, *calls)
	}
	if texts[1] != "new MASKME" {
		t.Error("the texts of the caller changed")
	}
	req := &hook.Request{}
	out, err = guardrail.Apply(t.Context(), g, guardrail.Inputs{Texts: texts, Latest: []int{}}, req, guardrail.InputRequest, guardrail.PreCall)
	if err != nil || len(out.Texts) != 4 || len(*calls) != 1 {
		t.Errorf("%v, %v, calls %v", out.Texts, err, *calls)
	}
	if info := req.GuardrailInformation; len(info) != 1 || info[0].GuardrailProvider != nil || info[0].GuardrailResponse != "allow" || info[0].GuardrailMode != "pre_call" {
		t.Errorf("logged %+v", info)
	}
}
