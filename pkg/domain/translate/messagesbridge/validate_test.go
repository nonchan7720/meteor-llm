package messagesbridge_test

import (
	"strings"
	"testing"
)

// mbToolResultTurnWith is LiteLLM's _tool_result_turn_with: a tool result whose second text block is textBlock.
func mbToolResultTurnWith(textBlock string) string {
	return `[{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_log",
	  "content": [{"type": "text", "text": "build ok"}, ` + textBlock + `, {"type": "text", "text": "done"}]}]}]`
}

// Ported from test_malformed_tool_result_text_answers_400_naming_the_block and
// test_non_string_user_text_answers_400_naming_its_field (drop_params off).
func TestMessagesBridgeMalformedTextAnswers400(t *testing.T) {
	for name, block := range map[string]string{"null": `{"type": "text", "text": null}`, "number": `{"type": "text", "text": 7}`} {
		t.Run("tool_result/"+name, func(t *testing.T) {
			msg := mbRejected(t, mbRequest(t, `{"messages": `+mbToolResultTurnWith(block)+`}`))
			if want := "litellm.BadRequestError: tool_result toolu_log content.1.text: Input should be a valid string"; msg != want {
				t.Errorf("got %q, want %q", msg, want)
			}
		})
		t.Run("user_text/"+name, func(t *testing.T) {
			msg := mbRejected(t, mbRequest(t, `{"messages": [{"role": "user", "content": "run the build"}, {"role": "assistant", "content": "on it"},
			  {"role": "user", "content": [{"type": "text", "text": "and test"}, `+block+`]}]}`))
			if want := "litellm.BadRequestError: messages.2.content.1.text: Input should be a valid string"; msg != want {
				t.Errorf("got %q, want %q", msg, want)
			}
		})
	}
	t.Run("tool_result_without_id", func(t *testing.T) {
		msg := mbRejected(t, mbRequest(t, `{"messages": [{"role": "user", "content": [{"type": "tool_result", "content": [{"type": "text", "text": 1}]}]}]}`))
		mbContains(t, msg, "tool_result content.0.text: Input should be a valid string")
	})
	t.Run("assistant_text_is_not_checked", func(t *testing.T) {
		mbTranslate(t, mbRequest(t, `{"messages": [{"role": "user", "content": "q"}, {"role": "assistant", "content": [{"type": "text", "text": "a"}]}]}`))
	})
}

// Ported from test_many_malformed_tool_result_texts_answer_one_bounded_error.
func TestMessagesBridgeManyMalformedTextsAnswerOneBoundedError(t *testing.T) {
	toolUseID := "toolu_" + strings.Repeat("x", 4096)
	blocks := strings.Repeat(`{"type": "text", "text": null}, `, 2047) + `{"type": "text", "text": null}`
	msg := mbRejected(t, mbRequest(t, `{"messages": [{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "`+toolUseID+`",
	  "content": [`+blocks+`]}]}]}`))
	mbContains(t, msg, "tool_result "+toolUseID+" content.0.text: Input should be a valid string")
	if n := strings.Count(msg, toolUseID); n != 1 {
		t.Errorf("the id appears %d times", n)
	}
}

// Ported from test_tool_result_text_block_without_text_still_reaches_the_model_as_empty_text.
func TestMessagesBridgeToolResultTextWithoutTextIsEmpty(t *testing.T) {
	mbSameJSON(t, mbInput(t, mbToolResultTurnWith(`{"type": "text"}`)),
		`[{"type": "function_call_output", "call_id": "toolu_log", "output": "build ok\n\ndone"}]`)
}

// Ported from LiteLLM's messages_with_valid_roles (drop_params off): a malformed role answers 400.
func TestMessagesBridgeRoleValidation(t *testing.T) {
	cases := []struct{ name, messages, want string }{
		{"unexpected_role", `[{"role": "tool", "content": "x"}]`,
			`litellm.BadRequestError: messages: Unexpected role "tool". Allowed roles are "user", "assistant" or "system"`},
		{"missing_role", `[{"role": "user", "content": "x"}, {"content": "y"}]`, `litellm.BadRequestError: messages.1.role: Field required`},
		{"empty_role", `[{"role": "", "content": "x"}]`, `litellm.BadRequestError: messages.0.role: Input should be 'user', 'assistant', 'system'`},
		{"non_string_role", `[{"role": 1, "content": "x"}]`, `litellm.BadRequestError: messages.0.role: Input should be 'user', 'assistant', 'system'`},
		{"non_object_message", `["hello"]`, `litellm.BadRequestError: messages.0: Input does not match the expected shape.`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if msg := mbRejected(t, mbRequest(t, `{"messages": `+tc.messages+`}`)); msg != tc.want {
				t.Errorf("got  %q\nwant %q", msg, tc.want)
			}
		})
	}
}

// Values LiteLLM would crash on answer 400 here instead.
func TestMessagesBridgeMalformedRequestAnswers400(t *testing.T) {
	for name, fields := range map[string]string{
		"tools_not_a_list":       `{"tools": {"name": "x"}}`,
		"tool_not_an_object":     `{"tools": ["x"]}`,
		"tool_choice_not_object": `{"tool_choice": "auto"}`,
	} {
		t.Run(name, func(t *testing.T) {
			mbRejected(t, mbRequest(t, fields))
		})
	}
	t.Run("nil_body", func(t *testing.T) {
		mbRejected(t, nil)
	})
}
