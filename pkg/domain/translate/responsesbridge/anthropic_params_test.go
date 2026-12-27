package responsesbridge

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Ported from LiteLLM test_anthropic_chat_transformation.py (test_map_tool_choice*).
func TestRbMapToolChoice(t *testing.T) {
	tests := []struct {
		name     string
		choice   any
		parallel any
		want     string
	}{
		{"none with parallel tool use", "none", true, `{"type": "none"}`},
		{"string auto", "auto", nil, `{"type": "auto"}`},
		{"string required", "required", nil, `{"type": "any"}`},
		{"named function", map[string]any{"type": "function", "function": map[string]any{"name": "my_tool"}}, nil,
			`{"type": "tool", "name": "my_tool"}`},
		{"dict auto", map[string]any{"type": "auto"}, nil, `{"type": "auto"}`},
		{"dict required", map[string]any{"type": "required"}, nil, `{"type": "any"}`},
		{"dict none", map[string]any{"type": "none"}, nil, `{"type": "none"}`},
		{"function without a name", map[string]any{"type": "function"}, nil, `null`},
		{"parallel false disables parallel tool use", "auto", false,
			`{"type": "auto", "disable_parallel_tool_use": true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mapToolChoice(tt.choice, tt.parallel)
			if got == nil {
				testEqualJSON(t, nil, tt.want)
				return
			}
			testEqualJSON(t, got, tt.want)
		})
	}
}

// Ported from LiteLLM test_anthropic_chat_transformation.py
// (test_reasoning_effort_maps_to_budget_thinking_for_non_opus_4_6,
// test_reasoning_effort_xhigh_max_maps_to_budget_on_budget_model,
// test_reasoning_effort_minimal_floors_at_anthropic_provider_minimum,
// test_reasoning_effort_accepts_dict_shape_for_non_adaptive_model,
// test_reasoning_effort_does_not_set_output_config_for_older_models).
func TestRbReasoningEffortOnBudgetModels(t *testing.T) {
	budgets := map[string]int64{"low": 1024, "medium": 2048, "high": 4096, "minimal": 1024, "xhigh": 8192, "max": 16384}
	for effort, budget := range budgets {
		t.Run(effort, func(t *testing.T) {
			got, err := mapAnthropicParams("claude-sonnet-4-5-20250929", map[string]any{"reasoning_effort": effort}, translate.RequestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			testEqualJSON(t, got["thinking"], `{"type": "enabled", "budget_tokens": `+strconv.FormatInt(budget, 10)+`}`)
			if _, has := got["output_config"]; has {
				t.Errorf("output_config set: %v", got["output_config"])
			}
			if _, has := got["reasoning_effort"]; has {
				t.Error("reasoning_effort left in the parameters")
			}
		})
	}
	for _, effort := range []any{"low", map[string]any{"effort": "low"}, map[string]any{"effort": "low", "summary": "concise"}} {
		got, err := mapAnthropicParams("claude-sonnet-4-5-20250929", map[string]any{"reasoning_effort": effort}, translate.RequestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		testEqualJSON(t, got["thinking"], `{"type": "enabled", "budget_tokens": 1024}`)
	}
	for _, model := range []string{"claude-sonnet-4-5-20250929", "claude-3-7-sonnet-20250219", "claude-opus-4-5-20251101"} {
		got, err := mapAnthropicParams(model, map[string]any{"reasoning_effort": "high"}, translate.RequestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, has := got["output_config"]; has {
			t.Errorf("%s: output_config set", model)
		}
	}
}

// Ported from LiteLLM test_anthropic_chat_transformation.py
// (test_reasoning_effort_maps_to_adaptive_thinking_for_claude_4_6_models,
// test_reasoning_effort_sets_output_config_for_46_models,
// test_reasoning_effort_minimal_maps_to_low_output_config_for_46,
// test_reasoning_effort_accepts_dict_shape_for_adaptive_model).
func TestRbReasoningEffortOnAdaptiveModels(t *testing.T) {
	efforts := map[string]string{"low": "low", "minimal": "low", "medium": "medium", "high": "high", "max": "max"}
	for _, model := range []string{"claude-opus-4-6-20250514", "claude-sonnet-4-6-20260219"} {
		for effort, mapped := range efforts {
			got, err := mapAnthropicParams(model, map[string]any{"reasoning_effort": effort}, translate.RequestOptions{})
			if err != nil {
				t.Fatalf("%s %s: %v", model, effort, err)
			}
			thinking, _ := jsonvalue.Object(got["thinking"])
			if thinking["type"] != "adaptive" || thinking["budget_tokens"] != nil {
				t.Errorf("%s %s: thinking = %v", model, effort, thinking)
			}
			testEqualJSON(t, got["output_config"], `{"effort": "`+mapped+`"}`)
		}
	}
	for _, effort := range []any{
		"low", map[string]any{"effort": "low"}, map[string]any{"effort": "low", "summary": "concise"},
		map[string]any{"effort": "low", "summary": "detailed"},
	} {
		got, err := mapAnthropicParams("claude-sonnet-4-6-20260219", map[string]any{"reasoning_effort": effort}, translate.RequestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		thinking, _ := jsonvalue.Object(got["thinking"])
		if thinking["type"] != "adaptive" {
			t.Errorf("%v: thinking = %v", effort, thinking)
		}
		testEqualJSON(t, got["output_config"], `{"effort": "low"}`)
	}
}

// Ported from LiteLLM test_reasoning_effort_none_omits_thinking_and_output_config and
// test_reasoning_effort_garbage_raises_bad_request.
func TestRbReasoningEffortNoneAndGarbage(t *testing.T) {
	for _, model := range []string{"claude-opus-4-5-20251101", "claude-opus-4-6-20250514", "claude-sonnet-4-6-20260219", "claude-opus-4-7"} {
		got, err := mapAnthropicParams(model, map[string]any{"reasoning_effort": "none"}, translate.RequestOptions{})
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		if got["thinking"] != nil || got["output_config"] != nil {
			t.Errorf("%s: thinking=%v output_config=%v", model, got["thinking"], got["output_config"])
		}
	}
	for _, effort := range []string{"disabled", "invalid", ""} {
		_, err := mapAnthropicParams("claude-sonnet-4-5-20250929", map[string]any{"reasoning_effort": effort}, translate.RequestOptions{})
		testBadRequest(t, err)
	}
}

// Ported from LiteLLM test_sampling_params_raise_clean_error_without_drop_params,
// test_temperature_1_forwarded_on_models_that_removed_sampling_params and
// test_sampling_params_forwarded_on_models_that_accept_them.
func TestRbSamplingParams(t *testing.T) {
	for _, params := range []map[string]any{{"temperature": 0.5}, {"top_p": 0.9}, {"top_p": int64(1)}} {
		_, err := mapAnthropicParams("claude-fable-5", params, translate.RequestOptions{})
		testBadRequest(t, err, "drop_params")
	}
	// the error names no param, as LiteLLM answers null
	_, err := mapAnthropicParams("claude-fable-5", map[string]any{"temperature": 0.5}, translate.RequestOptions{})
	if he, _ := errors.AsType[*hook.HTTPError](err); he == nil || he.Param != "" {
		t.Errorf("err = %#v, want one naming no Param", err)
	}
	// the one refusal that names its param, as LiteLLM's UnresolvablePreviousResponseError
	_, err = ToAnthropicRequest(testDecode(t, `{"input": "Hi", "previous_response_id": "resp_1"}`), testModel, translate.RequestOptions{})
	if he, _ := errors.AsType[*hook.HTTPError](err); he == nil || he.Param != "previous_response_id" {
		t.Errorf("err = %#v, want one naming previous_response_id", err)
	}
	got, err := mapAnthropicParams("claude-fable-5", map[string]any{"temperature": int64(1)}, translate.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	testEqualJSON(t, got["temperature"], `1`)
	for _, model := range []string{"claude-opus-4-6", "claude-sonnet-4-6"} {
		got, err := mapAnthropicParams(model, map[string]any{"temperature": 0.5, "top_p": 0.9}, translate.RequestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		testEqualJSON(t, map[string]any{"temperature": got["temperature"], "top_p": got["top_p"]}, `{"temperature": 0.5, "top_p": 0.9}`)
	}
}

// Ported from LiteLLM test_service_tier_reaches_anthropic_request_body and
// test_service_tier_without_anthropic_equivalent_raises_with_drop_params_hint.
func TestRbServiceTier(t *testing.T) {
	for openai, anthropic := range map[string]string{"auto": "auto", "default": "standard_only", "standard_only": "standard_only"} {
		body := testRequest(t, `{"input": "Hello", "service_tier": "`+openai+`"}`, "claude-sonnet-4-6")
		if body["service_tier"] != anthropic {
			t.Errorf("%s: service_tier = %v, want %s", openai, body["service_tier"], anthropic)
		}
	}
	for _, tier := range []string{"flex", "priority", "fast", "scale"} {
		_, err := ToAnthropicRequest(map[string]any{"input": "Hello", "service_tier": tier}, "claude-sonnet-4-6", translate.RequestOptions{})
		testBadRequest(t, err, `service_tier "`+tier+`"`, translate.DropParamsHint)
	}
}

// Ported from LiteLLM test_anthropic_responses_bridge.py: verbosity has no Anthropic equivalent
// and is rejected rather than silently dropped.
func TestRbVerbosityIsRejected(t *testing.T) {
	_, err := ToAnthropicRequest(testDecode(t, `{"input": "Hi", "text": {"verbosity": "low"}}`), "claude-sonnet-4-5", translate.RequestOptions{})
	testBadRequest(t, err, "verbosity")
}

// The supported parameter list follows the model's sampling capability.
func TestRbSupportedChatParams(t *testing.T) {
	if slices.Contains(supportedChatParams("claude-fable-5"), "top_p") {
		t.Error("claude-fable-5 should not list top_p")
	}
	if !slices.Contains(supportedChatParams("claude-sonnet-4-5"), "top_p") {
		t.Error("claude-sonnet-4-5 should list top_p")
	}
	if !strings.Contains(strings.Join(supportedChatParams("claude-sonnet-4-5"), ","), "reasoning_effort") {
		t.Error("claude-sonnet-4-5 should list reasoning_effort")
	}
}
