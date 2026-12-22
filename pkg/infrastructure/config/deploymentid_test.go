package config_test

import (
	"regexp"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

// TestDeploymentIDs: the ids are those LiteLLM's Router gives the same configuration (yaml.safe_load,
// ProxyConfig._check_for_os_environ_vars, Router(model_list=[entry]).model_list[0]["model_info"]["id"]).
func TestDeploymentIDs(t *testing.T) {
	for k, v := range map[string]string{"K_T": "true", "K_F": " False ", "K_S": "sk-env", "K_N": "1.50"} {
		t.Setenv(k, v)
	}
	want := regexp.MustCompile(`(?m)^# id: (.*)$`).FindAllStringSubmatch(deploymentIDs, -1)
	cfg, err := config.Parse([]byte(deploymentIDs))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != len(want) {
		t.Fatalf("%d deployments, %d ids", len(ds), len(want))
	}
	for i, d := range ds {
		if w := want[i][1]; w == "random" {
			if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(d.ID) {
				t.Errorf("%s: id %q, want a random UUID", d.ModelName, d.ID)
			}
		} else if d.ID != w {
			t.Errorf("%s: id %q, want %q", d.ModelName, d.ID, w)
		}
	}
}

const deploymentIDs = `x-defaults: &defaults {api_key: k, timeout: 30, extra_headers: {a: "1"}}
x-more: &more {timeout: 5, seed: 1}
model_list:
# id: 2cb33c829e67c6d6f0e96904697f2a94c2ffbe40a9b64be34344bba05321b20f
- model_name: plain
  litellm_params: {model: openai/a, api_base: http://x/v1, api_key: k}
# id: 36eb56d8cd983ad0270e00c5928494c125acedbed81918fecfced203f9bbd4f6
- model_name: plain
  litellm_params: {api_key: k, model: openai/a, api_base: http://x/v1}
# id: 15bfd29a7d6b42728984151ed611998340035efe0aac5eafe45717dbc0f4cfc9
- model_name: 5
  litellm_params: {model: openai/a, api_key: k, api_version: "2024-10-21"}
# id: 8262ab55ba8c70be39f7f03994cec03ccb353ec00682b530193de380aa88cb55
- model_name: numbers
  litellm_params: {model: openai/a, api_key: k, timeout: 1, stream_timeout: 1.50, temperature: 1.0e-7, input_cost_per_token: 0.000001, x0: 1e3, x1: 1.0e+20, x2: 0x10, x3: 1_000, x4: 010, x5: -0.0, x6: .5, x7: 1.0e+400, x8: 0b11, x9: 1:30, x10: 1:30.5, x11: +7, x12: 08, x13: 1.}
# id: 743f8b54ba4dc42ff37d0910ab2787f320aafb1880bc0dfeb9bf022a373027a9
- model_name: words
  litellm_params: {model: openai/a, api_key: k, drop_params: true, y: yes, n: Off, nul: ~, nul2: , e: "", q: "true", inf: .inf, ninf: -.inf, nan: .nan, t: !!str 12}
# id: 6082428c31a867dd5004363081818ec99e606d14c3e2810f38cba45fd6742cc2
- model_name: nested
  litellm_params:
    model: openai/a
    api_key: k
    x-dict: {x-team: "日本\"é<&>/\u007f", b: 1, c: [1, 2.0, null, true, "a'b"], d: {e: [{f: .5}]}}
    tags: [a, "b'c", 'd"e', "f'g\"h", "日\n"]
    x-list: [a, "b'c", 1.5, null, true, {k: v, n: [1]}, []]
    extra_body: {}
    empty: []
# id: 09016d37648b406b40de97dcc25fc8a3243060538a73be94243e2e20949e0897
- model_name: keys
  litellm_params: {model: openai/a, api_key: k, x-dict: {5: x, true: y, null: z, 1.5: w, .inf: u}, inf: .inf}
# id: 9327e992e44f2b25fbd93a85fe0e82e67f319bef2220325b1826fc37fdb1c54d
- model_name: infinite
  litellm_params: {model: openai/a, api_key: k, a: .inf, l: [-.inf, 1], d: {k: .Inf}}
# id: c77c71d167de326c57881d211bb92f6aef82e969e1ac1c41f6d5e3ff925ba7b0
- model_name: env
  litellm_params: {model: openai/a, api_key: os.environ/K_S, drop_params: os.environ/K_T, f: os.environ/K_F, t: os.environ/K_N, extra_headers: {h: os.environ/K_S}, tags: [os.environ/K_S], l: [{m: os.environ/K_S}]}
# id: e5868726468889dc233f156d20d496334c61b6eea71469474ec0402456e83440
- model_name: merged
  litellm_params: {model: openai/a, <<: *defaults, timeout: 60}
# id: a48700c7954c87e51ca8ba822514e93e716dee276dd411587bc0b4707d80383f
- model_name: merged-two
  litellm_params: {<<: [*defaults, *more], model: openai/a}
# id: 99a6ac23faa6defeb281f7a68ea3b203bd4ac36019992620adbb8b64bb74d0d2
- model_name: times
  litellm_params: {model: openai/a, api_key: k, d1: 2024-10-21, d2: 2024-10-21 10:11:12, d3: 2024-10-21T10:11:12.5Z, d4: 2024-1-2 3:04:05 +9, l: [2024-10-21, 2024-10-21 10:11:00, 2024-10-21 10:11:12.5 -03:30, 2024-10-21 10:11:12Z], d: {k: 2024-10-21}}
# id: my-id
- model_name: with-id
  litellm_params: {model: openai/a, api_key: k}
  model_info: {id: my-id}
# id: 83
- model_name: int-id
  litellm_params: {model: openai/a, api_key: k}
  model_info: {id: 0123}
# id: 
- model_name: empty-id
  litellm_params: {model: openai/a, api_key: k}
  model_info: {id: ""}
# id: random
- model_name: null-id
  litellm_params: {model: openai/a, api_key: k}
  model_info: {id: }
# id: 08fcddc3339cce38482635c6df8fedd27d140798703fe35a45f672c1a5d530f8
- model_name: info
  litellm_params: {model: openai/a, api_key: k}
  model_info: {mode: chat}
`
