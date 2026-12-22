package responsesparams_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/nativeparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/responsesparams"
)

// golden is what LiteLLM sends for each probe (pkg/domain/cost/testdata/gen/responses.py): the
// deployments of a scenario share a Router, and an outcome is "as asked", the parameters sent or the
// message of the refusal, for the probes without drop_params and then with it.
type golden struct {
	Probes    []map[string]any    `json:"probes"`
	Outcomes  [][]json.RawMessage `json:"outcomes"`
	Scenarios [][]struct {
		Model     string         `json:"model"`
		ModelInfo map[string]any `json:"model_info"`
		Outcomes  int            `json:"outcomes"`
	} `json:"scenarios"`
}

func decode(t *testing.T, data []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		t.Fatal(err)
	}
}

// Every model of OpenAI's and Azure's the cost map has, names it has not, and deployments that say
// what theirs takes: each gets the parameters LiteLLM sends it, or its refusal.
func TestMapAsLiteLLM(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../cost/testdata/responses_params.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	decode(t, data, &g)
	for n, scenario := range g.Scenarios {
		deployments := make([]llm.Deployment, len(scenario))
		registered := make([]cost.Registration, len(scenario))
		for i, d := range scenario {
			provider, model, _ := strings.Cut(d.Model, "/")
			id, _ := d.ModelInfo["id"].(string)
			deployments[i] = llm.Deployment{Provider: llm.Provider(provider), UpstreamModel: model, Info: d.ModelInfo}
			registered[i] = cost.Registration{Provider: provider, Model: model, ID: id, Info: d.ModelInfo}
		}
		capabilities := cost.Default().Capabilities(registered)
		for i, d := range scenario {
			for j, want := range g.Outcomes[d.Outcomes] {
				probe, drop := g.Probes[j%len(g.Probes)], j >= len(g.Probes)
				got, err := responsesparams.Map(nativeparams.Responses(probe, nil), deployments[i], responsesparams.Options{Capabilities: capabilities, DropParams: drop})
				if diff := differs(t, probe, got, err, want, d.Model); diff != "" {
					t.Errorf("scenario %d, %s %v, probe %v, drop_params %v: %s", n, d.Model, d.ModelInfo, probe, drop, diff)
				}
			}
		}
	}
}

// differs is how what Map made of the probe differs from the outcome of LiteLLM's.
func differs(t *testing.T, probe, got map[string]any, err error, outcome json.RawMessage, model string) string {
	t.Helper()
	var want struct {
		Sent  map[string]any `json:"sent"`
		Error string         `json:"error"`
	}
	if string(outcome) == `"as asked"` {
		want.Sent = probe
	} else {
		decode(t, outcome, &want)
	}
	if want.Error != "" {
		_, name, _ := strings.Cut(model, "/")
		message := strings.ReplaceAll(want.Error, "{model}", strings.TrimPrefix(name, "responses/"))
		he, ok := errors.AsType[*hook.HTTPError](err)
		if !ok || he.StatusCode != http.StatusBadRequest || he.Class != "UnsupportedParamsError" || he.Detail != message {
			return "error " + errorText(err) + ", want " + message
		}
		return ""
	}
	if err != nil {
		return "refused: " + errorText(err)
	}
	// through JSON, as it is sent
	b, _ := json.Marshal(got)
	var sent map[string]any
	decode(t, b, &sent)
	if !reflect.DeepEqual(sent, want.Sent) {
		w, _ := json.Marshal(want.Sent)
		return "sent " + string(b) + ", want " + string(w)
	}
	return ""
}

func errorText(err error) string {
	if err == nil {
		return "none"
	}
	return err.Error()
}

// The settings' rounding serves a deployment that sets none, and the request itself is not changed.
func TestMapRounding(t *testing.T) {
	t.Parallel()
	info := map[string]any{"supports_reasoning": true, "reasoning_effort_levels": []any{"low", "high"}}
	capabilities := cost.Default().Capabilities([]cost.Registration{{Provider: "openai", Model: "m", Info: info}})
	for rounding, want := range map[string]string{"": "high", "up": "high", " DOWN ": "low", "sideways": "high"} {
		body := map[string]any{"reasoning": map[string]any{"effort": "medium", "summary": "auto"}}
		d := llm.Deployment{Provider: llm.ProviderOpenAI, UpstreamModel: "m", Info: info, EffortRounding: rounding}
		got, err := responsesparams.Map(body, d, responsesparams.Options{Capabilities: capabilities})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got["reasoning"], map[string]any{"effort": want, "summary": "auto"}) {
			t.Errorf("rounding %q: reasoning %v, want effort %s", rounding, got["reasoning"], want)
		}
		if !reflect.DeepEqual(body["reasoning"], map[string]any{"effort": "medium", "summary": "auto"}) {
			t.Errorf("the request was changed: %v", body)
		}
	}
}
